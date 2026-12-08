package server

import (
	"encoding/json"
	"net/http"
	"sync"

	"github.com/ericbyz/pagent/internal/tosbridge"
)

// Read-only TOS API prefixes the bridge may touch. Everything else is
// refused until a future release adds admission-managed write actions
// (mirroring Terai's admission.json idea, but visible in our config).
var tosAllowPrefixes = []string{
	"/v2/app/list",
	"/v2/storage/",
	"/v2/folder/list", // shared folders (library page picker)
	"/v2/desktop/init",
	"/v2/login/state",
	"/v2/system/",
}

var (
	tosMu     sync.Mutex
	tosClient *tosbridge.Client
	tosLoaded bool
)

func (s *Server) loadTOS() tosbridge.Config {
	cfg, err := tosbridge.LoadConfig(s.tosPath)
	if err != nil {
		return tosbridge.Config{}
	}
	return cfg
}

// tosBaseURL returns the TOS web API address to talk to: the stored
// configuration when present, else the local default.
func (s *Server) tosBaseURL() string {
	if cfg := s.loadTOS(); cfg.BaseURL != "" {
		return cfg.BaseURL
	}
	return "http://127.0.0.1:8181"
}

// tosClientFor returns a client for the configured TOS, or nil when the
// bridge is disabled/unconfigured.
func (s *Server) tosClientFor(cfg tosbridge.Config) *tosbridge.Client {
	if !cfg.Valid() {
		return nil
	}
	tosMu.Lock()
	defer tosMu.Unlock()
	if !tosLoaded || tosClient == nil {
		c, err := tosbridge.NewClient(cfg.BaseURL, cfg.Username, cfg.Password)
		if err != nil {
			return nil
		}
		tosClient = c
		tosLoaded = true
	}
	return tosClient
}

// registerTOSRoutes exposes TOS config + the whitelisted read proxy.
func (s *Server) registerTOSRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tos/config", s.handleTOSGetConfig)
	mux.HandleFunc("PUT /api/tos/config", s.handleTOSPutConfig)
	mux.HandleFunc("POST /api/tos/get", s.handleTOSGet)
}

func (s *Server) handleTOSGetConfig(w http.ResponseWriter, _ *http.Request) {
	cfg := s.loadTOS()
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":      cfg.Enabled,
		"base_url":     cfg.BaseURL,
		"username":     cfg.Username,
		"password_set": cfg.Password != "",
	})
}

func (s *Server) handleTOSPutConfig(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled  bool   `json:"enabled"`
		BaseURL  string `json:"base_url"`
		Username string `json:"username"`
		Password string `json:"password"` // empty keeps stored
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	cfg := s.loadTOS()
	if in.BaseURL == "" {
		in.BaseURL = "http://127.0.0.1:8181"
	}
	if in.Password == "" {
		in.Password = cfg.Password
	}
	out := tosbridge.Config{
		Enabled:  in.Enabled,
		BaseURL:  in.BaseURL,
		Username: in.Username,
		Password: in.Password,
	}
	if err := tosbridge.SaveConfig(s.tosPath, out); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// reset the cached client so new credentials take effect immediately
	tosMu.Lock()
	tosClient = nil
	tosLoaded = false
	tosMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleTOSGet proxies a whitelisted read to the TOS web API.
func (s *Server) handleTOSGet(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	allowed := false
	for _, p := range tosAllowPrefixes {
		if in.Path == p || (len(in.Path) > len(p) && in.Path[:len(p)] == p) {
			allowed = true
			break
		}
	}
	if !allowed {
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "path not in the TOS read allowlist (app list, storage, desktop init, system)"})
		return
	}
	cfg := s.loadTOS()
	if !cfg.Valid() {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "TOS bridge disabled or unconfigured (Settings → TOS account)"})
		return
	}
	client := s.tosClientFor(cfg)
	if client == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "TOS client unavailable"})
		return
	}
	raw, err := client.Get(in.Path)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	// pass the TOS envelope through untouched
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}
