package bangumi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"doriyamedia/internal/bgmlimit"
	"doriyamedia/internal/config"
	"doriyamedia/internal/db"
	"doriyamedia/internal/metadata"
	"doriyamedia/internal/models"
)

const (
	jobPending    = "pending"
	jobProcessing = "processing"
	jobDone       = "done"
	jobFailed     = "failed"

	// api.bgm.tv can take tens of seconds when reached from mainland China
	// without a fast proxy. A short timeout made every shelf load fail instead
	// of simply being slow, so remote reads get a generous ceiling.
	bgmAPITimeout = 60 * time.Second
)

var errNotSyncable = errors.New("内容未匹配到 Bangumi 番剧条目")

// Service owns per-user Bangumi credentials and a durable outbox. Progress
// saves only enqueue local work; the worker performs network calls serially so
// playback never waits on Bangumi and a restart can resume unfinished syncs.
type Service struct {
	Store    *db.Store
	Metadata *metadata.Manager
	Cfg      *config.Config

	clientFor   func(token string) *Client
	coverClient func() *http.Client
	wake        chan struct{}
	stop        chan struct{}
	startOnce   sync.Once
	stopOnce    sync.Once
	userLocks   sync.Map // local user ID -> *sync.Mutex

	coverOnce  sync.Once
	coverCache *coverStore

	tokenKeyOnce sync.Once
	tokenKeyRaw  []byte
}

func NewService(store *db.Store, meta *metadata.Manager, cfg *config.Config) *Service {
	s := &Service{
		Store: store, Metadata: meta, Cfg: cfg,
		wake: make(chan struct{}, 1),
		stop: make(chan struct{}),
	}
	s.clientFor = func(token string) *Client {
		return NewClient(token, cfg.BGM.APIBase, bgmAPIHTTPClient(cfg, bgmAPITimeout))
	}
	s.coverClient = func() *http.Client {
		return bgmHTTPClient(cfg, 20*time.Second)
	}
	return s
}

// bgmAPIHTTPClient returns a client whose transport shares the process-wide
// Bangumi limiter with metadata scraping. Every write the sync worker makes
// competes for the same API budget as a scan, so the limiter has to be global
// rather than per service.
func bgmAPIHTTPClient(cfg *config.Config, timeout time.Duration) *http.Client {
	c := cfg.BGM
	proxyAddr := ""
	if c.UseProxy {
		proxyAddr = c.Proxy
		if _, err := metadata.HTTPClientFor(proxyAddr, timeout); err != nil {
			log.Printf("Bangumi 同步代理配置无效(%v),本次直连", err)
			proxyAddr = ""
		}
	}
	return metadata.NewBGMHTTPClient(proxyAddr, timeout, c.RateLimit, c.RateBurst)
}

// bgmHTTPClient is the plain proxied client used for cover images. Covers are
// served from lain.bgm.tv and cached on disk; they must not spend the API
// request budget a poster wall would otherwise starve.
func bgmHTTPClient(cfg *config.Config, timeout time.Duration) *http.Client {
	c := cfg.BGM
	if !c.UseProxy {
		client, _ := metadata.HTTPClientFor("", timeout)
		return client
	}
	client, err := metadata.HTTPClientFor(c.Proxy, timeout)
	if err != nil {
		log.Printf("Bangumi 同步代理配置无效(%v),本次直连", err)
		client, _ = metadata.HTTPClientFor("", timeout)
	}
	return client
}

func (s *Service) Start() {
	s.startOnce.Do(func() {
		go s.probeLoop(bgmlimit.EnableProbes())
		go s.loop()
	})
}

func (s *Service) Stop() {
	s.stopOnce.Do(func() { close(s.stop) })
}

func (s *Service) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) loop() {
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		// A crash can leave a lease behind while the process keeps running,
		// for example after an interrupted database write. Reclaim expired
		// claims on every wake/tick instead of only once at startup.
		if err := s.Store.RecoverBangumiSyncJobs(time.Now()); err != nil {
			log.Printf("Bangumi 同步队列恢复失败: %v", err)
		}
		s.processDue(8)
		select {
		case <-s.stop:
			return
		case <-s.wake:
		case <-ticker.C:
		}
	}
}

func (s *Service) processDue(limit int) {
	for i := 0; i < limit; i++ {
		more, err := s.processOne(context.Background())
		if err != nil {
			log.Printf("Bangumi 进度同步失败: %v", err)
		}
		if !more {
			return
		}
	}
}

