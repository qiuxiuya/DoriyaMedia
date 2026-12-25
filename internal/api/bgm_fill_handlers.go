package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"doriyamedia/internal/metadata"
	"doriyamedia/internal/models"
)

// bgmLibraryStatus reports which half of a library's BGM-id list the caller
// asked for: "missing" (the default) or "filled".
func bgmLibraryStatus(r *http.Request) (filled bool, status string) {
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("status")), "filled") {
		return true, "filled"
	}
	return false, "missing"
}

// handleLibraryMissingBGM lists a library's titles with (or, for
// status=filled, without) a missing Bangumi subject id, so the settings dialog
// can show either half with a manual input.
func (s *Server) handleLibraryMissingBGM(w http.ResponseWriter, r *http.Request, user *models.User) {
	id, _ := pathID(r)
	lib, err := s.Store.LibraryByID(id)
	if err != nil {
		fail(w, 404, "媒体库不存在")
		return
	}
	filled, status := bgmLibraryStatus(r)
	var (
		items []metadata.BGMMissingItem
	)
	if filled {
		items, err = s.Metadata.FilledBGMItems(lib.ID)
	} else {
		items, err = s.Metadata.MissingBGMItems(lib.ID)
	}
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"items": items, "total": len(items), "status": status})
}

// bgmFillJob is the in-memory progress of one library's id-only fill pass.
// Bangumi is rate limited, so a run can take a while; the dialog polls instead
// of holding one long request open.
type bgmFillJob struct {
	Running  bool
	Finished bool
	Total    int
	Done     int
	Filled   int
	Failed   int
	Error    string
}

// bgmFillStatus is the JSON shape both the start and status endpoints return.
type bgmFillStatus struct {
	Running  bool   `json:"running"`
	Finished bool   `json:"finished"`
	Total    int    `json:"total"`
	Done     int    `json:"done"`
	Filled   int    `json:"filled"`
	Failed   int    `json:"failed"`
	Error    string `json:"error,omitempty"`
}

func (j *bgmFillJob) statusLocked() bgmFillStatus {
	if j == nil {
		return bgmFillStatus{}
	}
	return bgmFillStatus{
		Running: j.Running, Finished: j.Finished, Total: j.Total, Done: j.Done,
		Filled: j.Filled, Failed: j.Failed, Error: j.Error,
	}
}

func (s *Server) bgmFillStatus(libraryID int64) bgmFillStatus {
	s.bgmFillMu.Lock()
	defer s.bgmFillMu.Unlock()
	return s.bgmFillJobs[libraryID].statusLocked()
}

// handleLibraryAutoFillBGM matches the library's missing titles against
// Bangumi by the titles/years already saved by TMDB or NFO. The work runs in
// the background (it can take minutes) and is observed through the GET route;
// a repeated POST while a pass is running returns that pass's status.
func (s *Server) handleLibraryAutoFillBGM(w http.ResponseWriter, r *http.Request, user *models.User) {
	id, _ := pathID(r)
	lib, err := s.Store.LibraryByID(id)
	if err != nil {
		fail(w, 404, "媒体库不存在")
		return
	}
	filled, _ := bgmLibraryStatus(r)
	s.bgmFillMu.Lock()
	if s.bgmFillJobs == nil {
		s.bgmFillJobs = map[int64]*bgmFillJob{}
	}
	if job := s.bgmFillJobs[lib.ID]; job != nil && job.Running {
		st := job.statusLocked()
		s.bgmFillMu.Unlock()
		writeJSON(w, 200, st)
		return
	}
	job := &bgmFillJob{Running: true}
	s.bgmFillJobs[lib.ID] = job
	s.bgmFillMu.Unlock()

	go s.runBGMFill(lib, job, filled)
	writeJSON(w, 200, s.bgmFillStatus(lib.ID))
}

func (s *Server) runBGMFill(lib *models.Library, job *bgmFillJob, filledOnly bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	progress := func(done, total int) {
		s.bgmFillMu.Lock()
		job.Done, job.Total = done, total
		s.bgmFillMu.Unlock()
	}
	var (
		res metadata.BGMFillResult
		err error
	)
	if filledOnly {
		res, err = s.Metadata.RefillBGMIDsWithProgress(ctx, lib, progress)
	} else {
		res, err = s.Metadata.FillMissingBGMIDsWithProgress(ctx, lib, progress)
	}
	s.bgmFillMu.Lock()
	job.Running = false
	job.Finished = true
	if err != nil {
		job.Error = err.Error()
	} else {
		job.Total = res.Total
		job.Done = res.Total
		job.Filled = res.Filled
		job.Failed = res.Failed
	}
	s.bgmFillMu.Unlock()
}

// handleLibraryAutoFillStatus returns the current (or most recent) fill pass
// for the library, or an idle status when none has run in this process.
func (s *Server) handleLibraryAutoFillStatus(w http.ResponseWriter, r *http.Request, user *models.User) {
	id, _ := pathID(r)
	if _, err := s.Store.LibraryByID(id); err != nil {
		fail(w, 404, "媒体库不存在")
		return
	}
	writeJSON(w, 200, s.bgmFillStatus(id))
}

// handleItemBindBGM pins one item to a Bangumi subject without re-running the
// metadata providers, preserving the TMDB/NFO title and artwork.
func (s *Server) handleItemBindBGM(w http.ResponseWriter, r *http.Request, user *models.User) {
	id, _ := pathID(r)
	var req struct {
		BGMID int `json:"bgm_id"`
	}
	if err := readBody(r, &req); err != nil || req.BGMID <= 0 {
		fail(w, 400, "请输入有效的 Bangumi 条目 ID")
		return
	}
	it, err := s.Metadata.BindBGMID(r.Context(), id, req.BGMID)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"item": it})
}
