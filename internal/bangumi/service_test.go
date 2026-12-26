package bangumi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"doriyamedia/internal/bgmlimit"
	"doriyamedia/internal/config"
	"doriyamedia/internal/db"
	"doriyamedia/internal/metadata"
	"doriyamedia/internal/models"
)

func newTestServiceWithDB(t *testing.T) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.DB.Close() })
	cfg := config.Defaults()
	cfg.DataDir = dir
	cfg.BGM.UseProxy = false
	cfg.BGM.RateLimit = 1000
	cfg.BGM.RateBurst = 100
	meta := metadata.NewManager(store, cfg)
	return NewService(store, meta, cfg), dir
}

func addUserAndAccount(t *testing.T, s *Service, name string) *models.User {
	t.Helper()
	u := &models.User{Name: name, PassHash: "x", Salt: "y", Role: models.RoleUser, Status: models.StatusActive}
	if err := s.Store.CreateUser(u); err != nil {
		t.Fatal(err)
	}
	enc, err := s.encryptUserToken(u.ID, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	acc := &models.BangumiAccount{
		UserID: u.ID, Username: name, Nickname: name, TokenEnc: enc,
		SyncEnabled: true, ConnectedAt: time.Now(),
	}
	if err := s.Store.SaveBangumiCredential(acc); err != nil {
		t.Fatal(err)
	}
	return u
}

func addLibraryAndFile(t *testing.T, s *Service, userID int64, item *models.Item) *models.MediaFile {
	t.Helper()
	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := s.Store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "test", Type: "series", SourceID: src.ID, Path: "/", Providers: `["bgm"]`}
	if err := s.Store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	item.LibraryID = lib.ID
	if err := s.Store.InsertItem(item); err != nil {
		t.Fatal(err)
	}
	f := &models.MediaFile{ItemID: item.ID, SourceID: src.ID, Path: "/tmp/" + item.Name + ".mkv", Size: 1, MTime: 1}
	id, err := s.Store.UpsertFile(f)
	if err != nil {
		t.Fatal(err)
	}
	f.ID = id
	if err := s.Store.SaveProgress(&models.Progress{
		UserID: userID, FileID: f.ID, ItemID: item.ID,
		Position: 100, Duration: 100, Played: true,
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestResolveTargetSeasonMovieAndSpecialGate(t *testing.T) {
	s, _ := newTestServiceWithDB(t)
	u := addUserAndAccount(t, s, "alice")

	// Build a show -> season2 (own BGM subject) -> episode.
	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := s.Store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "test", Type: "series", SourceID: src.ID, Path: "/", Providers: `["bgm"]`}
	if err := s.Store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	show := &models.Item{LibraryID: lib.ID, Type: "show", Name: "show", BGMID: 100}
	if err := s.Store.InsertItem(show); err != nil {
		t.Fatal(err)
	}
	season2 := &models.Item{LibraryID: lib.ID, Type: "season", Name: "S2", ParentID: &show.ID, Season: 2, BGMID: 200}
	if err := s.Store.InsertItem(season2); err != nil {
		t.Fatal(err)
	}
	ep := &models.Item{LibraryID: lib.ID, Type: "episode", Name: "E5", ParentID: &season2.ID, Season: 2, Episode: 5, SourceEpisode: 5}
	if err := s.Store.InsertItem(ep); err != nil {
		t.Fatal(err)
	}
	f := &models.MediaFile{ItemID: ep.ID, SourceID: src.ID, Path: "/tmp/s2e5.mkv", Size: 1, MTime: 1}
	if id, err := s.Store.UpsertFile(f); err != nil {
		t.Fatal(err)
	} else {
		f.ID = id
	}
	target, err := s.resolveTarget(f.ID)
	if err != nil {
		t.Fatalf("resolveTarget season2: %v", err)
	}
	if target.Target != models.BangumiTargetEpisode || target.SubjectID != 200 || target.EpisodeNumber != 5 || target.SeasonNumber != 2 || target.SeasonHops != 0 {
		t.Fatalf("season2 target = %+v", target)
	}

	// Season without its own subject falls back to the show with season-1 hops.
	season2.BGMID = 0
	if err := s.Store.UpdateItemMeta(season2); err != nil {
		t.Fatal(err)
	}
	target, err = s.resolveTarget(f.ID)
	if err != nil {
		t.Fatalf("resolveTarget show fallback: %v", err)
	}
	if target.SubjectID != 100 || target.EpisodeNumber != 5 || target.SeasonHops != 1 {
		t.Fatalf("show fallback target = %+v", target)
	}

	// Special collections (91+: OAD/OVA/剧场版/SP) are refused rather than
	// marked as a main-story episode of the show.
	show2 := &models.Item{LibraryID: lib.ID, Type: "show", Name: "show2", BGMID: 300}
	if err := s.Store.InsertItem(show2); err != nil {
		t.Fatal(err)
	}
	special := &models.Item{LibraryID: lib.ID, Type: "season", Name: "OAD", ParentID: &show2.ID, Season: 91}
	if err := s.Store.InsertItem(special); err != nil {
		t.Fatal(err)
	}
	spEp := &models.Item{LibraryID: lib.ID, Type: "episode", Name: "OAD1", ParentID: &special.ID, Season: 91, Episode: 1, SourceEpisode: 1}
	if err := s.Store.InsertItem(spEp); err != nil {
		t.Fatal(err)
	}
	spFile := &models.MediaFile{ItemID: spEp.ID, SourceID: src.ID, Path: "/tmp/oad1.mkv", Size: 1, MTime: 1}
	if id, err := s.Store.UpsertFile(spFile); err != nil {
		t.Fatal(err)
	} else {
		spFile.ID = id
	}
	if _, err := s.resolveTarget(spFile.ID); err != errNotSyncable {
		t.Fatalf("special target err = %v, want errNotSyncable", err)
	}

	// Movies are subject-level targets.
	movie := &models.Item{LibraryID: lib.ID, Type: "movie", Name: "film", BGMID: 500}
	if err := s.Store.InsertItem(movie); err != nil {
		t.Fatal(err)
	}
	mf := &models.MediaFile{ItemID: movie.ID, SourceID: src.ID, Path: "/tmp/film.mkv", Size: 1, MTime: 1}
	if id, err := s.Store.UpsertFile(mf); err != nil {
		t.Fatal(err)
	} else {
		mf.ID = id
	}
	mt, err := s.resolveTarget(mf.ID)
	if err != nil {
		t.Fatalf("resolveTarget movie: %v", err)
	}
	if mt.Target != models.BangumiTargetMovie || mt.SubjectID != 500 {
		t.Fatalf("movie target = %+v", mt)
	}
	_ = u
}

func TestPrepareEpisodeCollectionStates(t *testing.T) {
	var mu sync.Mutex
	var calls []string
	collectionType := 1 // 想看
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/collections/100"):
			if status == http.StatusNotFound {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": collectionType, "ep_status": 3,
				"subject": map[string]any{"id": 100, "eps": 12},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/collections/100"):
			var body struct {
				Type int `json:"type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			calls = append(calls, "set="+string(rune('0'+body.Type)))
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := NewClient("tok", srv.URL, srv.Client())
	s := &Service{}
	ctx := context.Background()

	// 想看 -> 在看
	st, skip, err := s.prepareEpisodeCollection(ctx, client, "alice", 100)
	if err != nil || skip {
		t.Fatalf("wish state: skip=%v err=%v", skip, err)
	}
	if st == nil || st.EpStatus != 3 || st.Type != CollectionWish {
		t.Fatalf("wish state returned %+v, want the remote state with ep_status 3", st)
	}
	if !hasCall(calls, "POST /v0/users/-/collections/100") || !hasCall(calls, "set=3") {
		t.Fatalf("wish state did not move to 在看: %v", calls)
	}

	// 看过 -> skip entire write
	calls = nil
	collectionType = CollectionDone
	st, skip, err = s.prepareEpisodeCollection(ctx, client, "alice", 100)
	if err != nil || !skip {
		t.Fatalf("done state: skip=%v err=%v", skip, err)
	}
	if st == nil || st.Type != CollectionDone {
		t.Fatalf("done state returned %+v, want 看过", st)
	}
	if len(calls) != 1 {
		t.Fatalf("done state made unexpected writes: %v", calls)
	}

	// 404 -> create 在看
	calls = nil
	status = http.StatusNotFound
	st, skip, err = s.prepareEpisodeCollection(ctx, client, "alice", 100)
	if err != nil || skip {
		t.Fatalf("missing state: skip=%v err=%v", skip, err)
	}
	if st != nil {
		t.Fatalf("missing state returned %+v, want nil", st)
	}
	if !hasCall(calls, "set=3") {
		t.Fatalf("missing state did not create 在看: %v", calls)
	}
}

func TestSyncMovieWatchedModes(t *testing.T) {
	var lastPost int
	status := http.StatusNotFound
	existingType := CollectionDoing
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet:
			if status == http.StatusNotFound {
				http.Error(w, "not found", http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": existingType, "ep_status": 0,
				"subject": map[string]any{"id": 500, "eps": 1},
			})
		case r.Method == http.MethodPost:
			var body struct {
				Type int `json:"type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			lastPost = body.Type
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := NewClient("tok", srv.URL, srv.Client())
	ctx := context.Background()
	s := &Service{Cfg: config.Defaults()}

	s.Cfg.BGM.MovieAutoComplete = true
	if err := s.syncMovieWatched(ctx, client, "alice", 500); err != nil {
		t.Fatalf("auto movie: %v", err)
	}
	if lastPost != CollectionDone {
		t.Fatalf("auto movie set type %d, want 看过(2)", lastPost)
	}
	s.Cfg.BGM.MovieAutoComplete = false
	if err := s.syncMovieWatched(ctx, client, "alice", 500); err != nil {
		t.Fatalf("manual movie: %v", err)
	}
	if lastPost != CollectionDoing {
		t.Fatalf("manual movie set type %d, want 在看(3)", lastPost)
	}
}

func TestProcessOneEpisodeSyncFlow(t *testing.T) {
	bgmlimit.ResetForTest()
	s, _ := newTestServiceWithDB(t)
	u := addUserAndAccount(t, s, "alice")

	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v0/users/alice/collections/100":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": 1, "ep_status": 0,
				"subject": map[string]any{"id": 100, "eps": 12},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v0/users/-/collections/100":
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/v0/episodes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": 555, "type": 0, "ep": 5, "sort": 5, "name": "第5话", "name_cn": "第五话"},
				},
				"total": 1,
			})
		case r.Method == http.MethodPatch && r.URL.Path == "/v0/users/-/collections/100/episodes":
			var body struct {
				EpisodeID []int `json:"episode_id"`
				Type      int   `json:"type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.EpisodeID) != 1 || body.EpisodeID[0] != 555 || body.Type != 2 {
				t.Errorf("mark body = %+v", body)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s.Cfg.BGM.APIBase = srv.URL

	show := &models.Item{LibraryID: 0, Type: "show", Name: "show", BGMID: 100}
	// addLibraryAndFile assigns library; show inserted inside helper after lib.
	// Build the hierarchy manually so IDs are available.
	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := s.Store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "test", Type: "series", SourceID: src.ID, Path: "/", Providers: `["bgm"]`}
	if err := s.Store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	show.LibraryID = lib.ID
	if err := s.Store.InsertItem(show); err != nil {
		t.Fatal(err)
	}
	season := &models.Item{LibraryID: lib.ID, Type: "season", Name: "第 1 季", ParentID: &show.ID, Season: 1}
	if err := s.Store.InsertItem(season); err != nil {
		t.Fatal(err)
	}
	ep := &models.Item{LibraryID: lib.ID, Type: "episode", Name: "第 5 集", ParentID: &season.ID, Season: 1, Episode: 5, SourceEpisode: 5}
	if err := s.Store.InsertItem(ep); err != nil {
		t.Fatal(err)
	}
	f := &models.MediaFile{ItemID: ep.ID, SourceID: src.ID, Path: "/tmp/e5.mkv", Size: 1, MTime: 1}
	fileID, err := s.Store.UpsertFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Store.SaveProgress(&models.Progress{
		UserID: u.ID, FileID: fileID, ItemID: ep.ID,
		Position: 100, Duration: 100, Played: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnqueueWatched(u.ID, fileID); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	more, err := s.processOne(context.Background())
	if err != nil {
		t.Fatalf("processOne: %v", err)
	}
	if !more {
		t.Fatal("expected a job to be processed")
	}
	var done int
	if err := s.Store.DB.QueryRow(`SELECT COUNT(*) FROM bangumi_sync_jobs WHERE user_id=? AND status='done'`, u.ID).Scan(&done); err != nil {
		t.Fatal(err)
	}
	if done != 1 {
		t.Fatalf("done jobs = %d, want 1", done)
	}
	if !hasCall(calls, "POST /v0/users/-/collections/100") {
		t.Fatalf("collection was not moved to 在看: %v", calls)
	}
	if !hasCall(calls, "PATCH /v0/users/-/collections/100/episodes") {
		t.Fatalf("episode was not marked watched: %v", calls)
	}
}

func TestEnqueueDistinguishesSeasonsAndMovies(t *testing.T) {
	s, dir := newTestServiceWithDB(t)
	u := addUserAndAccount(t, s, "alice")
	f := addLibraryAndFile(t, s, u.ID, &models.Item{Type: "episode", Name: "seed", Season: 1, Episode: 1, SourceEpisode: 1})
	now := time.Now()
	if err := s.Store.EnqueueBangumiSync(u.ID, f.ID, models.BangumiTargetEpisode, 100, 5, 1, 0, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.EnqueueBangumiSync(u.ID, f.ID, models.BangumiTargetEpisode, 100, 5, 2, 1, now); err != nil {
		t.Fatal(err)
	}
	// Same season+episode is a duplicate no-op.
	if err := s.Store.EnqueueBangumiSync(u.ID, f.ID, models.BangumiTargetEpisode, 100, 5, 2, 1, now); err != nil {
		t.Fatal(err)
	}
	// Movie jobs dedupe on subject rather than episode.
	if err := s.Store.EnqueueBangumiSync(u.ID, f.ID, models.BangumiTargetMovie, 500, 0, 0, 0, now); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.EnqueueBangumiSync(u.ID, f.ID, models.BangumiTargetMovie, 500, 0, 0, 0, now); err != nil {
		t.Fatal(err)
	}
	var episodes, movies int
	if err := s.Store.DB.QueryRow(`SELECT COUNT(*) FROM bangumi_sync_jobs WHERE user_id=? AND target_kind='episode'`, u.ID).Scan(&episodes); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.DB.QueryRow(`SELECT COUNT(*) FROM bangumi_sync_jobs WHERE user_id=? AND target_kind='movie'`, u.ID).Scan(&movies); err != nil {
		t.Fatal(err)
	}
	if episodes != 2 || movies != 1 {
		t.Fatalf("jobs episode=%d movie=%d, want 2 and 1", episodes, movies)
	}
	// Re-running migrations (a restart) must not collapse S01E05 and S02E05.
	if err := s.Store.DB.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := db.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.DB.Close()
	var after int
	if err := reopened.DB.QueryRow(`SELECT COUNT(*) FROM bangumi_sync_jobs WHERE user_id=? AND target_kind='episode'`, u.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != 2 {
		t.Fatalf("episode jobs after restart = %d, want 2", after)
	}
}

func TestEnqueueFavoriteMarksWatching(t *testing.T) {
	bgmlimit.ResetForTest()
	s, _ := newTestServiceWithDB(t)
	u := addUserAndAccount(t, s, "alice")

	var mu sync.Mutex
	var calls []string
	var postedType int
	collectionType := CollectionWish
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v0/users/alice/collections/100":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": collectionType, "ep_status": 0,
				"subject": map[string]any{"id": 100, "eps": 12},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v0/users/-/collections/100":
			var body struct {
				Type int `json:"type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			postedType = body.Type
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s.Cfg.BGM.APIBase = srv.URL

	show := &models.Item{Type: "show", Name: "favorite show", BGMID: 100}
	addLibraryAndFile(t, s, u.ID, show)
	if err := s.Store.SetFavorite(u.ID, show.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.EnqueueFavorite(u.ID, show.ID); err != nil {
		t.Fatalf("EnqueueFavorite: %v", err)
	}
	more, err := s.processOne(context.Background())
	if err != nil || !more {
		t.Fatalf("processOne: more=%v err=%v", more, err)
	}
	if postedType != CollectionDoing {
		t.Fatalf("favorite set collection type %d, want 在看(3): %v", postedType, calls)
	}
	var done int
	if err := s.Store.DB.QueryRow(`SELECT COUNT(*) FROM bangumi_sync_jobs
		WHERE user_id=? AND target_kind='favorite' AND status='done'`, u.ID).Scan(&done); err != nil {
		t.Fatal(err)
	}
	if done != 1 {
		t.Fatalf("favorite done jobs = %d, want 1", done)
	}

	// Favoriting a title Bangumi already marks 看过 must not reopen it.
	collectionType = CollectionDone
	postedType = 0
	if err := s.EnqueueFavorite(u.ID, show.ID); err != nil {
		t.Fatalf("EnqueueFavorite done: %v", err)
	}
	if _, err := s.processOne(context.Background()); err != nil {
		t.Fatalf("processOne done: %v", err)
	}
	if postedType != 0 {
		t.Fatalf("favorite reopened a 看过 subject with type %d", postedType)
	}

	// Disabling the option leaves local favorites purely local.
	s.Cfg.BGM.FavoriteMarkWatching = false
	if err := s.EnqueueFavorite(u.ID, show.ID); err != nil {
		t.Fatalf("EnqueueFavorite disabled: %v", err)
	}
	if more, err := s.processOne(context.Background()); err != nil || more {
		t.Fatalf("disabled favorite should not enqueue: more=%v err=%v", more, err)
	}
}

func TestFavoriteStateSyncsCompletionAndUnfavorite(t *testing.T) {
	bgmlimit.ResetForTest()
	s, _ := newTestServiceWithDB(t)
	u := addUserAndAccount(t, s, "alice")

	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := s.Store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "test", Type: "series", SourceID: src.ID, Path: "/", Providers: `["bgm"]`}
	if err := s.Store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	makeShow := func(bgmID int, watched bool) *models.Item {
		t.Helper()
		show := &models.Item{LibraryID: lib.ID, Type: "show", Name: fmt.Sprintf("show %d", bgmID), BGMID: bgmID}
		if err := s.Store.InsertItem(show); err != nil {
			t.Fatal(err)
		}
		season := &models.Item{LibraryID: lib.ID, Type: "season", ParentID: &show.ID, Name: "S1", Season: 1}
		if err := s.Store.InsertItem(season); err != nil {
			t.Fatal(err)
		}
		ep := &models.Item{LibraryID: lib.ID, Type: "episode", ParentID: &season.ID, Name: "E1", Season: 1, Episode: 1}
		if err := s.Store.InsertItem(ep); err != nil {
			t.Fatal(err)
		}
		f := &models.MediaFile{ItemID: ep.ID, SourceID: src.ID, Path: fmt.Sprintf("/tmp/%d.mkv", bgmID), Size: 1, MTime: 1}
		id, err := s.Store.UpsertFile(f)
		if err != nil {
			t.Fatal(err)
		}
		f.ID = id
		if watched {
			if err := s.Store.SaveProgress(&models.Progress{
				UserID: u.ID, FileID: f.ID, ItemID: ep.ID, Position: 100, Duration: 100, Played: true,
			}); err != nil {
				t.Fatal(err)
			}
		}
		return show
	}
	watchedShow := makeShow(100, true)
	unfinishedShow := makeShow(200, false)

	var mu sync.Mutex
	collectionType := 0 // 0 means the collection is absent (404)
	postedType := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v0/users/alice/collections/"):
			if collectionType == 0 {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": collectionType, "ep_status": 0,
				"subject": map[string]any{"id": 100, "eps": 12},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v0/users/-/collections/"):
			var body struct {
				Type int `json:"type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			postedType = body.Type
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s.Cfg.BGM.APIBase = srv.URL

	process := func() {
		t.Helper()
		if more, err := s.processOne(context.Background()); err != nil || !more {
			t.Fatalf("processOne: more=%v err=%v", more, err)
		}
	}

	// A finished show becomes 看过 even when favorited.
	if err := s.Store.SetFavorite(u.ID, watchedShow.ID, true); err != nil {
		t.Fatal(err)
	}
	collectionType, postedType = 0, 0
	if err := s.EnqueueFavorite(u.ID, watchedShow.ID); err != nil {
		t.Fatal(err)
	}
	process()
	if postedType != CollectionDone {
		t.Fatalf("favorite completed show set type %d, want 看过(2)", postedType)
	}

	// Unfavoriting an unfinished title moves it from 在看 to 抛弃.
	collectionType, postedType = CollectionDoing, 0
	if err := s.EnqueueFavorite(u.ID, unfinishedShow.ID); err != nil {
		t.Fatal(err)
	}
	process()
	if postedType != CollectionDrop {
		t.Fatalf("unfavorite unfinished show set type %d, want 抛弃(5)", postedType)
	}

	// Unfavoriting an unfinished title leaves other existing states untouched.
	for _, state := range []int{CollectionWish, CollectionOnHold, CollectionDone, CollectionDrop} {
		collectionType, postedType = state, 0
		if err := s.EnqueueFavorite(u.ID, unfinishedShow.ID); err != nil {
			t.Fatal(err)
		}
		process()
		if postedType != 0 {
			t.Fatalf("unfavorite changed existing state %d to %d", state, postedType)
		}
	}

	// Unfavoriting a finished title moves it to 看过.
	if err := s.Store.ClearFavoriteTree(u.ID, watchedShow.ID); err != nil {
		t.Fatal(err)
	}
	collectionType, postedType = CollectionDoing, 0
	if err := s.EnqueueFavorite(u.ID, watchedShow.ID); err != nil {
		t.Fatal(err)
	}
	process()
	if postedType != CollectionDone {
		t.Fatalf("unfavorite completed show set type %d, want 看过(2)", postedType)
	}
}

// A favorite belongs to the whole title. A multi-season show binds each season
// to its own Bangumi subject, and episode progress may resolve later seasons
// through the sequel chain, so unfavoriting must reconcile every subject —
// leaving a season in 在看 is the bug this guards against.
func TestFavoriteStateReconcilesEverySeasonSubject(t *testing.T) {
	bgmlimit.ResetForTest()
	s, _ := newTestServiceWithDB(t)
	u := addUserAndAccount(t, s, "alice")

	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := s.Store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "test", Type: "series", SourceID: src.ID, Path: "/", Providers: `["bgm"]`}
	if err := s.Store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	mkShow := func(name string, showBGM, season2BGM int) (show, season2 *models.Item, file2 *models.MediaFile) {
		t.Helper()
		show = &models.Item{LibraryID: lib.ID, Type: "show", Name: name, BGMID: showBGM}
		if err := s.Store.InsertItem(show); err != nil {
			t.Fatal(err)
		}
		season1 := &models.Item{LibraryID: lib.ID, Type: "season", ParentID: &show.ID, Name: "S1", Season: 1}
		if err := s.Store.InsertItem(season1); err != nil {
			t.Fatal(err)
		}
		season2 = &models.Item{LibraryID: lib.ID, Type: "season", ParentID: &show.ID, Name: "S2", Season: 2, BGMID: season2BGM}
		if err := s.Store.InsertItem(season2); err != nil {
			t.Fatal(err)
		}
		ep1 := &models.Item{LibraryID: lib.ID, Type: "episode", ParentID: &season1.ID, Name: "E1", Season: 1, Episode: 1, SourceEpisode: 1}
		if err := s.Store.InsertItem(ep1); err != nil {
			t.Fatal(err)
		}
		ep2 := &models.Item{LibraryID: lib.ID, Type: "episode", ParentID: &season2.ID, Name: "E1", Season: 2, Episode: 1, SourceEpisode: 1}
		if err := s.Store.InsertItem(ep2); err != nil {
			t.Fatal(err)
		}
		for _, pair := range []struct {
			ep   *models.Item
			path string
		}{{ep1, "/tmp/" + name + "-s1e1.mkv"}, {ep2, "/tmp/" + name + "-s2e1.mkv"}} {
			f := &models.MediaFile{ItemID: pair.ep.ID, SourceID: src.ID, Path: pair.path, Size: 1, MTime: 1}
			id, err := s.Store.UpsertFile(f)
			if err != nil {
				t.Fatal(err)
			}
			f.ID = id
			if pair.ep == ep2 {
				file2 = f
			}
		}
		return show, season2, file2
	}

	boundShow, _, boundFile2 := mkShow("bound", 100, 200)
	sequelShow, _, _ := mkShow("sequel", 300, 0)
	seasonOnly, _, _ := mkShow("season-only", 0, 500)

	var mu sync.Mutex
	types := map[int]int{}
	posted := map[int]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v0/users/alice/collections/"):
			id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/v0/users/alice/collections/"))
			tp := types[id]
			if tp == 0 {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": tp, "ep_status": 0,
				"subject": map[string]any{"id": id, "eps": 12},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v0/users/-/collections/"):
			id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/v0/users/-/collections/"))
			var body struct {
				Type int `json:"type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			types[id] = body.Type
			posted[id] = body.Type
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/v0/subjects/300/subjects":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 400, "type": 2, "relation": "续集"}})
		case r.Method == http.MethodGet && r.URL.Path == "/v0/subjects/100/subjects":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s.Cfg.BGM.APIBase = srv.URL

	process := func() {
		t.Helper()
		if more, err := s.processOne(context.Background()); err != nil || !more {
			t.Fatalf("processOne: more=%v err=%v", more, err)
		}
	}
	reset := func() {
		mu.Lock()
		defer mu.Unlock()
		posted = map[int]int{}
	}
	postedType := func(id int) int {
		mu.Lock()
		defer mu.Unlock()
		return posted[id]
	}

	// Unfavoriting a two-season show moves both bound subjects still in 在看
	// to 抛弃.
	types[100], types[200] = CollectionDoing, CollectionDoing
	if err := s.EnqueueFavorite(u.ID, boundShow.ID); err != nil {
		t.Fatal(err)
	}
	process()
	if postedType(100) != CollectionDrop || postedType(200) != CollectionDrop {
		t.Fatalf("unfavorite posted types = %v, want both 抛弃(5)", posted)
	}

	// Favoriting it marks both subjects 在看.
	reset()
	if err := s.Store.SetFavorite(u.ID, boundShow.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := s.EnqueueFavorite(u.ID, boundShow.ID); err != nil {
		t.Fatal(err)
	}
	process()
	if postedType(100) != CollectionDoing || postedType(200) != CollectionDoing {
		t.Fatalf("favorite posted types = %v, want both 在看", posted)
	}

	// A finished season goes to 看过 while the unfinished season moves from 在看
	// to 抛弃.
	reset()
	if err := s.Store.ClearFavoriteTree(u.ID, boundShow.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.SaveProgress(&models.Progress{
		UserID: u.ID, FileID: boundFile2.ID, ItemID: boundFile2.ItemID,
		Position: 100, Duration: 100, Played: true,
	}); err != nil {
		t.Fatal(err)
	}
	types[100], types[200] = CollectionDoing, CollectionDoing
	if err := s.EnqueueFavorite(u.ID, boundShow.ID); err != nil {
		t.Fatal(err)
	}
	process()
	if postedType(200) != CollectionDone {
		t.Fatalf("finished season subject type = %d, want 看过(2)", postedType(200))
	}
	if postedType(100) != CollectionDrop {
		t.Fatalf("unfinished season subject type = %d, want 抛弃(5)", postedType(100))
	}

	// A later season with no own id resolves through the sequel chain.
	reset()
	types[300], types[400] = CollectionDoing, CollectionDoing
	if err := s.EnqueueFavorite(u.ID, sequelShow.ID); err != nil {
		t.Fatal(err)
	}
	process()
	if postedType(300) != CollectionDrop || postedType(400) != CollectionDrop {
		t.Fatalf("sequel unfavorite posted type = %d, want 抛弃(5)", postedType(300))
	}

	// A title whose own row has no bgm id is still synced when a season carries one.
	reset()
	types[500] = CollectionDoing
	if err := s.EnqueueFavorite(u.ID, seasonOnly.ID); err != nil {
		t.Fatal(err)
	}
	process()
	if postedType(500) != CollectionDrop {
		t.Fatalf("season-only unfavorite posted type = %d, want 抛弃(5)", postedType(500))
	}
}

func TestProcessOneSkipsEpisodeAlreadyMarked(t *testing.T) {
	bgmlimit.ResetForTest()
	s, _ := newTestServiceWithDB(t)
	s.Cfg.BGM.AnimeAutoComplete = false
	u := addUserAndAccount(t, s, "alice")

	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v0/users/alice/collections/100":
			// 在看，Bangumi 已标记到第 5 集。
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": CollectionDoing, "ep_status": 5,
				"subject": map[string]any{"id": 100, "eps": 12},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v0/episodes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": 555, "type": 0, "ep": 5, "sort": 5, "name": "第5话"},
				},
				"total": 1,
			})
		case r.Method == http.MethodPatch:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s.Cfg.BGM.APIBase = srv.URL

	show := &models.Item{Type: "show", Name: "show", BGMID: 100}
	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := s.Store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "test", Type: "series", SourceID: src.ID, Path: "/", Providers: `["bgm"]`}
	if err := s.Store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	show.LibraryID = lib.ID
	if err := s.Store.InsertItem(show); err != nil {
		t.Fatal(err)
	}
	season := &models.Item{LibraryID: lib.ID, Type: "season", Name: "第 1 季", ParentID: &show.ID, Season: 1}
	if err := s.Store.InsertItem(season); err != nil {
		t.Fatal(err)
	}
	ep := &models.Item{LibraryID: lib.ID, Type: "episode", Name: "第 5 集", ParentID: &season.ID, Season: 1, Episode: 5, SourceEpisode: 5}
	if err := s.Store.InsertItem(ep); err != nil {
		t.Fatal(err)
	}
	f := &models.MediaFile{ItemID: ep.ID, SourceID: src.ID, Path: "/tmp/e5.mkv", Size: 1, MTime: 1}
	fileID, err := s.Store.UpsertFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Store.SaveProgress(&models.Progress{
		UserID: u.ID, FileID: fileID, ItemID: ep.ID,
		Position: 100, Duration: 100, Played: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnqueueWatched(u.ID, fileID); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	more, err := s.processOne(context.Background())
	if err != nil || !more {
		t.Fatalf("processOne: more=%v err=%v", more, err)
	}
	if hasCall(calls, "PATCH /v0/users/-/collections/100/episodes") {
		t.Fatalf("already watched episode was patched again: %v", calls)
	}
	var done int
	if err := s.Store.DB.QueryRow(`SELECT COUNT(*) FROM bangumi_sync_jobs WHERE user_id=? AND status='done'`, u.ID).Scan(&done); err != nil {
		t.Fatal(err)
	}
	if done != 1 {
		t.Fatalf("done jobs = %d, want 1", done)
	}
}

func TestProcessOneSkipReusesCollectionStateForAutoComplete(t *testing.T) {
	bgmlimit.ResetForTest()
	s, _ := newTestServiceWithDB(t)
	s.Cfg.BGM.AnimeAutoComplete = true
	u := addUserAndAccount(t, s, "alice")

	var mu sync.Mutex
	collectionReads := 0
	postedType := 0
	patchCalls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v0/users/alice/collections/100":
			collectionReads++
			// 在看且全部 12 集都已标记。
			_ = json.NewEncoder(w).Encode(map[string]any{
				"type": CollectionDoing, "ep_status": 12,
				"subject": map[string]any{"id": 100, "eps": 12},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v0/episodes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{
					{"id": 555, "type": 0, "ep": 5, "sort": 5, "name": "第5话"},
				},
				"total": 1,
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v0/users/-/collections/100":
			var body struct {
				Type int `json:"type"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			postedType = body.Type
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case r.Method == http.MethodPatch:
			patchCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	s.Cfg.BGM.APIBase = srv.URL

	show := &models.Item{Type: "show", Name: "show", BGMID: 100}
	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := s.Store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "test", Type: "series", SourceID: src.ID, Path: "/", Providers: `["bgm"]`}
	if err := s.Store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	show.LibraryID = lib.ID
	if err := s.Store.InsertItem(show); err != nil {
		t.Fatal(err)
	}
	season := &models.Item{LibraryID: lib.ID, Type: "season", Name: "第 1 季", ParentID: &show.ID, Season: 1}
	if err := s.Store.InsertItem(season); err != nil {
		t.Fatal(err)
	}
	ep := &models.Item{LibraryID: lib.ID, Type: "episode", Name: "第 5 集", ParentID: &season.ID, Season: 1, Episode: 5, SourceEpisode: 5}
	if err := s.Store.InsertItem(ep); err != nil {
		t.Fatal(err)
	}
	f := &models.MediaFile{ItemID: ep.ID, SourceID: src.ID, Path: "/tmp/e5.mkv", Size: 1, MTime: 1}
	fileID, err := s.Store.UpsertFile(f)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Store.SaveProgress(&models.Progress{
		UserID: u.ID, FileID: fileID, ItemID: ep.ID,
		Position: 100, Duration: 100, Played: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.EnqueueWatched(u.ID, fileID); err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	if _, err := s.processOne(context.Background()); err != nil {
		t.Fatalf("processOne: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if patchCalls != 0 {
		t.Fatalf("already watched episode was patched %d times", patchCalls)
	}
	if postedType != CollectionDone {
		t.Fatalf("auto-complete posted type %d, want 看过(2)", postedType)
	}
	if collectionReads != 1 {
		t.Fatalf("collection was read %d times, want one read reused for the skip and archive", collectionReads)
	}
}

func TestCollectionsRefreshBypassesCache(t *testing.T) {
	bgmlimit.ResetForTest()
	s, _ := newTestServiceWithDB(t)
	u := addUserAndAccount(t, s, "alice")

	var mu sync.Mutex
	requests := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		epStatus := requests
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"total": 1, "limit": 50, "offset": 0,
			"data": []map[string]any{{
				"subject_id": 100, "type": CollectionDoing, "ep_status": epStatus,
				"subject": map[string]any{"id": 100, "name": "Show", "eps": 12},
			}},
		})
	}))
	defer srv.Close()
	s.clientFor = func(token string) *Client {
		return NewClient(token, srv.URL, srv.Client())
	}
	ctx := context.Background()
	requestCount := func() int {
		mu.Lock()
		defer mu.Unlock()
		return requests
	}

	first, err := s.Collections(ctx, u.ID, 3, 0, 50, false)
	if err != nil {
		t.Fatalf("Collections: %v", err)
	}
	if len(first.Items) != 1 || first.Items[0].EpStatus != 1 {
		t.Fatalf("first page = %+v", first.Items)
	}
	second, err := s.Collections(ctx, u.ID, 3, 0, 50, false)
	if err != nil {
		t.Fatalf("Collections cached: %v", err)
	}
	if second.Items[0].EpStatus != 1 || second.Items[0].Unsynced || requestCount() != 1 {
		t.Fatalf("cached page = %+v requests=%d, want cached page without an unsynced job",
			second.Items[0], requestCount())
	}
	file := addLibraryAndFile(t, s, u.ID, &models.Item{Type: "movie", Name: "Show", BGMID: 100})
	if err := s.Store.EnqueueBangumiSync(u.ID, file.ID, models.BangumiTargetMovie, 100, 0, 0, 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	queued, err := s.Collections(ctx, u.ID, 3, 0, 50, false)
	if err != nil || !queued.Items[0].Unsynced || requestCount() != 1 {
		t.Fatalf("cached queued item = %+v requests=%d err=%v", queued, requestCount(), err)
	}
	if _, err := s.Store.DB.Exec(`UPDATE bangumi_sync_jobs SET status='done' WHERE user_id=? AND subject_id=100`, u.ID); err != nil {
		t.Fatal(err)
	}
	settled, err := s.Collections(ctx, u.ID, 3, 0, 50, false)
	if err != nil || settled.Items[0].Unsynced || requestCount() != 1 {
		t.Fatalf("cached completed item = %+v requests=%d err=%v", settled, requestCount(), err)
	}
	refreshed, err := s.Collections(ctx, u.ID, 3, 0, 50, true)
	if err != nil {
		t.Fatalf("Collections refresh: %v", err)
	}
	if refreshed.Items[0].EpStatus != 2 || requestCount() != 2 {
		t.Fatalf("refreshed page ep_status=%d requests=%d, want fresh ep_status 2",
			refreshed.Items[0].EpStatus, requestCount())
	}
	after, err := s.Collections(ctx, u.ID, 3, 0, 50, false)
	if err != nil {
		t.Fatalf("Collections after refresh: %v", err)
	}
	if after.Items[0].EpStatus != 2 || requestCount() != 2 {
		t.Fatalf("page after refresh ep_status=%d requests=%d, want the refreshed cache",
			after.Items[0].EpStatus, requestCount())
	}
}

func hasCall(calls []string, want string) bool {
	for _, c := range calls {
		if c == want {
			return true
		}
	}
	return false
}