// Status returns the safe account view used by the settings dialog. The token
// itself never leaves the server.
func (s *Service) Status(userID int64) (*models.BangumiSyncStatus, error) {
	h := bgmlimit.CurrentHealth()
	st := &models.BangumiSyncStatus{
		APIState: h.State, APIReason: h.Reason, APIProbing: h.Probing,
		APILatencyMS: h.Latency.Milliseconds(),
	}
	if !h.NextProbe.IsZero() {
		st.NextProbeAt = &h.NextProbe
	}
	a, err := s.Store.BangumiAccountByUser(userID)
	switch {
	case err == nil:
		connectedAt := a.ConnectedAt
		st.Connected = true
		st.Username = a.Username
		st.Nickname = a.Nickname
		st.AvatarURL = a.AvatarURL
		st.SyncEnabled = a.SyncEnabled
		st.ConnectedAt = &connectedAt
		st.LastSyncAt = a.LastSyncAt
		st.LastError = a.LastError
	case errors.Is(err, sql.ErrNoRows):
		// Not connected is a valid state, not an error.
	default:
		return nil, err
	}
	pending, failed, synced, err := s.Store.BangumiSyncStats(userID)
	if err != nil {
		return nil, err
	}
	st.Pending, st.Failed, st.Synced = pending, failed, synced
	return st, nil
}

func (s *Service) Connect(ctx context.Context, userID int64, token string) (*models.BangumiSyncStatus, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, fmt.Errorf("请填写 Bangumi 个人访问令牌")
	}
	// 与设置页的连通性测试一致：代理没启动时立刻给出原因，而不是让界面
	// 在「验证中」挂满几十秒。
	if s.Cfg != nil && s.Cfg.BGM.UseProxy {
		if err := metadata.CheckProxyReachable(s.Cfg.BGM.Proxy, 3*time.Second); err != nil {
			return nil, fmt.Errorf("验证 Bangumi 账户失败: %w", err)
		}
	}
	// Keep a ceiling for a dead network, but not so tight that a working (if
	// slow) Bangumi API fails verification.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	me, err := s.clientFor(token).Me(ctx)
	if err != nil {
		return nil, friendlyAuthError(err)
	}
	enc, err := s.encryptUserToken(userID, token)
	if err != nil {
		return nil, fmt.Errorf("保存令牌失败: %w", err)
	}
	a := &models.BangumiAccount{
		UserID: userID, Username: me.Username, Nickname: me.Nickname,
		AvatarURL: me.Avatar.Large, TokenEnc: enc, SyncEnabled: true,
		ConnectedAt: time.Now(),
	}
	if a.AvatarURL == "" {
		a.AvatarURL = me.Avatar.Medium
	}
	unlock := s.lockUser(userID)
	err = s.Store.SaveBangumiCredential(a)
	unlock()
	if err != nil {
		return nil, err
	}
	s.Wake()
	return s.Status(userID)
}

func friendlyAuthError(err error) error {
	var retry *bgmlimit.RetryError
	if errors.As(err, &retry) {
		if errors.Is(err, bgmlimit.ErrCooldown) {
			return fmt.Errorf("Bangumi 请求频率受限,请稍后再试")
		}
		return fmt.Errorf("Bangumi 服务暂时不可达,请检查网络或 BGM 代理设置")
	}
	var ae *APIError
	if errors.As(err, &ae) {
		switch ae.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Errorf("Bangumi 令牌无效、已过期或没有收藏写入权限")
		case http.StatusTooManyRequests:
			return fmt.Errorf("Bangumi 请求过于频繁,请稍后再试")
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("验证 Bangumi 账户超时: 请检查服务器到 api.bgm.tv 的网络或 BGM 代理设置")
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return fmt.Errorf("验证 Bangumi 账户超时: 请检查服务器到 api.bgm.tv 的网络或 BGM 代理设置")
	}
	return fmt.Errorf("验证 Bangumi 账户失败: %w", err)
}

func (s *Service) Disconnect(userID int64) error {
	unlock := s.lockUser(userID)
	defer unlock()
	return s.Store.DeleteBangumiAccount(userID)
}

func (s *Service) SetSyncEnabled(userID int64, enabled bool) error {
	unlock := s.lockUser(userID)
	defer unlock()
	if _, err := s.Store.BangumiAccountByUser(userID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("请先连接 Bangumi 账户")
		}
		return err
	}
	if err := s.Store.SetBangumiSyncEnabled(userID, enabled); err != nil {
		return err
	}
	if enabled {
		_ = s.Store.ResumePausedBangumiJobs(userID, time.Now())
		s.Wake()
	} else {
		// A paused queue is intentional; an old network error should not keep
		// looking like a broken connection while sync is off.
		_ = s.Store.SetBangumiAccountError(userID, "")
	}
	return nil
}

