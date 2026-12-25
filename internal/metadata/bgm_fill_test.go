package metadata

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"doriyamedia/internal/db"
	"doriyamedia/internal/models"
)

func TestFillMissingBGMIDsAndManualBind(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "bgm.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v0/search/subjects":
			body, _ := io.ReadAll(r.Body)
			var req struct {
				Keyword string `json:"keyword"`
			}
			_ = json.Unmarshal(body, &req)
			var hit map[string]any
			switch {
			case strings.Contains(req.Keyword, "第二季"):
				hit = map[string]any{"id": 118335, "type": 2, "name": "進撃の巨人 Season 2", "name_cn": "进击的巨人 第二季", "date": "2017-04-01"}
			case strings.Contains(req.Keyword, "进击的巨人"):
				hit = map[string]any{"id": 55770, "type": 2, "name": "進撃の巨人", "name_cn": "进击的巨人", "date": "2013-04-06"}
			case strings.Contains(req.Keyword, "电影测试"):
				hit = map[string]any{"id": 501, "type": 2, "name": "电影测试", "name_cn": "电影测试", "date": "2020-01-01"}
			}
			data := []map[string]any{}
			if hit != nil {
				data = append(data, hit)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "total": len(data)})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v0/subjects/"):
			id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/v0/subjects/"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "type": 2, "name": "subject", "name_cn": "subject", "date": "2020-01-01",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "test", Type: "series", SourceID: src.ID, Path: "/", Providers: `["tmdb"]`}
	if err := store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	movie := &models.Item{LibraryID: lib.ID, Type: "movie", Name: "电影测试", Year: 2020}
	if err := store.InsertItem(movie); err != nil {
		t.Fatal(err)
	}
	show := &models.Item{LibraryID: lib.ID, Type: "show", Name: "进击的巨人", Year: 2013}
	if err := store.InsertItem(show); err != nil {
		t.Fatal(err)
	}
	season1 := &models.Item{LibraryID: lib.ID, Type: "season", Name: "第 1 季", ParentID: &show.ID, Season: 1}
	if err := store.InsertItem(season1); err != nil {
		t.Fatal(err)
	}
	season2 := &models.Item{LibraryID: lib.ID, Type: "season", Name: "第 2 季", ParentID: &show.ID, Season: 2}
	if err := store.InsertItem(season2); err != nil {
		t.Fatal(err)
	}
	already := &models.Item{LibraryID: lib.ID, Type: "movie", Name: "已补全", BGMID: 777}
	if err := store.InsertItem(already); err != nil {
		t.Fatal(err)
	}

	m := NewManager(store, testBGMConfig(srv.URL))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	missing, err := m.MissingBGMItems(lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(missing) != 3 {
		t.Fatalf("missing = %d, want 3 (show, movie, season 2): %+v", len(missing), missing)
	}
	seenTypes := map[string]int{}
	for _, it := range missing {
		seenTypes[it.Type]++
		if it.Type == "season" && it.ShowName != "进击的巨人" {
			t.Fatalf("season missing row show_name = %q", it.ShowName)
		}
	}
	if seenTypes["season"] != 1 || seenTypes["movie"] != 1 || seenTypes["show"] != 1 {
		t.Fatalf("missing types = %v", seenTypes)
	}

	res, err := m.FillMissingBGMIDs(ctx, lib)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 3 || res.Filled != 3 || res.Failed != 0 {
		t.Fatalf("fill result = %+v, want 3/3/0", res)
	}
	checkBGM := func(id int64, want int) *models.Item {
		t.Helper()
		got, err := store.ItemByID(id)
		if err != nil {
			t.Fatal(err)
		}
		if got.BGMID != want {
			t.Fatalf("item %d (%s) bgm_id = %d, want %d", id, got.Type, got.BGMID, want)
		}
		return got
	}
	gotMovie := checkBGM(movie.ID, 501)
	if gotMovie.Name != "电影测试" {
		t.Fatalf("movie name changed: %q", gotMovie.Name)
	}
	checkBGM(show.ID, 55770)
	checkBGM(season2.ID, 118335)
	if s1, _ := store.ItemByID(season1.ID); s1.BGMID != 0 {
		t.Fatalf("season 1 should inherit show, got bgm_id %d", s1.BGMID)
	}
	if still, _ := m.MissingBGMItems(lib.ID); len(still) != 0 {
		t.Fatalf("missing after fill = %d, want 0", len(still))
	}

	manual := &models.Item{LibraryID: lib.ID, Type: "movie", Name: "手动测试", Overview: "keep-me"}
	if err := store.InsertItem(manual); err != nil {
		t.Fatal(err)
	}
	bound, err := m.BindBGMID(ctx, manual.ID, 888)
	if err != nil {
		t.Fatal(err)
	}
	if bound.BGMID != 888 || bound.Overview != "keep-me" {
		t.Fatalf("manual bind = %+v", bound)
	}
	reloaded, _ := store.ItemByID(manual.ID)
	if reloaded.BGMID != 888 || reloaded.Overview != "keep-me" || reloaded.Name != "手动测试" {
		t.Fatalf("manual bind changed other fields: %+v", reloaded)
	}
	if _, err := m.BindBGMID(ctx, manual.ID, 0); err == nil {
		t.Fatal("bind bgm_id 0 should fail")
	}
}

