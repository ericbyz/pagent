package server

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/ericbyz/pagent/internal/tosbridge"
)

type tosSession struct {
	mu     sync.Mutex
	cfg    tosbridge.Config
	client *tosbridge.Client
}

func (s *Server) loadTOS() tosbridge.Config {
	cfg, err := tosbridge.LoadConfig(s.tosPath)
	if err != nil {
		return tosbridge.Config{}
	}
	if cfg.Password != "" {
		if key := s.hostKey(); key != nil {
			if pt, err := tosbridge.OpenSecret(key, cfg.Password); err == nil {
				cfg.Password = string(pt)
			} else {
				cfg.Password = "" // corrupted seal: credentials must be re-entered
			}
		} else if strings.HasPrefix(cfg.Password, tosbridge.SecretPrefix) {
			cfg.Password = ""
		}
	}
	return cfg
}

// hostKey lazily loads or creates the local secret-sealing key. It never
// leaves the data tree and the file fence never exposes it to the agent
// (the workdir is a sibling, not an ancestor, of .hostkey).
func (s *Server) hostKey() []byte {
	s.secretOnce.Do(func() {
		path := filepath.Join(s.cfg.DataDir, ".hostkey")
		if b, err := os.ReadFile(path); err == nil && len(b) == 32 {
			s.secretKey = b
			return
		}
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			return
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return
		}
		s.secretKey = b
	})
	return s.secretKey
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
	s.tos.mu.Lock()
	defer s.tos.mu.Unlock()
	if s.tos.client == nil || s.tos.cfg != cfg {
		c, err := tosbridge.NewClient(cfg.BaseURL, cfg.Username, cfg.Password)
		if err != nil {
			return nil
		}
		s.tos.client = c
		s.tos.cfg = cfg
	}
	return s.tos.client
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
	s.tos.mu.Lock()
	defer s.tos.mu.Unlock()
	cfg := s.loadTOS()
	in.BaseURL = strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	if in.BaseURL == "" {
		in.BaseURL = cfg.BaseURL
	}
	if in.Enabled || in.BaseURL != "" {
		u, err := url.Parse(in.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			writeJSON(w, 400, map[string]string{"error": "请填写有效的 TOS HTTP(S) 地址"})
			return
		}
		if in.Password == "" && cfg.Password != "" && strings.TrimRight(cfg.BaseURL, "/") != in.BaseURL {
			writeJSON(w, 400, map[string]string{"error": "修改 TOS 地址时请重新输入密码"})
			return
		}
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
	// seal the password before it touches disk (SEC-6); legacy plaintext
	// files are re-sealed by this save
	if key := s.hostKey(); key != nil && out.Password != "" {
		sealed, err := tosbridge.SealSecret(key, []byte(out.Password))
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		out.Password = sealed
	}
	if err := tosbridge.SaveConfig(s.tosPath, out); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.tos.client = nil
	s.tos.cfg = tosbridge.Config{}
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
	switch in.Path {
	case "/v2/app/list", "/v2/storage/list/volume", "/v2/desktop/init", "/v2/folder/list", "/v2/login/state":
	default:
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "path not in the TOS read allowlist"})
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