// lockUser serializes a credential change with the worker's remote writes for
// the same local account. The worker holds this through its final database
// update, so a token or identity switch cannot race an in-flight write.
func (s *Service) lockUser(userID int64) func() {
	value, _ := s.userLocks.LoadOrStore(userID, &sync.Mutex{})
	mu := value.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// EnqueueWatched is called after local progress reaches the watched threshold.
// It performs only local reads and a local insert, so the player's save
// response never waits for Bangumi. The worker resolves the chapter later.
func (s *Service) EnqueueWatched(userID, fileID int64) error {
	a, err := s.Store.BangumiAccountByUser(userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !a.SyncEnabled {
		return nil
	}
	target, err := s.resolveTarget(fileID)
	if err != nil {
		if errors.Is(err, errNotSyncable) {
			return nil
		}
		return err
	}
	if err := s.Store.EnqueueBangumiSync(userID, fileID, target.Target, target.SubjectID,
		target.EpisodeNumber, target.SeasonNumber, target.SeasonHops, time.Now()); err != nil {
		return err
	}
	s.Wake()
	return nil
}

// EnqueueFavorite reconciles a local favorite change (favorite or unfavorite)
// with Bangumi. It uses the same durable queue as episode writes so the
// favorite button never waits on api.bgm.tv; the worker reads the latest local
// favorite/watch state, so quick toggles converge on the final state. A
// show/movie without a Bangumi subject, without a connected account, or without
// an identifiable file is a silent no-op.
func (s *Service) EnqueueFavorite(userID, itemID int64) error {
	if s.Cfg != nil && !s.Cfg.BGM.FavoriteMarkWatching {
		return nil
	}
	a, err := s.Store.BangumiAccountByUser(userID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !a.SyncEnabled {
		return nil
	}
	it, err := s.Store.ItemByID(itemID)
	if err != nil {
		return err
	}
	// The favorite UI collapses episodes/seasons onto their title, but guard
	// the service too: the Bangumi subject lives on the show/movie row.
	target := it
	for depth := 0; depth < 4 && target.ParentID != nil; depth++ {
		parent, err := s.Store.ItemByID(*target.ParentID)
		if err != nil {
			break
		}
		target = parent
	}
	// A favorite belongs to the whole title, and a multi-season show may bind
	// each season to its own Bangumi subject. Any bound subject makes the title
	// syncable even when the title row itself carries no bgm_id.
	subjects, err := s.Store.TitleBGMSubjects(target.ID)
	if err != nil {
		return err
	}
	subjectID := target.BGMID
	if subjectID <= 0 && len(subjects) > 0 {
		subjectID = subjects[0].SubjectID
	}
	if subjectID <= 0 {
		return nil
	}
	fileID, ok, err := s.Store.FirstFileIDForItemTree(target.ID)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if err := s.Store.EnqueueBangumiSync(userID, fileID, models.BangumiTargetFavorite,
		subjectID, 0, 0, 0, time.Now()); err != nil {
		return err
	}
	s.Wake()
	return nil
}

// Backfill re-queues every local episode the viewer has finished (>=90%) and
// also revives failed jobs, so it doubles as a retry button.
func (s *Service) Backfill(userID int64) (int64, error) {
	a, err := s.Store.BangumiAccountByUser(userID)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("请先连接 Bangumi 账户")
	}
	if err != nil {
		return 0, err
	}
	if !a.SyncEnabled {
		return 0, fmt.Errorf("请先开启自动同步")
	}
	files, err := s.Store.CompletedProgressFiles(userID)
	if err != nil {
		return 0, err
	}
	beforePending, beforeFailed, beforeSynced, err := s.Store.BangumiSyncStats(userID)
	if err != nil {
		return 0, err
	}
	queued := int64(0)
	for _, fileID := range files {
		target, resolveErr := s.resolveTarget(fileID)
		if resolveErr != nil {
			if errors.Is(resolveErr, errNotSyncable) {
				continue
			}
			return queued, resolveErr
		}
		if err := s.Store.EnqueueBangumiSync(userID, fileID, target.Target, target.SubjectID,
			target.EpisodeNumber, target.SeasonNumber, target.SeasonHops, time.Now()); err != nil {
			return queued, err
		}
	}
	if _, err := s.Store.RetryBangumiSyncJobs(userID, time.Now()); err != nil {
		return queued, err
	}
	afterPending, afterFailed, afterSynced, err := s.Store.BangumiSyncStats(userID)
	if err != nil {
		return queued, err
	}
	queued = int64((afterPending + afterFailed + afterSynced) -
		(beforePending + beforeFailed + beforeSynced))
	if queued < 0 {
		queued = 0
	}
	s.Wake()
	return queued, nil
}

type syncTarget struct {
	Target        string
	SubjectID     int
	EpisodeNumber int
	SeasonNumber  int
	SeasonHops    int
}

func (s *Service) resolveTarget(fileID int64) (*syncTarget, error) {
	f, err := s.Store.FileByID(fileID)
	if err != nil {
		return nil, err
	}
	it, err := s.Store.ItemByID(f.ItemID)
	if err != nil {
		return nil, err
	}
	if it.Type == "movie" {
		if it.BGMID <= 0 {
			return nil, errNotSyncable
		}
		return &syncTarget{Target: models.BangumiTargetMovie, SubjectID: it.BGMID}, nil
	}
	sourceNumber := it.SourceEpisode
	if sourceNumber <= 0 {
		sourceNumber = it.Episode
	}
	if it.Type != "episode" || sourceNumber <= 0 {
		return nil, errNotSyncable
	}
	var season *models.Item
	cur := it
	for depth := 0; depth < 6 && cur != nil; depth++ {
		if cur.Type == "season" {
			season = cur
			if cur.BGMID > 0 {
				num := it.Episode
				if num <= 0 {
					num = sourceNumber
				}
				seasonNum := cur.Season
				if seasonNum <= 0 {
					seasonNum = 1
				}
				return &syncTarget{
					Target: models.BangumiTargetEpisode, SubjectID: cur.BGMID,
					EpisodeNumber: num, SeasonNumber: seasonNum, SeasonHops: 0,
				}, nil
			}
		}
		if cur.Type == "show" && cur.BGMID > 0 {
			seasonNum := 1
			if season != nil && season.Season > 0 {
				seasonNum = season.Season
			}
			// Season 91+ are scanner-synthesised special collections (OAD / OVA /
			// 剧场版 / SP / 总集篇). They are not main-story episodes of the show's
			// subject; marking one would hit the wrong chapter. Only an explicitly
			// pinned season subject (handled above) may sync such a collection.
			if seasonNum >= 91 {
				return nil, errNotSyncable
			}
			num := sourceNumber
			// For a later season not identified as its own subject, the local
			// episode number is the season-relative one; the worker walks the
			// show's sequel chain seasonNum-1 hops to the target season subject.
			if seasonNum > 1 && it.Episode > 0 {
				num = it.Episode
			}
			hops := 0
			if seasonNum > 1 {
				hops = seasonNum - 1
			}
			return &syncTarget{
				Target: models.BangumiTargetEpisode, SubjectID: cur.BGMID,
				EpisodeNumber: num, SeasonNumber: seasonNum, SeasonHops: hops,
			}, nil
		}
		if cur.ParentID == nil {
			break
		}
		cur, err = s.Store.ItemByID(*cur.ParentID)
		if err != nil {
			return nil, err
		}
	}
	return nil, errNotSyncable
}

// bangumiEpisodeForNumber maps a local episode number to a Bangumi episode ID.
// The worker calls it after the progress save has returned.
func (s *Service) bangumiEpisodeForNumber(ctx context.Context, subjectID, number int) (int, error) {
	eps, err := s.Metadata.BangumiEpisodes(ctx, subjectID)
	if err != nil {
		return 0, err
	}
	if id := bangumiEpisodeNumberID(eps, number); id > 0 {
		return id, nil
	}
	if fresh, refreshErr := s.Metadata.RefreshBangumiEpisodes(ctx, subjectID); refreshErr == nil {
		if id := bangumiEpisodeNumberID(fresh, number); id > 0 {
			return id, nil
		}
	}
	return 0, fmt.Errorf("Bangumi 条目 #%d 中找不到第 %d 集", subjectID, number)
}

func bangumiEpisodeNumberID(eps []metadata.BgmEpisodeMeta, number int) int {
	for _, ep := range eps {
		if ep.Number == number && ep.ID > 0 {
			return ep.ID
		}
	}
	return 0
}

func (s *Service) processOne(parent context.Context) (bool, error) {
	if bgmlimit.CurrentHealth().State == "offline" {
		return false, nil
	}
	now := time.Now()
	job, err := s.Store.ClaimBangumiSyncJob(now)
	if err != nil || job == nil {
		return false, err
	}
	unlock := s.lockUser(job.UserID)
	defer unlock()
	a, err := s.Store.BangumiAccountByUser(job.UserID)
	if errors.Is(err, sql.ErrNoRows) {
		s.finishJob(job, errors.New("Bangumi 账户已断开"), now, true)
		return true, nil
	}
	if err != nil {
		s.retryJob(job, err, now)
		return true, err
	}
	if a.Generation != job.AccountGen {
		// Switching back to the old account must not replay the old identity's
		// queue. Delete the stale job; a fresh local completion can enqueue a
		// new one under the current generation.
		_ = s.Store.DeleteBangumiJobIfLeased(job.ID, job.LeaseToken)
		return true, nil
	}
	if !a.SyncEnabled {
		_ = s.Store.RequeueBangumiJobIfLeased(job.ID, job.LeaseToken, now.Add(6*time.Hour), "自动同步已关闭")
		return true, nil
	}
	token, legacy, err := s.decryptUserToken(a.UserID, a.TokenEnc)
	if err != nil {
		s.finishJob(job, fmt.Errorf("Bangumi 令牌无法解密,请在追番设置中重新连接 Bangumi: %w", err), now, true)
		return true, nil
	}
	if legacy {
		s.migrateLegacyToken(a, token)
	}
	ctx, cancel := context.WithTimeout(parent, bgmAPITimeout)
	defer cancel()
	client := s.clientFor(token)
	if job.Target == "" {
		job.Target = models.BangumiTargetEpisode
	}
	if job.Target == models.BangumiTargetMovie {
		if err := s.syncMovieWatched(ctx, client, a.Username, job.SubjectID); err != nil {
			s.handleSyncError(job, err)
			return true, nil
		}
		return true, s.completeJob(job, now)
	}
	if job.Target == models.BangumiTargetFavorite {
		if err := s.syncFavoriteState(ctx, client, job.UserID, job.FileID, a.Username, job.SubjectID); err != nil {
			s.handleSyncError(job, err)
			return true, nil
		}
		return true, s.completeJob(job, now)
	}

	subjectID := job.SubjectID
	episodeNumber := job.EpisodeNumber
	episodeID := job.EpisodeID
	// A legacy job may predate the local episode snapshot. Recover it before
	// resolving the remote chapter so a rescan cannot silently point the job at
	// a different episode.
	if episodeNumber <= 0 {
		target, resolveErr := s.resolveTarget(job.FileID)
		if resolveErr != nil {
			s.handleSyncError(job, resolveErr)
			return true, nil
		}
		if target.Target == models.BangumiTargetMovie {
			job.Target = models.BangumiTargetMovie
			job.SubjectID = target.SubjectID
			if err := s.syncMovieWatched(ctx, client, a.Username, job.SubjectID); err != nil {
				s.handleSyncError(job, err)
				return true, nil
			}
			return true, s.completeJob(job, now)
		}
		episodeNumber = target.EpisodeNumber
		subjectID = target.SubjectID
		if target.SeasonHops > 0 || target.SeasonNumber > 0 {
			job.SeasonHops = target.SeasonHops
			job.SeasonNumber = target.SeasonNumber
		}
	}
	if episodeID == 0 {
		resolvedSubject, resolvedEpisode, resolveErr := s.Metadata.ResolveBangumiEpisode(
			ctx, subjectID, job.SeasonHops, episodeNumber)
		if resolveErr != nil {
			s.handleSyncError(job, resolveErr)
			return true, nil
		}
		if resolvedSubject > 0 {
			subjectID = resolvedSubject
		}
		episodeID = resolvedEpisode
	}
	if err := s.Store.SetBangumiJobTarget(job.ID, subjectID, episodeID, episodeNumber, job.AccountGen, job.LeaseToken); err != nil {
		if errors.Is(err, db.ErrBangumiJobLeaseLost) {
			return true, nil
		}
		return true, err
	}
	job.SubjectID = subjectID
	job.EpisodeID = episodeID
	job.EpisodeNumber = episodeNumber
	// The collection state is handled before the episode write: a series the
	// viewer already marks 看过 must not be turned back into 在看, and 想看 /
	// 搁置 have to move to 在看 before Bangumi accepts an episode check.
	st, skip, err := s.prepareEpisodeCollection(ctx, client, a.Username, subjectID)
	if err != nil {
		s.handleSyncError(job, err)
		return true, nil
	}
	if skip {
		return true, s.completeJob(job, now)
	}
	// The collection read already carries ep_status. When Bangumi is at or past
	// this episode and the local progress is finished too, the episode check
	// would be a duplicate write, so skip the PATCH instead of repeating it.
	if episodeAlreadyMarked(st, episodeNumber) && s.localEpisodePlayed(job.UserID, job.FileID) {
		// The state already read above is fresh, so auto-archive can reuse it
		// instead of spending another GET on the same subject.
		if err := s.autoCompleteEpisodeState(ctx, client, subjectID, st); err != nil {
			s.handleSyncError(job, err)
			return true, nil
		}
		return true, s.completeJob(job, now)
	}
	if err := client.MarkWatched(ctx, subjectID, []int{episodeID}); err != nil {
		s.handleSyncError(job, err)
		return true, nil
	}
	if err := s.maybeAutoCompleteEpisode(ctx, client, a.Username, subjectID); err != nil {
		s.handleSyncError(job, err)
		return true, nil
	}
	return true, s.completeJob(job, now)
}

// prepareEpisodeCollection moves a subject to 在看 (creating the collection
// when absent) and returns the remote state plus whether the episode should be
// skipped because the whole subject is already 看过.
func (s *Service) prepareEpisodeCollection(ctx context.Context, client *Client, username string, subjectID int) (st *SubjectCollection, skip bool, err error) {
	st, err = client.SubjectCollection(ctx, username, subjectID)
	if err != nil {
		return nil, false, err
	}
	if st == nil {
		return nil, false, client.SetCollectionType(ctx, subjectID, CollectionDoing)
	}
	switch st.Type {
	case CollectionDone:
		return st, true, nil
	case CollectionWish, CollectionOnHold, 0:
		return st, false, client.SetCollectionType(ctx, subjectID, CollectionDoing)
	default:
		return st, false, nil
	}
}

// episodeAlreadyMarked reports whether Bangumi's ep_status already covers this
// episode. ep_status is how many main episodes the viewer has marked, so a
// value at or above the local episode number means the remote write would be a
// duplicate.
func episodeAlreadyMarked(st *SubjectCollection, episodeNumber int) bool {
	return st != nil && episodeNumber > 0 && st.EpStatus >= episodeNumber
}

// localEpisodePlayed reports whether the job's file is finished locally. The
// queue normally only holds finished progress, but a job can outlive a progress
// reset; skipping the remote write must only happen when both sides agree.
func (s *Service) localEpisodePlayed(userID, fileID int64) bool {
	p, err := s.Store.ProgressForFile(userID, fileID)
	if err != nil || p == nil {
		return false
	}
	if p.Played {
		return true
	}
	return p.Duration > 0 && p.Position >= p.Duration*0.9
}

// maybeAutoCompleteEpisode archives a series as 看过 once every main episode
// has been checked. The second read is only made when the option is enabled, so
// the default path adds no extra request.
func (s *Service) maybeAutoCompleteEpisode(ctx context.Context, client *Client, username string, subjectID int) error {
	if s.Cfg == nil || !s.Cfg.BGM.AnimeAutoComplete {
		return nil
	}
	st, err := client.SubjectCollection(ctx, username, subjectID)
	if err != nil {
		return err
	}
	return s.autoCompleteEpisodeState(ctx, client, subjectID, st)
}

// autoCompleteEpisodeState archives a series using a collection state that was
// already fetched, avoiding an extra request when the worker already has it.
func (s *Service) autoCompleteEpisodeState(ctx context.Context, client *Client, subjectID int, st *SubjectCollection) error {
	if s.Cfg == nil || !s.Cfg.BGM.AnimeAutoComplete || st == nil || st.Type == CollectionDone {
		return nil
	}
	total := st.TotalEpisodes()
	if total <= 0 || st.EpStatus < total {
		return nil
	}
	return client.SetCollectionType(ctx, subjectID, CollectionDone)
}

// favoriteTitleForFile walks from a job's file to the title row a favorite
// belongs to (episode -> season -> show, or the movie itself).
func (s *Service) favoriteTitleForFile(fileID int64) (*models.Item, error) {
	f, err := s.Store.FileByID(fileID)
	if err != nil {
		return nil, err
	}
	it, err := s.Store.ItemByID(f.ItemID)
	if err != nil {
		return nil, err
	}
	for depth := 0; depth < 3 && it.ParentID != nil; depth++ {
		parent, err := s.Store.ItemByID(*it.ParentID)
		if err != nil {
			return nil, err
		}
		it = parent
	}
	return it, nil
}

// favoriteTarget pairs one Bangumi subject with the local row whose completion
// decides whether that subject should be archived as 看过.
type favoriteTarget struct {
	subjectID int
	itemID    int64
}

// favoriteTargets collects every Bangumi subject a local title maps to: the
// title's own subject, each season's bound subject, and the sequel subject of
// later seasons that inherit the show's subject. A multi-season show is several
// Bangumi subjects, so a favorite/unfavorite has to reconcile all of them.
func (s *Service) favoriteTargets(ctx context.Context, title *models.Item, fallbackSubject int) ([]favoriteTarget, error) {
	out := []favoriteTarget{}
	seen := map[int]bool{}
	add := func(subjectID int, itemID int64) {
		if subjectID <= 0 || seen[subjectID] {
			return
		}
		seen[subjectID] = true
		out = append(out, favoriteTarget{subjectID: subjectID, itemID: itemID})
	}
	add(title.BGMID, title.ID)
	bound, err := s.Store.TitleBGMSubjects(title.ID)
	if err != nil {
		return nil, err
	}
	for _, b := range bound {
		add(b.SubjectID, b.ItemID)
	}
	var deferredErr error
	if title.Type == "show" && title.BGMID > 0 {
		children, childErr := s.Store.ItemChildren(title.ID)
		if childErr != nil {
			return nil, childErr
		}
		for i := range children {
			se := &children[i]
			if se.Type != "season" || se.BGMID > 0 || se.Season <= 1 || se.Season > 90 {
				continue
			}
			resolved, resolveErr := s.Metadata.ResolveBangumiSeasonSubject(ctx, title.BGMID, se.Season)
			if resolveErr != nil {
				// Keep the subjects already collected: the primary season still
				// converges, and returning the error makes the job retry so the
				// sequel subject is picked up once the lookup succeeds.
				deferredErr = resolveErr
				continue
			}
			if resolved > 0 && resolved != title.BGMID {
				add(resolved, se.ID)
			}
		}
	}
	// A job enqueued before a season was bound still names its subject; keep it
	// so the toggle converges even if the local mapping changed in between.
	add(fallbackSubject, title.ID)
	return out, deferredErr
}

// syncFavoriteState reconciles Bangumi's collection with the current local
// favorite and watch state. The job carries no "add/remove" action on purpose:
// processing it reads the latest local state, so quick favorite/unfavorite
// changes and retries converge on the final state.
//
//   - Finished locally (film played or all main episodes watched): 看过, even
//     when the local favorite was removed.
//   - Favorited and unfinished: 在看, preserving an existing 看过.
//   - Unfavorited and unfinished: move 在看 to 抛弃; other collection states
//     (看过/想看/搁置/抛弃) are left untouched.
func (s *Service) syncFavoriteState(ctx context.Context, client *Client, userID, fileID int64, username string, subjectID int) error {
	if s.Cfg != nil && !s.Cfg.BGM.FavoriteMarkWatching {
		return nil
	}
	title, err := s.favoriteTitleForFile(fileID)
	if err != nil {
		return err
	}
	favored, err := s.Store.IsFavoriteTree(userID, title.ID)
	if err != nil {
		return err
	}
	targets, resolveErr := s.favoriteTargets(ctx, title, subjectID)
	if len(targets) == 0 && resolveErr != nil {
		return resolveErr
	}
	for _, t := range targets {
		completed, err := s.Store.TitleWatched(userID, t.itemID)
		if err != nil {
			return err
		}
		st, err := client.SubjectCollection(ctx, username, t.subjectID)
		if err != nil {
			return err
		}
		if completed {
			if st != nil && st.Type == CollectionDone {
				continue
			}
			if err := client.SetCollectionType(ctx, t.subjectID, CollectionDone); err != nil {
				return err
			}
			continue
		}
		if favored {
			if st != nil && (st.Type == CollectionDone || st.Type == CollectionDoing) {
				continue
			}
			if err := client.SetCollectionType(ctx, t.subjectID, CollectionDoing); err != nil {
				return err
			}
			continue
		}
		if st == nil || st.Type != CollectionDoing {
			continue
		}
		if err := client.SetCollectionType(ctx, t.subjectID, CollectionDrop); err != nil {
			return err
		}
	}
	return resolveErr
}

// syncMovieWatched applies a finished film's action. A film has no episode
// cells, so completion happens on the subject itself: 看过 when auto-complete is
// on (the default), otherwise only an absent/想看/搁置 collection moves to 在看.
func (s *Service) syncMovieWatched(ctx context.Context, client *Client, username string, subjectID int) error {
	st, err := client.SubjectCollection(ctx, username, subjectID)
	if err != nil {
		return err
	}
	if st != nil && st.Type == CollectionDone {
		return nil
	}
	autoComplete := true
	if s.Cfg != nil {
		autoComplete = s.Cfg.BGM.MovieAutoComplete
	}
	if autoComplete {
		return client.SetCollectionType(ctx, subjectID, CollectionDone)
	}
	if st == nil {
		return client.SetCollectionType(ctx, subjectID, CollectionDoing)
	}
	switch st.Type {
	case CollectionWish, CollectionOnHold, 0:
		return client.SetCollectionType(ctx, subjectID, CollectionDoing)
	}
	return nil
}

func (s *Service) completeJob(job *models.BangumiSyncJob, now time.Time) error {
	job.Status = jobDone
	job.Attempts++
	job.LastError = ""
	job.NextAttemptAt = now
	job.UpdatedAt = now
	if err := s.Store.UpdateBangumiSyncJob(job); err != nil {
		if errors.Is(err, db.ErrBangumiJobLeaseLost) {
			return nil
		}
		return err
	}
	if err := s.Store.MarkBangumiSyncSuccess(job.UserID, now); err != nil {
		return err
	}
	_ = s.Store.ExpireBangumiPages(job.UserID)
	return nil
}

// migrateLegacyToken re-encrypts a token that was saved by a build deriving its
// key from config.json's secret. The generation check in the store keeps a
// concurrent credential replacement from being overwritten.
func (s *Service) migrateLegacyToken(account *models.BangumiAccount, token string) {
	enc, err := s.encryptUserToken(account.UserID, token)
	if err != nil || enc == account.TokenEnc {
		return
	}
	if err := s.Store.UpdateBangumiTokenEnc(account.UserID, account.Generation, enc); err == nil {
		account.TokenEnc = enc
	}
}

func (s *Service) handleSyncError(job *models.BangumiSyncJob, err error) {
	// Backoff starts at failure, not when a potentially long job was claimed.
	now := time.Now()
	if isPermanent(err) {
		s.finishJob(job, err, now, true)
		return
	}
	var ae *APIError
	var ne net.Error
	if errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) {
		// Includes timeouts while reading a response body after RoundTrip.
		bgmlimit.OnError(err)
	}
	if bgmlimit.CurrentHealth().State == "offline" {
		// Keep the row due. The shared gate blocks claims until a probe succeeds,
		// including an early manual probe or a restart before the next check.
		s.pauseJob(job, err, now, 0)
		return
	}
	if delay, ok := bgmlimit.RetryAfter(err); ok && delay > 0 {
		s.pauseJob(job, err, now, delay)
		return
	}
	if errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &ae) && (ae.Status == 408 || ae.Status == 429 || ae.Status >= 500)) {
		s.pauseJob(job, err, now, max(bgmlimit.DefaultCooldown, bgmlimit.CooldownRemaining()))
		return
	}
	s.retryJob(job, err, now)
}

