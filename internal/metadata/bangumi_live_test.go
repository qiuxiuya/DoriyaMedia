package metadata

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"doriyamedia/internal/config"
	"doriyamedia/internal/db"
	"doriyamedia/internal/models"
)

func testBGMConfig(url string) *config.Config {
	cfg := config.Defaults()
	cfg.BGM.APIBase = url
	cfg.BGM.UseProxy = false
	cfg.BGM.RateLimit = 1000
	cfg.BGM.RateBurst = 100
	return cfg
}

func TestResolveBangumiEpisodeWalksSequelChain(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v0/subjects/100/subjects":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 200, "type": 2, "relation": "续集", "name": "S2"},
				{"id": 999, "type": 1, "relation": "续集", "name": "book"},
			})
		case "/v0/subjects/300/subjects":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case "/v0/episodes":
			id := r.URL.Query().Get("subject_id")
			switch id {
			case "200":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data":  []map[string]any{{"id": 555, "type": 0, "ep": 5, "sort": 5, "name": "ep5"}},
					"total": 1,
				})
			case "300":
				data := []map[string]any{}
				for i := 1; i <= 12; i++ {
					data = append(data, map[string]any{"id": i, "type": 0, "ep": i, "sort": i, "name": "s1"})
				}
				for i := 1; i <= 12; i++ {
					data = append(data, map[string]any{"id": 100 + i, "type": 0, "ep": i, "sort": 12 + i, "name": "s2"})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "total": len(data)})
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "total": 0})
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m := NewManager(nil, testBGMConfig(srv.URL))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	subjectID, episodeID, err := m.ResolveBangumiEpisode(ctx, 100, 1, 5)
	if err != nil {
		t.Fatalf("sequel chain resolve: %v", err)
	}
	if subjectID != 200 || episodeID != 555 {
		t.Fatalf("resolved = (%d,%d), want (200,555)", subjectID, episodeID)
	}

	// No sequel edge: the single subject holds both seasons, with ep resetting
	// at the season boundary. S2E5 must not return S1E5.
	m2 := NewManager(nil, testBGMConfig(srv.URL))
	subjectID, episodeID, err = m2.ResolveBangumiEpisode(ctx, 300, 1, 5)
	if err != nil {
		t.Fatalf("ep-reset resolve: %v", err)
	}
	if subjectID != 300 || episodeID != 105 {
		t.Fatalf("ep-reset resolved = (%d,%d), want (300,105)", subjectID, episodeID)
	}
}

func TestEnsureSeasonBGMIdentifiesSecondSeason(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "season.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v0/search/subjects":
			body, _ := io.ReadAll(r.Body)
			keyword := ""
			var req struct {
				Keyword string `json:"keyword"`
			}
			_ = json.Unmarshal(body, &req)
			keyword = req.Keyword
			if strings.Contains(keyword, "第二季") || strings.Contains(keyword, "Season 2") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": []map[string]any{{
						"id": 118335, "type": 2, "name": "進撃の巨人 Season 2",
						"name_cn": "进击的巨人 第二季", "date": "2017-04-01", "platform": "TV", "eps": 12,
					}},
					"total": 1,
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": []map[string]any{{
					"id": 55770, "type": 2, "name": "進撃の巨人", "name_cn": "进击的巨人",
					"date": "2013-04-06", "platform": "TV", "eps": 25,
				}},
				"total": 1,
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v0/subjects/118335":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 118335, "type": 2, "name": "進撃の巨人 Season 2", "name_cn": "进击的巨人 第二季",
				"date": "2017-04-01", "platform": "TV", "eps": 12, "summary": "s2",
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
	lib := &models.Library{Name: "test", Type: "series", SourceID: src.ID, Path: "/", Providers: `["bgm"]`}
	if err := store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	show := &models.Item{LibraryID: lib.ID, Type: "show", Name: "进击的巨人", OriginalTitle: "進撃の巨人", Year: 2013, BGMID: 55770}
	if err := store.InsertItem(show); err != nil {
		t.Fatal(err)
	}
	season := &models.Item{LibraryID: lib.ID, Type: "season", Name: "第 2 季", ParentID: &show.ID, Season: 2}
	if err := store.InsertItem(season); err != nil {
		t.Fatal(err)
	}
	m := NewManager(store, testBGMConfig(srv.URL))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m.ensureSeasonBGM(ctx, lib, show, season)
	if season.BGMID != 118335 {
		t.Fatalf("season BGMID = %d, want 118335", season.BGMID)
	}
	reloaded, err := store.ItemByID(season.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.BGMID != 118335 {
		t.Fatalf("stored season BGMID = %d, want 118335", reloaded.BGMID)
	}
}

func TestResolveBangumiEpisodeAcrossSplitParts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v0/subjects/500/subjects":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 600, "type": 2, "relation": "续集", "name": "Part 2"},
			})
		case "/v0/subjects/600/subjects":
			_ = json.NewEncoder(w).Encode([]map[string]any{})
		case "/v0/episodes":
			id := r.URL.Query().Get("subject_id")
			base := 0
			switch id {
			case "500":
				base = 500
			case "600":
				base = 600
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "total": 0})
				return
			}
			data := []map[string]any{}
			for i := 1; i <= 4; i++ {
				data = append(data, map[string]any{
					"id": base + i, "type": 0, "ep": i, "sort": i, "name": fmt.Sprintf("%s-%d", id, i),
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "total": len(data)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	m := NewManager(nil, testBGMConfig(srv.URL))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	subjectID, episodeID, err := m.ResolveBangumiEpisode(ctx, 500, 0, 2)
	if err != nil || subjectID != 500 || episodeID != 502 {
		t.Fatalf("Part1 ep2 = (%d,%d,%v), want (500,502)", subjectID, episodeID, err)
	}
	// Local season numbers both parts continuously: ep6 is Part 2's ep2.
	subjectID, episodeID, err = m.ResolveBangumiEpisode(ctx, 500, 0, 6)
	if err != nil || subjectID != 600 || episodeID != 602 {
		t.Fatalf("Part2 ep2 = (%d,%d,%v), want (600,602)", subjectID, episodeID, err)
	}
	if _, _, err := m.ResolveBangumiEpisode(ctx, 500, 0, 9); err == nil {
		t.Fatal("out-of-range episode should not resolve")
	}
}
