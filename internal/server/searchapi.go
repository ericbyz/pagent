package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ericbyz/pagent/internal/embedcfg"
	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/search"
)

// registerSearchRoutes wires the semantic-search endpoints. s.search may be
// nil (minimal builds) — the handlers answer 503 then.
func (s *Server) registerSearchRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/embed/local", s.handleLocalModels)
	mux.HandleFunc("POST /api/embed/local", s.handleLocalModels)
	mux.HandleFunc("GET /api/embed", s.handleGetEmbed)
	mux.HandleFunc("PUT /api/embed", s.handlePutEmbed)
	mux.HandleFunc("GET /api/search", s.handleSearch)
	mux.HandleFunc("GET /api/search/status", s.handleSearchStatus)
	mux.HandleFunc("POST /api/search/decision", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ID     int64  `json:"id"`
			Action string `json:"action"`
		}
		if s.search == nil || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil || !s.search.Decide(in.ID, in.Action) {
			writeJSON(w, 409, map[string]string{"error": "目录状态已变化，请刷新任务进度"})
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/search/stop", func(w http.ResponseWriter, r *http.Request) {
		if s.search == nil {
			http.Error(w, "unavailable", 503)
			return
		}
		s.search.Stop()
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("GET /api/library/media", func(w http.ResponseWriter, r *http.Request) {
		if s.search == nil {
			http.Error(w, "unavailable", 503)
			return
		}
		text, err := s.search.MediaText(r.URL.Query().Get("path"))
		if err != nil {
			writeJSON(w, 404, map[string]string{"error": "尚无媒体识别记录，请开启本地媒体识别后索引此目录。"})
			return
		}
		writeJSON(w, 200, map[string]string{"content": text})
	})
	mux.HandleFunc("GET /api/library/folders", func(w http.ResponseWriter, r *http.Request) {
		if s.search == nil {
			http.Error(w, "unavailable", 503)
			return
		}
		folders, next, err := s.search.FolderPage(r.Context(), r.URL.Query().Get("path"), atoiDefault(r.URL.Query().Get("offset"), 0))
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		w.Header().Set("X-Next-Offset", fmt.Sprint(next))
		writeJSON(w, 200, folders)
	})
	mux.HandleFunc("POST /api/search/reindex", s.handleSearchReindex)
}

const localEmbedURL = "http://127.0.0.1:18261/v1"

// Only the loopback service owns the pinned download catalog and its cache.
func (s *Server) handleLocalModels(w http.ResponseWriter, r *http.Request) {
	var body bytes.Buffer
	if r.Method == http.MethodPost {
		var in struct {
			Model string `json:"model"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil || in.Model == "" {
			writeJSON(w, 400, map[string]string{"error": "请选择模型"})
			return
		}
		_ = json.NewEncoder(&body).Encode(in)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, r.Method, "http://127.0.0.1:18261/catalog", &body)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		writeJSON(w, 503, map[string]string{"error": "本地模型服务不可用"})
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == 409 {
		writeJSON(w, 409, map[string]string{"error": "已有下载任务，请稍后重试"})
		return
	}
	if resp.StatusCode == 400 {
		writeJSON(w, 400, map[string]string{"error": "不支持该模型"})
		return
	}
	var result json.RawMessage
	if resp.StatusCode >= 300 || json.NewDecoder(io.LimitReader(resp.Body, 16384)).Decode(&result) != nil {
		writeJSON(w, 502, map[string]string{"error": "无法获取本地模型列表"})
		return
	}
	writeJSON(w, resp.StatusCode, result)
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
	if in.APIKey == "" && old.BaseURL == in.BaseURL {
		in.APIKey = old.APIKey
	}
	if in.BaseURL == "" && in.Model == "" {
		// clearing the config disables search
		if err := s.search.Configure(embedcfg.Config{}); err != nil {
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
	if strings.TrimRight(in.BaseURL, "/") == localEmbedURL {
		in.APIKey = ""
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		vecs, err := search.Embed(ctx, embedcfg.Config(in), []string{"test"})
		if err != nil || len(vecs[0]) == 0 {
			writeJSON(w, 502, map[string]string{"error": "本地模型试运行失败，请确认下载完整。原配置已保留。"})
			return
		}
	}
	if err := s.search.Configure(embedcfg.Config(in)); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// keep the V2 registry in step with the settings change (provider
	// endpoint + default binding); failure is logged, not fatal
	s.aiSyncEmbed(r.Context())

	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reindexing": false})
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
	hits, err := s.search.QueryIn(ctx, q, limit, r.URL.Query().Get("root"), r.URL.Query().Get("kind"))
	if err == search.ErrLibraryRoot {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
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

func (s *Server) handleSearchReindex(w http.ResponseWriter, r *http.Request) {
	if s.search == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search not available"})
		return
	}
	var in struct {
		Paths []string `json:"paths"`
		search.MediaOptions
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&in) != nil || len(in.Paths) == 0 || len(in.Paths) > 128 {
		writeJSON(w, 400, map[string]string{"error": "请选择 1 到 128 个文件夹"})
		return
	}
	// SEC-11: indexing stays inside the library selection.
	if os.Getenv("PAGENT_ALLOW_ANY_LIBRARY_ROOT") != "1" {
		sel, _ := library.Load(s.libraryPath)
		for _, p := range in.Paths {
			if !pathInRoots(filepath.ToSlash(filepath.Clean(p)), sel.Paths) {
				writeJSON(w, 400, map[string]string{"error": "目录不在资料库选择范围内: " + p})
				return
			}
		}
	}
	if err := s.search.StartWithMedia(in.Paths, in.MediaOptions); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 202, map[string]bool{"started": true})
}

// pathInRoots reports whether p equals or sits under one of the roots.
func pathInRoots(p string, roots []string) bool {
	if p == "" || p == "/" {
		return false
	}
	for _, r := range roots {
		if p == r || strings.HasPrefix(p, strings.TrimRight(r, "/")+"/") {
			return true
		}
	}
	return false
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
