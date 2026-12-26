package bangumi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"doriyamedia/internal/bgmlimit"
	"doriyamedia/internal/models"
)

func TestProbeRestoresPendingSync(t *testing.T) {
	bgmlimit.ResetForTest()
	t.Cleanup(bgmlimit.ResetForTest)
	bgmlimit.EnableProbes()
	s, _ := newTestServiceWithDB(t)
	u := addUserAndAccount(t, s, "alice")
	f := addLibraryAndFile(t, s, u.ID, &models.Item{Name: "Movie", Type: "movie", BGMID: 42})
	var probes, calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v0/subjects/1" {
			if r.Header.Get("Authorization") != "" || r.Method != http.MethodGet {
				t.Error("probe must be anonymous and read-only")
			}
			probes.Add(1)
			fmt.Fprint(w, `{"id":1}`)
			return
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, `{"type":2}`)
	}))
	defer srv.Close()
	s.Cfg.BGM.APIBase = srv.URL
	if err := s.EnqueueWatched(u.ID, f.ID); err != nil {
		t.Fatal(err)
	}
	<-s.wake
	s.processDue(8)
	var attempts int
	var status string
	if err := s.Store.DB.QueryRow(`SELECT attempts, status FROM bangumi_sync_jobs WHERE user_id=?`, u.ID).Scan(&attempts, &status); err != nil {
		t.Fatal(err)
	}
	if status != "pending" || attempts != 0 || calls.Load() != 1 || bgmlimit.CurrentHealth().State != "offline" {
		t.Fatalf("status=%s attempts=%d requests=%d", status, attempts, calls.Load())
	}
	if !s.ProbeNow() || probes.Load() != 1 {
		t.Fatal("expected a single recovery check")
	}
	select {
	case <-s.wake:
		s.processDue(8)
	case <-time.After(time.Second):
		t.Fatal("queue did not wake")
	}
	st, err := s.Status(u.ID)
	if err != nil || st.Synced != 1 || st.Pending != 0 || st.Failed != 0 || st.APIState != "online" {
		t.Fatalf("status after recovery: %+v, %v", st, err)
	}
}

func TestOfflineCollectionsSurviveServiceRestart(t *testing.T) {
	bgmlimit.ResetForTest()
	t.Cleanup(bgmlimit.ResetForTest)
	bgmlimit.EnableProbes()
	s, _ := newTestServiceWithDB(t)
	u := addUserAndAccount(t, s, "alice")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"total":1,"data":[{"subject_id":42,"type":3}]}`)
	}))
	defer srv.Close()
	s.Cfg.BGM.APIBase = srv.URL
	ctx := context.Background()
	if _, err := s.Collections(ctx, u.ID, 3, 0, 50, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.ExpireBangumiPages(u.ID); err != nil {
		t.Fatal(err)
	}
	bgmlimit.OnError(context.DeadlineExceeded)
	restarted := NewService(s.Store, s.Metadata, s.Cfg)
	page, err := restarted.Collections(ctx, u.ID, 3, 0, 50, false)
	if err != nil || !page.Stale || len(page.Items) != 1 || calls.Load() != 1 {
		t.Fatalf("offline cache: %+v, %v", page, err)
	}
	if err := s.Disconnect(u.ID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.Store.DB.QueryRow(`SELECT count(*) FROM bangumi_collection_cache`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("cache retained after disconnect: %d, %v", count, err)
	}
}
