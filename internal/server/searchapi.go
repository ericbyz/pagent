package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/ericbyz/pagent/internal/embedcfg"
	"github.com/ericbyz/pagent/internal/search"
)

// registerSearchRoutes wires the semantic-search endpoints. s.search may be
// nil (minimal builds) — the handlers answer 503 then.
func (s *Server) registerSearchRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/embed", s.handleGetEmbed)
	mux.HandleFunc("PUT /api/embed", s.handlePutEmbed)
	mux.HandleFunc("GET /api/search", s.handleSearch)
	mux.HandleFunc("GET /api/search/status", s.handleSearchStatus)
	mux.HandleFunc("POST /api/search/reindex", s.handleSearchReindex)
}

// SetSearch installs the semantic indexer (called by cmd/pagent after
// building it; nil keeps the endpoints offline).
func (s *Server) SetSearch(ix *search.Indexer) { s.search = ix }

func (s *Server) handleGetEmbed(w http.ResponseWriter, _ *http.Request) {
	if s.search == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search not available"})
		return
	}
	cfg, ok := s.search.Config()
	out := struct {
		BaseURL string `json:"base_url"`
		Model   string `json:"model"`
		HasKey  bool   `json:"key_set"`
	}{cfg.BaseURL, cfg.Model, cfg.APIKey != ""}
	if !ok {
		out = struct {
			BaseURL string `json:"base_url"`
			Model   string `json:"model"`
			HasKey  bool   `json:"key_set"`
		}{"", "", false}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handlePutEmbed(w http.ResponseWriter, r *http.Request) {
	if s.search == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search not available"})
		return
	}
	var in struct {
		BaseURL string `json:"base_url"`
		APIKey  string `json:"api_key"`
		Model   string `json:"model"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	in.BaseURL = strings.TrimSpace(in.BaseURL)
	in.Model = strings.TrimSpace(in.Model)
	// empty api_key keeps the stored one (settings form omits secrets)
	old, _ := embedcfg.Load(s.embedPath)
	if in.APIKey == "" {
		in.APIKey = old.APIKey
	}
	if in.BaseURL == "" && in.Model == "" {
		// clearing the config disables search
		if err := embedcfg.Save(s.embedPath, embedcfg.Config{}); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "cleared": true})
		return
	}
	if in.BaseURL == "" || in.Model == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "base_url and model are required"})
		return
	}
	if err := embedcfg.Save(s.embedPath, embedcfg.Config(in)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.search.Reindex() // new model → refresh the index in the background
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reindexing": true})
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	if s.search == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search not available"})
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing q"})
		return
	}
	limit := 12
	if v := r.URL.Query().Get("limit"); v != "" {
		if n := atoiDefault(v, 12); n > 0 && n <= 50 {
			limit = n
		}
	}
	ctx := r.Context()
	hits, err := s.search.Query(ctx, q, limit)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if hits == nil {
		hits = []search.Hit{}
	}
	writeJSON(w, http.StatusOK, hits)
}

func (s *Server) handleSearchStatus(w http.ResponseWriter, _ *http.Request) {
	if s.search == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search not available"})
		return
	}
	writeJSON(w, http.StatusOK, s.search.Status())
}

func (s *Server) handleSearchReindex(w http.ResponseWriter, _ *http.Request) {
	if s.search == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search not available"})
		return
	}
	started := s.search.Reindex()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "started": started})
}

func atoiDefault(s string, def int) int {
	n := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int(c-'0')
	}
	if n == 0 {
		return def
	}
	return n
}
