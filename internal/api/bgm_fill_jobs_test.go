package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"doriyamedia/internal/config"
	"doriyamedia/internal/db"
	"doriyamedia/internal/metadata"
	"doriyamedia/internal/models"
)

func TestLibraryAutoFillBGMJobProgress(t *testing.T) {
	store, err := db.Open(filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB.Close() })
	admin := &models.User{Name: "admin", Role: models.RoleAdmin, Status: models.StatusActive}
	if err := store.CreateUser(admin); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSession("admintoken", admin.ID, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	src := &models.Source{Name: "local", Type: "local", Config: `{"root":"/tmp"}`}
	if err := store.CreateSource(src); err != nil {
		t.Fatal(err)
	}
	lib := &models.Library{Name: "电影", Type: "movie", SourceID: src.ID, Path: "/", Providers: `["tmdb"]`}
	if err := store.CreateLibrary(lib); err != nil {
		t.Fatal(err)
	}
	movie := &models.Item{LibraryID: lib.ID, Type: "movie", Name: "电影测试", Year: 2020}
	if err := store.InsertItem(movie); err != nil {
		t.Fatal(err)
	}

	bgmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v0/search/subjects":
			body, _ := io.ReadAll(r.Body)
			var req struct {
				Keyword string `json:"keyword"`
			}
			_ = json.Unmarshal(body, &req)
			data := []map[string]any{}
			if strings.Contains(req.Keyword, "电影测试") {
				data = append(data, map[string]any{
					"id": 501, "type": 2, "name": "电影测试", "name_cn": "电影测试", "date": "2020-01-01",
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "total": len(data)})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v0/subjects/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 501, "type": 2, "name": "电影测试", "name_cn": "电影测试"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer bgmSrv.Close()

	cfg := config.Defaults()
	cfg.BGM.APIBase = bgmSrv.URL
	cfg.BGM.UseProxy = false
	cfg.BGM.Token = ""
	server := &Server{Store: store, Cfg: cfg, Metadata: metadata.NewManager(store, cfg)}
	handler := server.Handler()
	base := "/api/libraries/" + itoa(lib.ID) + "/bgm-auto-fill"

	do := func(method string) (int, map[string]any) {
		t.Helper()
		req := httptest.NewRequest(method, base, nil)
		req.AddCookie(&http.Cookie{Name: cookieName, Value: "admintoken"})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	code, status := do(http.MethodGet)
	if code != http.StatusOK {
		t.Fatalf("idle status = %d: %v", code, status)
	}
	if running, _ := status["running"].(bool); running {
		t.Fatalf("idle status reports running: %v", status)
	}
	if finished, _ := status["finished"].(bool); finished {
		t.Fatalf("idle status reports finished: %v", status)
	}

	code, _ = do(http.MethodPost)
	if code != http.StatusOK {
		t.Fatalf("start status = %d", code)
	}

	deadline := time.Now().Add(5 * time.Second)
	var final map[string]any
	for time.Now().Before(deadline) {
		_, st := do(http.MethodGet)
		if finished, _ := st["finished"].(bool); finished {
			final = st
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if final == nil {
		t.Fatal("auto-fill job did not finish")
	}
	if final["total"] != float64(1) || final["filled"] != float64(1) || final["failed"] != float64(0) {
		t.Fatalf("final status = %v", final)
	}
	if e, _ := final["error"].(string); e != "" {
		t.Fatalf("final error = %q", e)
	}
	got, err := store.ItemByID(movie.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.BGMID != 501 {
		t.Fatalf("movie bgm_id = %d, want 501", got.BGMID)
	}

	// Filled listings expose the same item after it has a BGM id.
	req := httptest.NewRequest(http.MethodGet, "/api/libraries/"+itoa(lib.ID)+"/bgm-missing?status=filled", nil)
	req.AddCookie(&http.Cookie{Name: cookieName, Value: "admintoken"})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("filled list = %d: %s", rec.Code, rec.Body.String())
	}
	var filled struct {
		Status string `json:"status"`
		Total  int    `json:"total"`
		Items  []struct {
			ID    int64 `json:"id"`
			BGMID int   `json:"bgm_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &filled); err != nil {
		t.Fatal(err)
	}
	if filled.Status != "filled" || filled.Total != 1 || len(filled.Items) != 1 ||
		filled.Items[0].ID != movie.ID || filled.Items[0].BGMID != 501 {
		t.Fatalf("filled list = %+v", filled)
	}

	// A filled mapping can be manually changed through the bind endpoint.
	bindReq := httptest.NewRequest(http.MethodPost, "/api/items/"+itoa(movie.ID)+"/bgm-id",
		strings.NewReader(`{"bgm_id":777}`))
	bindReq.AddCookie(&http.Cookie{Name: cookieName, Value: "admintoken"})
	bindRec := httptest.NewRecorder()
	handler.ServeHTTP(bindRec, bindReq)
	if bindRec.Code != http.StatusOK {
		t.Fatalf("manual bind = %d: %s", bindRec.Code, bindRec.Body.String())
	}
	got, err = store.ItemByID(movie.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.BGMID != 777 {
		t.Fatalf("movie bgm_id after manual bind = %d, want 777", got.BGMID)
	}
}
