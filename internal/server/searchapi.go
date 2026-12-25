package server

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ericbyz/pagent/internal/embedcfg"
	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/media"
	"github.com/ericbyz/pagent/internal/search"
)

// registerSearchRoutes wires the semantic-search endpoints. t.ix may be
// nil (minimal builds) — the handlers answer 503 then.
func (s *Server) registerSearchRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/embed/local", s.handleLocalModels) // catalog read: any user
	mux.HandleFunc("POST /api/embed/local", s.requireAdminWrap(s.handleLocalModels))
	// media model catalog: pinned downloads land in <data>/media
	mux.HandleFunc("GET /api/media/local", s.handleMediaLocal) // catalog read: any user
	mux.HandleFunc("POST /api/media/local", s.requireAdminWrap(s.handleMediaLocal))
	mux.HandleFunc("GET /api/embed", s.tHandler((*Tenant).handleGetEmbed))
	mux.HandleFunc("PUT /api/embed", s.requireAdminWrap(s.handlePutEmbedAll))
	mux.HandleFunc("GET /api/search", s.tHandler((*Tenant).handleSearch))
	mux.HandleFunc("GET /api/search/status", s.tHandler((*Tenant).handleSearchStatus))
	mux.HandleFunc("POST /api/search/decision", s.tHandler((*Tenant).handleSearchDecision))
	mux.HandleFunc("POST /api/search/stop", s.tHandler((*Tenant).handleSearchStop))
	mux.HandleFunc("GET /api/library/media", s.tHandler((*Tenant).handleLibraryMediaText))
	mux.HandleFunc("GET /api/library/folders", s.tHandler((*Tenant).handleLibraryFolders))
	mux.HandleFunc("POST /api/search/reindex", s.tHandler((*Tenant).handleSearchReindex))
}

