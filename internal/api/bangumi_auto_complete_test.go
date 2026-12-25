package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"doriyamedia/internal/config"
	"doriyamedia/internal/db"
	"doriyamedia/internal/models"
)

func TestBangumiAutoCompleteSettings(t *testing.T) {
	store, err := db.Open(filepath.Join(t.TempDir(), "auto.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.DB.Close() })
	for _, u := range []*models.User{
		{Name: "admin", Role: models.RoleAdmin, Status: models.StatusActive},
		{Name: "viewer", Role: models.RoleUser, Status: models.StatusActive},
	} {
		if err := store.CreateUser(u); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CreateSession("admintoken", 1, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateSession("viewertoken", 2, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	cfg := config.Defaults()
	server := &Server{Store: store, Cfg: cfg, ConfigPath: cfgPath}
	handler := server.Handler()

	do := func(method, path, token, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: cookieName, Value: token})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	rec := do(http.MethodGet, "/api/bangumi/auto-complete", "viewertoken", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("viewer get status = %d: %s", rec.Code, rec.Body.String())
	}
	var view struct {
		AnimeAutoComplete    bool `json:"anime_auto_complete"`
		MovieAutoComplete    bool `json:"movie_auto_complete"`
		FavoriteMarkWatching bool `json:"favorite_mark_watching"`
		Editable             bool `json:"editable"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Editable {
		t.Fatal("viewer must not be allowed to edit global auto-complete settings")
	}
	if view.AnimeAutoComplete != cfg.BGM.AnimeAutoComplete || view.MovieAutoComplete != cfg.BGM.MovieAutoComplete ||
		view.FavoriteMarkWatching != cfg.BGM.FavoriteMarkWatching {
		t.Fatalf("viewer read flags = %+v, want current config", view)
	}

	rec = do(http.MethodPut, "/api/bangumi/auto-complete", "viewertoken",
		`{"anime_auto_complete":true}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("viewer put status = %d, want 403", rec.Code)
	}

	rec = do(http.MethodPut, "/api/bangumi/auto-complete", "admintoken",
		`{"anime_auto_complete":true,"movie_auto_complete":false,"favorite_mark_watching":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin put status = %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if !view.Editable || !view.AnimeAutoComplete || view.MovieAutoComplete || view.FavoriteMarkWatching {
		t.Fatalf("admin response = %+v", view)
	}
	saved, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !saved.BGM.AnimeAutoComplete || saved.BGM.MovieAutoComplete || saved.BGM.FavoriteMarkWatching {
		t.Fatalf("persisted flags = anime:%v movie:%v favorite:%v", saved.BGM.AnimeAutoComplete, saved.BGM.MovieAutoComplete, saved.BGM.FavoriteMarkWatching)
	}
	// A partial update keeps the other flags intact.
	rec = do(http.MethodPut, "/api/bangumi/auto-complete", "admintoken",
		`{"anime_auto_complete":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("partial put status = %d: %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &view)
	if view.AnimeAutoComplete || view.MovieAutoComplete || view.FavoriteMarkWatching {
		t.Fatalf("partial update flags = %+v", view)
	}
}
