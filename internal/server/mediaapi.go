// mediaapi exposes the Media Manager (V2 M04): the asset registry,
// annotations and tags. Model tags and user tags are separated at the
// storage layer; the PUT endpoint replaces user tags only. Every route
// sits behind authWrap (SEC-1) and the PUT needs the CSRF header (SEC-2).
package server

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"github.com/ericbyz/pagent/internal/media"
)

// SetMedia installs the media store and the analyze submitter (called by
// cmd/pagent). submit may be nil: annotation reads keep working, uploads
// just don't enqueue analysis.
func (s *Server) SetMedia(st *media.Store, submit func(path, kind, name string, size, mtime int64, lowCPU bool) (string, error)) {
	s.mediaStore = st
	s.mediaSubmit = submit
}

func (s *Server) registerMediaRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/media/assets", s.handleMediaAssets)
	mux.HandleFunc("GET /api/media/assets/{id}", s.handleMediaAsset)
	mux.HandleFunc("GET /api/media/assets/{id}/annotations", s.handleMediaAnnotations)
	mux.HandleFunc("GET /api/media/assets/{id}/tags", s.handleMediaTagsGet)
	mux.HandleFunc("PUT /api/media/assets/{id}/tags", s.requireAdminWrap(s.handleMediaTagsPut))
}

func (s *Server) handleMediaAssets(w http.ResponseWriter, r *http.Request) {
	if s.mediaStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media not available"})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	assets, total, err := s.mediaStore.ListAssets(q.Get("kind"), q.Get("q"), limit, offset)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if assets == nil {
		assets = []media.Asset{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"assets": assets, "total": total})
}

func (s *Server) handleMediaAsset(w http.ResponseWriter, r *http.Request) {
	if s.mediaStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media not available"})
		return
	}
	id := r.PathValue("id")
	anns, err := s.mediaStore.CurrentAnnotations(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown asset"})
		return
	}
	if anns == nil {
		anns = []media.AnnotationRow{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"asset_id": id, "annotations": anns})
}

func (s *Server) handleMediaAnnotations(w http.ResponseWriter, r *http.Request) {
	if s.mediaStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media not available"})
		return
	}
	anns, err := s.mediaStore.CurrentAnnotations(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown asset"})
		return
	}
	if anns == nil {
		anns = []media.AnnotationRow{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"annotations": anns})
}

func (s *Server) handleMediaTagsGet(w http.ResponseWriter, r *http.Request) {
	if s.mediaStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media not available"})
		return
	}
	tags, err := s.mediaStore.Tags(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if tags == nil {
		tags = []media.Tag{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tags": tags})
}

// handleMediaTagsPut replaces USER tags only. Model tags are never touched
// by this endpoint, and re-analysis never touches user rows (V2 §6.4).
func (s *Server) handleMediaTagsPut(w http.ResponseWriter, r *http.Request) {
	if s.mediaStore == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "media not available"})
		return
	}
	var in struct {
		Tags []string `json:"tags"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if len(in.Tags) > 64 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "too many tags (max 64)"})
		return
	}
	id := r.PathValue("id")
	asset, err := s.mediaStore.AssetByID(id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown asset"})
		return
	}
	if err := s.mediaStore.SetUserTags(asset.Path, in.Tags); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	tags, _ := s.mediaStore.Tags(id)
	if tags == nil {
		tags = []media.Tag{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tags": tags})
}

// maybeAnalyzeUpload classifies an uploaded file and enqueues a
// media.analyze job (best-effort: upload must never wait for AI, V2 §6.2).
func (s *Server) maybeAnalyzeUpload(target string, size int64) {
	if s.mediaSubmit == nil {
		return
	}
	kind := uploadKind(filepath.Ext(target))
	if kind == "" {
		return
	}
	name := filepath.Base(target)
	go func() {
		if _, err := s.mediaSubmit(target, kind, name, size, time.Now().Unix(), false); err != nil {
			s.log.Warn("media: analyze submit", "path", target, "err", err)
		}
	}()
}

func uploadKind(ext string) string {
	switch normalizeExt(ext) {
	case ".jpg", ".jpeg", ".png", ".webp", ".bmp", ".gif", ".tif", ".tiff", ".heic", ".heif":
		return "image"
	case ".mp3", ".flac", ".aac", ".ogg", ".wav", ".m4a", ".amr", ".3gp", ".aiff":
		return "audio"
	case ".mp4", ".mkv", ".webm", ".avi", ".mov", ".mts", ".mpg", ".mpeg", ".ts", ".flv", ".wmv", ".rm", ".m4b":
		return "video"
	}
	return ""
}

func normalizeExt(ext string) string {
	b := []byte(ext)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}
