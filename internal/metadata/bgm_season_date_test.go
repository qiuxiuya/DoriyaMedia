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

// A sequel whose Bangumi title does not declare a season ("CLANNAD 〜AFTER
// STORY〜") must still be identified from the TMDB season premiere date. The
// base entry and a teaser from the same year must lose to it.
func TestPickBGMSeasonDatedUsesPremiereDate(t *testing.T) {
	results := []BgmSubject{
		{ID: 51, Type: BgmTypeAnime, Name: "CLANNAD -クラナド-", NameCN: "CLANNAD", Year: 2007, EndDate: "2007-10-04", Platform: "TV"},
		{ID: 876, Type: BgmTypeAnime, Name: "CLANNAD 〜AFTER STORY〜", NameCN: "", Year: 2008, EndDate: "2008-10-02", Platform: "TV"},
		{ID: 999, Type: BgmTypeAnime, Name: "CLANNAD 第二季 PV", NameCN: "CLANNAD 第二季 PV", Year: 2008, EndDate: "2008-10-03", Platform: "其他"},
	}
	if got := pickBGMSeasonDated("CLANNAD", 0, "", 2, results); got != -1 {
		// Without a date there is nothing that identifies season 2 among these.
		t.Fatalf("no-date pick = %d, want -1", got)
	}
	if got := pickBGMSeasonDated("CLANNAD", 2008, "2008-10-03", 2, results); got != 1 {
		t.Fatalf("dated pick = %d, want 1 (AFTER STORY)", got)
	}

	// A same-year OVA is weaker than the TV sequel airing on the premiere date.
	yuru := []BgmSubject{
		{ID: 14588, Type: BgmTypeAnime, Name: "ゆるゆり", NameCN: "摇曳百合", Year: 2011, EndDate: "2011-07-04", Platform: "TV"},
		{ID: 99796, Type: BgmTypeAnime, Name: "ゆるゆり なちゅやちゅみ!", NameCN: "摇曳百合 夏日时光！", Year: 2015, EndDate: "2015-02-18", Platform: "OVA"},
		{ID: 127573, Type: BgmTypeAnime, Name: "ゆるゆり さん☆ハイ！", NameCN: "摇曳百合 3☆High!", Year: 2015, EndDate: "2015-10-05", Platform: "TV"},
	}
	if got := pickBGMSeasonDated("摇曳百合", 2015, "2015-10-05", 3, yuru); got != 2 {
		t.Fatalf("OVA/sequel pick = %d, want 2 (3☆High)", got)
	}
}

func TestFillMissingSeasonBGMUsesTMDBPremiereDate(t *testing.T) {
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "season-date.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.DB.Close()

	clannad := []map[string]any{
		{"id": 51, "type": 2, "name": "CLANNAD -クラナド-", "name_cn": "CLANNAD", "date": "2007-10-04", "platform": "TV", "eps": 23},
		{"id": 876, "type": 2, "name": "CLANNAD 〜AFTER STORY〜", "name_cn": "", "date": "2008-10-02", "platform": "TV", "eps": 24},
		{"id": 999, "type": 2, "name": "CLANNAD 第二季 PV", "name_cn": "CLANNAD 第二季 PV", "date": "2008-10-03", "platform": "其他"},
	}
	subject := func(id int) map[string]any {
		for _, s := range clannad {
			if int(s["id"].(int)) == id {
				return s
			}
		}
		return clannad[0]
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/3/tv/24835":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 24835, "name": "CLANNAD",
				"seasons": []map[string]any{
					{"season_number": 1, "episode_count": 23, "air_date": "2007-10-04"},
					{"season_number": 2, "episode_count": 24, "air_date": "2008-10-03"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v0/search/subjects":
			body, _ := io.ReadAll(r.Body)
			var req struct {
				Keyword string `json:"keyword"`
			}
			_ = json.Unmarshal(body, &req)
			data := []map[string]any{}
			if strings.Contains(req.Keyword, "CLANNAD") || strings.Contains(req.Keyword, "クラナド") {
				data = clannad
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "total": len(data)})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v0/subjects/"):
			id, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/v0/subjects/"))
			_ = json.NewEncoder(w).Encode(subject(id))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "Anime", Type: "series", SourceID: src.ID, Path: "/", Providers: `["tmdb"]`, FillBGMID: true}
	if err := store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	show := &models.Item{LibraryID: lib.ID, Type: "show", Name: "CLANNAD", Year: 2007, TMDBID: 24835, BGMID: 51}
	if err := store.InsertItem(show); err != nil {
		t.Fatal(err)
	}
	season2 := &models.Item{LibraryID: lib.ID, Type: "season", Name: "第 2 季", ParentID: &show.ID, Season: 2}
	if err := store.InsertItem(season2); err != nil {
		t.Fatal(err)
	}

	cfg := testBGMConfig(srv.URL)
	cfg.TMDB.APIKey = "test-key"
	cfg.TMDB.APIBase = srv.URL + "/3"
	cfg.TMDB.ImgBase = srv.URL + "/t/p"
	cfg.TMDB.UseProxy = false
	cfg.TMDB.Proxy = ""
	m := NewManager(store, cfg)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	res, err := m.FillMissingBGMIDs(ctx, lib)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || res.Filled != 1 || res.Failed != 0 {
		t.Fatalf("fill result = %+v, want 1/1/0", res)
	}
	got, err := store.ItemByID(season2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.BGMID != 876 {
		t.Fatalf("season 2 bgm_id = %d, want 876", got.BGMID)
	}
}
