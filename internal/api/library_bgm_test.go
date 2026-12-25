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

func TestLibraryFillBGMIDSetting(t *testing.T) {
	store, err := db.Open(filepath.Join(t.TempDir(), "libraries.db"))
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
	server := &Server{Store: store, Cfg: &config.Config{}}
	handler := server.Handler()

	do := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(&http.Cookie{Name: cookieName, Value: "admintoken"})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	rec := do(http.MethodPost, "/api/libraries", `{
		"name":"电影","type":"movie","source_id":1,"path":"/","providers":["tmdb"],
		"fill_bgm_id":true
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status = %d: %s", rec.Code, rec.Body.String())
	}
	var created models.Library
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if !created.FillBGMID {
		t.Fatal("create response lost fill_bgm_id")
	}
	stored, err := store.LibraryByID(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.FillBGMID {
		t.Fatal("stored library lost fill_bgm_id")
	}

	rec = do(http.MethodPut, "/api/libraries/"+itoa(created.ID), `{
		"name":"电影","type":"movie","providers":["tmdb"],"fill_bgm_id":false
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d: %s", rec.Code, rec.Body.String())
	}
	stored, _ = store.LibraryByID(created.ID)
	if stored.FillBGMID {
		t.Fatal("update did not persist fill_bgm_id=false")
	}

	// An older client that does not send the field must not reset it.
	stored.FillBGMID = true
	if err := store.UpdateLibrary(stored); err != nil {
		t.Fatal(err)
	}
	rec = do(http.MethodPut, "/api/libraries/"+itoa(created.ID), `{
		"name":"电影改名","providers":["tmdb"]
	}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("update without field status = %d: %s", rec.Code, rec.Body.String())
	}
	stored, _ = store.LibraryByID(created.ID)
	if !stored.FillBGMID || stored.Name != "电影改名" {
		t.Fatalf("partial update = %+v, want fill_bgm_id kept", stored)
	}
}

func itoa(n int64) string {
	const digits = "0123456789"
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = digits[n%10]
		n /= 10
	}
	return string(buf[i:])
}