// handleSearchDecision applies a pending decision (pause/resume/confirm).
func (t *Tenant) handleSearchDecision(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID     int64  `json:"id"`
		Action string `json:"action"`
	}
	if t.ix == nil || json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil || !t.ix.Decide(in.ID, in.Action) {
		writeJSON(w, 409, map[string]string{"error": "目录状态已变化，请刷新任务进度"})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleSearchStop stops the running index build.
func (t *Tenant) handleSearchStop(w http.ResponseWriter, _ *http.Request) {
	if t.ix == nil {
		http.Error(w, "unavailable", 503)
		return
	}
	t.ix.Stop()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleLibraryMediaText serves the media annotation text for one file.
func (t *Tenant) handleLibraryMediaText(w http.ResponseWriter, r *http.Request) {
	if t.ix == nil {
		http.Error(w, "unavailable", 503)
		return
	}
	text, err := t.ix.MediaText(r.URL.Query().Get("path"))
	if err != nil {
		switch {
		case errors.Is(err, search.ErrNotIndexed):
			writeJSON(w, 404, map[string]string{"error": err.Error()})
		case !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, search.ErrMediaFailed):
			writeJSON(w, 500, map[string]string{"error": "读取识别记录失败，请稍后重试。"})
		case !t.ix.MediaReady():
			writeJSON(w, 503, map[string]string{"error": "本地媒体识别不可用。请在设置中检查媒体组件和本机向量模型。"})
		case errors.Is(err, search.ErrMediaFailed):
			writeJSON(w, 422, map[string]string{"error": err.Error()})
		default:
			writeJSON(w, 404, map[string]string{"error": "此文件尚未识别，可以对所在目录开启媒体识别。"})
		}
		return
	}
	writeJSON(w, 200, map[string]string{"content": text})
}

// handleLibraryFolders pages the folder tree for the picker.
func (t *Tenant) handleLibraryFolders(w http.ResponseWriter, r *http.Request) {
	if t.ix == nil {
		http.Error(w, "unavailable", 503)
		return
	}
	folders, next, err := t.ix.FolderPage(r.Context(), r.URL.Query().Get("path"), atoiDefault(r.URL.Query().Get("offset"), 0))
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("X-Next-Offset", fmt.Sprint(next))
	writeJSON(w, 200, folders)
}

const localEmbedURL = "http://127.0.0.1:18261/v1"

// handleMediaLocal serves the pinned media-model catalog and starts
// downloads (internal/media/catalog.go). Response mirrors the embed
// catalog shape so the settings UI reuses its row/polling pattern:
// { models: [{id,size,installed,missing}], job: {model,running,bytes,error} }
func (s *Server) handleMediaLocal(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var in struct {
			Model string `json:"model"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in) != nil || in.Model == "" {
			writeJSON(w, 400, map[string]string{"error": "请选择模型"})
			return
		}
		if err := media.StartDownload(in.Model); err != nil {
			if errors.Is(err, media.ErrBusy) {
				writeJSON(w, 409, map[string]string{"error": err.Error()})
				return
			}
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	models, job := media.CatalogStatus()
	out := struct {
		Models []struct {
			ID        string   `json:"id"`
			Size      int64    `json:"size"`
			Installed bool     `json:"installed"`
			Missing   []string `json:"missing,omitempty"`
		} `json:"models"`
		Job media.CatalogJob `json:"job"`
	}{Job: job}
	for _, m := range models {
		row := struct {
			ID        string   `json:"id"`
			Size      int64    `json:"size"`
			Installed bool     `json:"installed"`
			Missing   []string `json:"missing,omitempty"`
		}{ID: m.ID, Size: m.Size}
		installed, missing := media.ModelState(m.ID)
		row.Installed, row.Missing = installed, missing
		out.Models = append(out.Models, row)
	}
	writeJSON(w, 200, out)
}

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
func (t *Tenant) SetSearch(ix *search.Indexer) { t.ix = ix }

func (t *Tenant) handleGetEmbed(w http.ResponseWriter, _ *http.Request) {
	if t.ix == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search not available"})
		return
	}
	cfg, ok := t.ix.Config()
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

// requireAdminWrap wraps a plain handler behind the TOS admin gate (for
// the few global endpoints not routed through tHandler).
func (s *Server) requireAdminWrap(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.subjectAdmin(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅管理员可以修改全局设置"})
			return
		}
		h(w, r)
	}
}

// handlePutEmbedAll saves the GLOBAL embedding config (admin) and applies
// it to every tenant's indexer — single source of truth, users inherit.
func (s *Server) handlePutEmbedAll(w http.ResponseWriter, r *http.Request) {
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
		// clearing the config disables search everywhere
		if err := os.WriteFile(s.embedPath, []byte("{}"), 0o600); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	} else {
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
		data, _ := json.MarshalIndent(embedcfg.Config(in), "", "  ")
		if err := os.WriteFile(s.embedPath, data, 0o600); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
	}
	// apply to every tenant (existing and future imports)
	s.tenantsMu.Lock()
	var lastErr error
	for _, t := range s.tenants {
		if t.ix == nil {
			continue
		}
		cfg, _ := embedcfg.Load(s.embedPath)
		if err := t.ix.Configure(cfg); err != nil {
			lastErr = err
		}
	}
	s.tenantsMu.Unlock()
	if lastErr != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": lastErr.Error()})
		return
	}
	// keep the V2 registry in step with the settings change (provider
	// endpoint + default binding); failure is logged, not fatal
	s.aiSyncEmbed(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reindexing": false})
}

func (t *Tenant) handleSearch(w http.ResponseWriter, r *http.Request) {
	if t.ix == nil {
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
	hits, degraded, err := t.ix.QueryWithStatus(ctx, q, limit, r.URL.Query().Get("root"), r.URL.Query().Get("kind"))
	if err == search.ErrLibraryRoot {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if degraded {
		w.Header().Set("X-Pagent-Search-Mode", "lexical")
	}
	if hits == nil {
		hits = []search.Hit{}
	}
	writeJSON(w, http.StatusOK, hits)
}

func (t *Tenant) handleSearchStatus(w http.ResponseWriter, _ *http.Request) {
	if t.ix == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search not available"})
		return
	}
	writeJSON(w, http.StatusOK, t.ix.Status())
}

func (t *Tenant) handleSearchReindex(w http.ResponseWriter, r *http.Request) {
	if t.ix == nil {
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
		sel, _ := library.Load(t.libraryPath)
		for _, p := range in.Paths {
			if !pathInRoots(filepath.ToSlash(filepath.Clean(p)), sel.Paths) {
				writeJSON(w, 400, map[string]string{"error": "目录不在资料库选择范围内: " + p})
				return
			}
		}
	}
	if err := t.ix.StartWithMedia(in.Paths, in.MediaOptions); err != nil {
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