// pauseJob returns a job to pending without counting the attempt as failed.
func (s *Service) pauseJob(job *models.BangumiSyncJob, err error, now time.Time, delay time.Duration) {
	job.Status = jobPending
	job.LastError = err.Error()
	job.NextAttemptAt = now.Add(delay)
	if bgmlimit.CurrentHealth().State == "offline" {
		job.NextAttemptAt = now
	}
	job.UpdatedAt = now
	_ = s.Store.UpdateBangumiSyncJob(job)
}

func isPermanent(err error) bool {
	if errors.Is(err, metadata.ErrEpisodeNotFound) {
		return true
	}
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	switch ae.Status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return true
	default:
		return false
	}
}

func (s *Service) finishJob(job *models.BangumiSyncJob, err error, now time.Time, permanent bool) {
	if !permanent {
		s.retryJob(job, err, now)
		return
	}
	job.Attempts++
	job.LastError = err.Error()
	job.UpdatedAt = now
	job.Status = jobFailed
	job.NextAttemptAt = now
	if err := s.Store.UpdateBangumiSyncJob(job); err == nil {
		_ = s.Store.SetBangumiAccountError(job.UserID, job.LastError)
	}
}

func (s *Service) retryJob(job *models.BangumiSyncJob, err error, now time.Time) {
	job.Attempts++
	job.LastError = err.Error()
	job.UpdatedAt = now
	if job.Attempts >= 6 {
		job.Status = jobFailed
		job.NextAttemptAt = now
	} else {
		job.Status = jobPending
		job.NextAttemptAt = now.Add(retryDelay(job.Attempts))
	}
	if err := s.Store.UpdateBangumiSyncJob(job); err == nil {
		_ = s.Store.SetBangumiAccountError(job.UserID, job.LastError)
	}
}

func retryDelay(attempt int) time.Duration {
	switch attempt {
	case 1:
		return time.Minute
	case 2:
		return 5 * time.Minute
	case 3:
		return 15 * time.Minute
	case 4:
		return time.Hour
	default:
		return 6 * time.Hour
	}
}
