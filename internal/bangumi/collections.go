package bangumi

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"doriyamedia/internal/bgmlimit"
	"doriyamedia/internal/models"
)

const maxCollectionsLimit = 50

var (
	// ErrInvalidCollectionsQuery lets the HTTP layer distinguish bad paging
	// parameters from an unavailable or rejected Bangumi account.
	ErrInvalidCollectionsQuery = errors.New("Bangumi 收藏分页参数无效")
	// ErrCollectionsUpstream deliberately omits the upstream body. Bangumi
	// error bodies are not part of this API and must never become a channel for
	// echoing a caller's credential.
	ErrCollectionsUpstream = errors.New("Bangumi 收藏服务暂时不可用")
	// ErrCollectionsReconnect means the stored credential can no longer be
	// decrypted, so the viewer must re-connect rather than retry blindly.
	ErrCollectionsReconnect = errors.New("Bangumi 令牌需要重新连接")
)

// Collections returns the caller's own anime collection page plus local media
// matches. An unbound local account is a successful empty page, not an error.
// When refresh is true the cache is bypassed and the caller's cached pages are
// replaced by the fresh upstream result, so an explicit "拉取" always reaches
// Bangumi instead of showing a recent cached page.
func (s *Service) Collections(ctx context.Context, userID int64, collectionType, offset, limit int, refresh bool) (*models.BangumiCollectionsPage, error) {
	if collectionType < 0 || collectionType > 5 {
		return nil, fmt.Errorf("%w: type 必须在 0 到 5 之间", ErrInvalidCollectionsQuery)
	}
	if offset < 0 {
		return nil, fmt.Errorf("%w: offset 不能为负数", ErrInvalidCollectionsQuery)
	}
	if limit < 1 || limit > maxCollectionsLimit {
		return nil, fmt.Errorf("%w: limit 必须在 1 到 50 之间", ErrInvalidCollectionsQuery)
	}

	page := &models.BangumiCollectionsPage{
		Offset: offset,
		Limit:  limit,
		Items:  []models.BangumiCollectionItem{},
	}
	account, err := s.Store.BangumiAccountByUser(userID)
	if errors.Is(err, sql.ErrNoRows) {
		return page, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取 Bangumi 账户失败: %w", err)
	}
	page.Connected = true
	page.Username = account.Username
	page.Nickname = account.Nickname
	page.AvatarURL = account.AvatarURL

	cacheKey := fmt.Sprintf("%d|%d|%d|%d|%d", account.Generation, account.ConnectedAt.UnixNano(), collectionType, offset, limit)
	var cached *models.BangumiCollectionsPage
	if !refresh {
		cached = s.Store.CachedBangumiPage(userID, cacheKey)
		if cached != nil && !cached.Stale {
			if err := s.applyUnsynced(userID, cached); err != nil {
				return nil, err
			}
			return cached, nil
		}
	} else if bgmlimit.CurrentHealth().State == "offline" {
		s.ProbeNow()
	}
	if bgmlimit.CurrentHealth().State == "offline" {
		if cached != nil {
			if err := s.applyUnsynced(userID, cached); err != nil {
				return nil, err
			}
			return cached, nil
		}
		return nil, fmt.Errorf("%w: 正在自动探测，请稍后再试", ErrCollectionsUpstream)
	}

	token, legacy, err := s.decryptUserToken(account.UserID, account.TokenEnc)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrCollectionsReconnect, err)
	}
	if legacy {
		s.migrateLegacyToken(account, token)
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	started := time.Now()
	remote, err := s.clientFor(token).Collections(ctx, account.Username, collectionType, offset, limit)
	if err != nil {
		log.Printf("Bangumi 收藏请求失败 user=%s api=%s use_proxy=%v 耗时=%s: %s",
			account.Username, s.Cfg.BGM.APIBase, s.Cfg.BGM.UseProxy,
			time.Since(started).Round(time.Millisecond), describeCollectionsError(err))
		var apiErr *APIError
		if cached != nil && (!errors.As(err, &apiErr) || apiErr.Status == 408 || apiErr.Status == 429 || apiErr.Status >= 500) {
			if cacheErr := s.applyUnsynced(userID, cached); cacheErr != nil {
				return nil, cacheErr
			}
			return cached, nil
		}
		return nil, sanitizeCollectionsError(err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		log.Printf("Bangumi 收藏请求较慢 user=%s use_proxy=%v 耗时=%s（共 %d 条）",
			account.Username, s.Cfg.BGM.UseProxy, elapsed.Round(time.Millisecond), remote.Total)
	}

	subjectIDs := make([]int, 0, len(remote.Data))
	for _, collection := range remote.Data {
		subjectID := collection.SubjectID
		if subjectID <= 0 {
			subjectID = collection.Subject.ID
		}
		if subjectID > 0 {
			subjectIDs = append(subjectIDs, subjectID)
		}
	}
	localItems, err := s.Store.LocalItemsByBGMIDs(subjectIDs)
	if err != nil {
		return nil, fmt.Errorf("匹配本地媒体库失败: %w", err)
	}

	for _, collection := range remote.Data {
		subject := collection.Subject
		subjectID := collection.SubjectID
		if subjectID <= 0 {
			subjectID = subject.ID
		}
		if subjectID <= 0 {
			continue
		}
		local := localItems[subjectID]
		page.Items = append(page.Items, models.BangumiCollectionItem{
			SubjectID: subjectID,
			Name:      subject.Name,
			NameCN:    subject.NameCN,
			Summary:   subject.Summary,
			// 官方 Images 里 common 是 400px 版本，足够填满海报墙卡片；
			// large 是原图，一卷 50 部会把代理和带宽拖得很慢。
			CoverURL:       proxyCoverURL(firstNonEmpty(subject.Images.Common, subject.Images.Medium, subject.Images.Small, subject.Images.Grid, subject.Images.Large)),
			Date:           subject.Date,
			Eps:            subject.Eps,
			Score:          subject.Score,
			Rank:           subject.Rank,
			CollectionType: collection.Type,
			EpStatus:       collection.EpStatus,
			UpdatedAt:      collection.UpdatedAt,
			LocalItemID:    local.ID,
			LocalItemType:  local.Type,
		})
	}
	page.Total = max(remote.Total, 0)
	page.HasMore = offset+len(remote.Data) < page.Total
	if refresh {
		// Drop pages from the previous pull so other filters or offsets do not
		// keep serving older ep_status after an explicit refresh.
		_ = s.Store.ExpireBangumiPages(userID)
	}
	if err := s.applyUnsynced(userID, page); err != nil {
		return nil, err
	}
	if err := s.Store.CacheBangumiPage(account, cacheKey, page); err != nil {
		log.Printf("Bangumi 收藏缓存写入失败: %v", err)
	}
	return page, nil
}

func (s *Service) applyUnsynced(userID int64, page *models.BangumiCollectionsPage) error {
	ids := make([]int, 0, len(page.Items))
	for _, item := range page.Items {
		ids = append(ids, item.SubjectID)
	}
	unsynced, err := s.Store.BangumiUnsyncedSubjects(userID, ids)
	if err != nil {
		return fmt.Errorf("读取 Bangumi 同步队列失败: %w", err)
	}
	for i := range page.Items {
		page.Items[i].Unsynced = unsynced[page.Items[i].SubjectID]
	}
	return nil
}

func sanitizeCollectionsError(err error) error {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		switch apiErr.Status {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Errorf("%w: Bangumi 令牌无效、已过期或无权读取收藏", ErrCollectionsUpstream)
		case http.StatusNotFound:
			return fmt.Errorf("%w: Bangumi 用户不存在", ErrCollectionsUpstream)
		case http.StatusTooManyRequests:
			return fmt.Errorf("%w: Bangumi 请求过于频繁,请稍后再试", ErrCollectionsUpstream)
		}
		return fmt.Errorf("%w: Bangumi 返回 HTTP %d", ErrCollectionsUpstream, apiErr.Status)
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return fmt.Errorf("%w: 请求 Bangumi 超时，请检查 BGM 网络或代理设置", ErrCollectionsUpstream)
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "connection refused"):
		return fmt.Errorf("%w: 无法连接 BGM 代理（代理未启动或端口不对）", ErrCollectionsUpstream)
	case strings.Contains(low, "no such host"), strings.Contains(low, "dns"):
		return fmt.Errorf("%w: 无法解析 api.bgm.tv（DNS 可能被污染，请开启代理）", ErrCollectionsUpstream)
	}
	return fmt.Errorf("%w: 无法连接 api.bgm.tv，请检查网络或 BGM 代理设置", ErrCollectionsUpstream)
}

// describeCollectionsError is for local logs only: keep the status code and
// transport reason, never an upstream body that could echo a credential.
func describeCollectionsError(err error) string {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return fmt.Sprintf("HTTP %d", apiErr.Status)
	}
	return err.Error()
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// proxyCoverURL only turns URLs that pass the strict host validation into
// same-origin endpoints. Invalid upstream values are omitted instead of being
// handed to the browser as a remote or arbitrary proxy target.
func proxyCoverURL(rawURL string) string {
	if _, err := parseCoverURL(rawURL); err != nil {
		return ""
	}
	return "/api/bangumi/cover?url=" + url.QueryEscape(rawURL)
}
