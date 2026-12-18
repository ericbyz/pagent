// jobsapi exposes the V2 job scheduler (V2 M03): history, cancel, retry,
// pause and resume. Every route sits behind authWrap like the rest of
// /api (SEC-1); write routes need the CSRF header (SEC-2).
package server

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/ericbyz/pagent/internal/jobs"
	"github.com/ericbyz/pagent/internal/search"
)

// SetJobs installs the job store (called by cmd/pagent).
func (s *Server) SetJobs(js *jobs.Store) { s.jobsStore = js }

func (s *Server) registerJobsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/jobs", s.handleJobsList)
	mux.HandleFunc("POST /api/jobs", s.handleJobsCreate)
	mux.HandleFunc("GET /api/jobs/{id}", s.handleJobGet)
	mux.HandleFunc("POST /api/jobs/{id}/cancel", s.handleJobCancel)
	mux.HandleFunc("POST /api/jobs/{id}/retry", s.handleJobRetry)
	mux.HandleFunc("POST /api/jobs/{id}/pause", s.handleJobPause)
	mux.HandleFunc("POST /api/jobs/{id}/resume", s.handleJobResume)
}

func (s *Server) handleJobsList(w http.ResponseWriter, r *http.Request) {
	if s.jobsStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "jobs not available"})
		return
	}
	list, err := s.jobsStore.ListJobs(r.URL.Query().Get("status"), atoiDefault(r.URL.Query().Get("limit"), 50))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if list == nil {
		list = []jobs.Job{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": list})
}

// handleJobsCreate submits a tracked job. Phase 2 supports one type:
// document.reindex (the existing /api/search/reindex keeps working and
// creates the same durable rows).
func (s *Server) handleJobsCreate(w http.ResponseWriter, r *http.Request) {
	if s.jobsStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "jobs not available"})
		return
	}
	var in struct {
		Type         string   `json:"type"`
		Paths        []string `json:"paths"`
		Media        bool     `json:"media"`
		LowCPU       bool     `json:"low_cpu"`
		RefreshMedia bool     `json:"refresh_media"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if in.Type != "document.reindex" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown job type"})
		return
	}
	if len(in.Paths) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "paths are required"})
		return
	}
	if s.search == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search not available"})
		return
	}
	id, err := s.search.SubmitReindex(in.Paths, search.MediaOptions{
		Enabled: in.Media, LowCPU: in.LowCPU, Refresh: in.RefreshMedia,
	})
	if err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"job_id": id})
}

func (s *Server) handleJobGet(w http.ResponseWriter, r *http.Request) {
	if s.jobsStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "jobs not available"})
		return
	}
	id := r.PathValue("id")
	j, err := s.jobsStore.GetJob(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown job"})
		return
	}
	items, _ := s.jobsStore.Items(id)
	events, _ := s.jobsStore.Events(id, 50)
	if items == nil {
		items = []jobs.Item{}
	}
	if events == nil {
		events = []jobs.Event{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"job": j, "items": items, "events": events})
}

func (s *Server) handleJobCancel(w http.ResponseWriter, r *http.Request) {
	if s.jobsStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "jobs not available"})
		return
	}
	id := r.PathValue("id")
	j, err := s.jobsStore.GetJob(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown job"})
		return
	}
	if j.Status != jobs.StatusPending && j.Status != jobs.StatusRunning && j.Status != jobs.StatusPaused {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务已结束，无法取消"})
		return
	}
	// a running reindex stops through the indexer (cancels ctx and marks
	// cancel_requested on the same row); other jobs only flip the flag
	if j.Type == "document.reindex" && j.Status == jobs.StatusRunning && s.search != nil {
		s.search.Stop()
	} else if err := s.jobsStore.RequestCancel(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) handleJobRetry(w http.ResponseWriter, r *http.Request) {
	if s.jobsStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "jobs not available"})
		return
	}
	id := r.PathValue("id")
	j, err := s.jobsStore.GetJob(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown job"})
		return
	}
	if j.Status == jobs.StatusPending || j.Status == jobs.StatusRunning {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务尚未结束"})
		return
	}
	if err := s.jobsStore.Requeue(id); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	// reindex jobs resume under their original identity; other types wait
	// for a scheduler-enabled deployment (phase 3)
	if j.Type == "document.reindex" && s.search != nil {
		go func() {
			time.Sleep(500 * time.Millisecond) // let the cancel of a just-stopped run settle
			s.search.ResumeInterrupted()
		}()
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) handleJobPause(w http.ResponseWriter, r *http.Request) {
	if s.jobsStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "jobs not available"})
		return
	}
	id := r.PathValue("id")
	j, err := s.jobsStore.GetJob(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown job"})
		return
	}
	if j.Status != jobs.StatusPending || j.CancelRequested {
		// running jobs pause at the next checkpoint once executors support
		// it (phase 3); until then only queued jobs can be held — and a
		// cancel-pending job must not be parked instead
		writeJSON(w, http.StatusConflict, map[string]string{"error": "仅排队中的任务可暂停"})
		return
	}
	if err := s.jobsStore.PauseQueued(id); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

func (s *Server) handleJobResume(w http.ResponseWriter, r *http.Request) {
	if s.jobsStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "jobs not available"})
		return
	}
	id := r.PathValue("id")
	j, err := s.jobsStore.GetJob(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown job"})
		return
	}
	if j.Status != jobs.StatusPaused {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "任务未处于暂停状态"})
		return
	}
	if err := s.jobsStore.Requeue(id); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	if j.Type == "document.reindex" && s.search != nil {
		go s.search.ResumeInterrupted()
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}
