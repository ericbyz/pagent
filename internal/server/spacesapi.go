// spacesapi exposes Search V2 index spaces (V2 §9.4): list, create,
// build, activate (gated), delete. Every route sits behind authWrap
// (SEC-1); mutating routes need the CSRF header (SEC-2).
package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/ericbyz/pagent/internal/search"
)

func (s *Server) registerSpacesRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/search/spaces", s.requireAdminWrap(s.handleSpacesList))
	mux.HandleFunc("POST /api/search/spaces", s.requireAdminWrap(s.handleSpacesCreate))
	mux.HandleFunc("POST /api/search/spaces/{id}/build", s.requireAdminWrap(s.handleSpaceBuild))
	mux.HandleFunc("POST /api/search/spaces/{id}/activate", s.requireAdminWrap(s.handleSpaceActivate))
	mux.HandleFunc("DELETE /api/search/spaces/{id}", s.requireAdminWrap(s.handleSpaceDelete))
}

func (s *Server) spaceStore() *search.SpaceStore {
	if s.search == nil {
		return nil
	}
	return s.search.SpacesStore()
}

func (s *Server) handleSpacesList(w http.ResponseWriter, _ *http.Request) {
	ss := s.spaceStore()
	if ss == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "spaces not available"})
		return
	}
	list, err := ss.Spaces()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if list == nil {
		list = []search.Space{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"spaces": list})
}

// handleSpacesCreate creates a building space for the current embedding
// configuration (optionally pinned to an installed local model name).
func (s *Server) handleSpacesCreate(w http.ResponseWriter, r *http.Request) {
	ss := s.spaceStore()
	if ss == nil || s.search == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "spaces not available"})
		return
	}
	var in struct {
		Model string `json:"model"` // empty = current embed.cfg model
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*1024)).Decode(&in); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
			return
		}
	}
	cfg, ok := s.search.Config()
	if !ok {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "尚未配置 embedding 端点"})
		return
	}
	if in.Model != "" {
		cfg.Model = strings.TrimSpace(in.Model)
	}
	sp, err := s.search.PrepareSpace(cfg)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, sp)
}

func (s *Server) handleSpaceBuild(w http.ResponseWriter, r *http.Request) {
	ss := s.spaceStore()
	if ss == nil || s.search == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "spaces not available"})
		return
	}
	if err := s.search.StartSpaceBuild(r.PathValue("id")); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"ok": true})
}

// handleSpaceActivate flips the default binding after the coverage gate.
// The flip is one transaction; rollback is flipping back to the old space
// which keeps serving until then (V2-1 atomicity).
func (s *Server) handleSpaceActivate(w http.ResponseWriter, r *http.Request) {
	ss := s.spaceStore()
	if ss == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "spaces not available"})
		return
	}
	id := r.PathValue("id")
	if err := ss.VerifyCoverage(id); err != nil {
		var gate *search.GateError
		if errors.As(err, &gate) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": gate.Error()})
			return
		}
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	if err := ss.BindDefault(id); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	sp, _ := ss.Space(id)
	writeJSON(w, http.StatusOK, sp)
}

func (s *Server) handleSpaceDelete(w http.ResponseWriter, r *http.Request) {
	ss := s.spaceStore()
	if ss == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "spaces not available"})
		return
	}
	err := ss.DeleteSpace(r.PathValue("id"))
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case errors.Is(err, search.ErrSpaceActive):
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
	}
}