func TestFillBGMIDSwitchAndOriginalTitleFallback(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "switch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost && r.URL.Path == "/v0/search/subjects" {
			body, _ := io.ReadAll(r.Body)
			var req struct {
				Keyword string `json:"keyword"`
			}
			_ = json.Unmarshal(body, &req)
			data := []map[string]any{}
			// Only the original title matches, so a localized-only query misses.
			if req.Keyword == "电影测试" {
				data = append(data, map[string]any{
					"id": 501, "type": 2, "name": "电影测试", "name_cn": "电影测试", "date": "2020-01-01",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "total": len(data)})
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v0/subjects/") {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 501, "type": 2, "name": "电影测试", "name_cn": "电影测试"})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "test", Type: "movie", SourceID: src.ID, Path: "/", Providers: `["tmdb"]`}
	if err := store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	it := &models.Item{LibraryID: lib.ID, Type: "movie", Name: "本地译名", OriginalTitle: "电影测试", Year: 2020}
	if err := store.InsertItem(it); err != nil {
		t.Fatal(err)
	}
	m := NewManager(store, testBGMConfig(srv.URL))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Switch off and no bgm provider: nothing may be fetched or written.
	m.fillMovieBGMIDIfEnabled(ctx, lib, it)
	if got, _ := store.ItemByID(it.ID); got.BGMID != 0 {
		t.Fatalf("off switch filled bgm_id %d", got.BGMID)
	}

	// Switch on: fills the id from TMDB's original title and keeps the title.
	lib.FillBGMID = true
	m.fillMovieBGMIDIfEnabled(ctx, lib, it)
	got, _ := store.ItemByID(it.ID)
	if got.BGMID != 501 || got.Name != "本地译名" {
		t.Fatalf("after fill: bgm_id=%d name=%q, want 501 / 本地译名", got.BGMID, got.Name)
	}
}

func TestFilledBGMItemsRefillAndOverwriteBind(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "filled.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v0/search/subjects":
			body, _ := io.ReadAll(r.Body)
			var req struct {
				Keyword string `json:"keyword"`
			}
			_ = json.Unmarshal(body, &req)
			data := []map[string]any{}
			if strings.Contains(req.Keyword, "CLANNAD") {
				data = append(data, map[string]any{
					"id": 876, "type": 2, "name": "CLANNAD 第二季", "name_cn": "CLANNAD 第二季",
					"date": "2008-10-02", "platform": "TV",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "total": len(data)})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v0/subjects/"):
			id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/v0/subjects/"))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": id, "type": 2, "name": "subject", "name_cn": "subject",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "Anime", Type: "series", SourceID: src.ID, Path: "/", Providers: `["tmdb"]`}
	if err := store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	show := &models.Item{LibraryID: lib.ID, Type: "show", Name: "CLANNAD", Year: 2007}
	if err := store.InsertItem(show); err != nil {
		t.Fatal(err)
	}
	season := &models.Item{LibraryID: lib.ID, Type: "season", Name: "第 2 季", ParentID: &show.ID, Season: 2, BGMID: 700}
	if err := store.InsertItem(season); err != nil {
		t.Fatal(err)
	}

	m := NewManager(store, testBGMConfig(srv.URL))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	filled, err := m.FilledBGMItems(lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(filled) != 1 || filled[0].BGMID != 700 || filled[0].ShowName != "CLANNAD" {
		t.Fatalf("filled list = %+v", filled)
	}

	res, err := m.RefillBGMIDsWithProgress(ctx, lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || res.Filled != 1 || res.Failed != 0 {
		t.Fatalf("refill result = %+v, want 1/1/0", res)
	}
	got, _ := store.ItemByID(season.ID)
	if got.BGMID != 876 {
		t.Fatalf("after refill bgm_id = %d, want 876", got.BGMID)
	}

	// A filled mapping is editable again: manual bind overwrites the id.
	if _, err := m.BindBGMID(ctx, season.ID, 987); err != nil {
		t.Fatal(err)
	}
	got, _ = store.ItemByID(season.ID)
	if got.BGMID != 987 {
		t.Fatalf("after manual overwrite bgm_id = %d, want 987", got.BGMID)
	}
}
