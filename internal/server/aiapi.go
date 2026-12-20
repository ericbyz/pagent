// aiapi exposes the Model Registry (V2 M01) read side and capability
// binding. Every route sits behind authWrap like the rest of /api (SEC-1).
package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/ericbyz/pagent/internal/ai"
	"github.com/ericbyz/pagent/internal/embedcfg"
)

// modelIDRe matches model and capability identifiers (same shape as the
// registry's manifest id rule).
var modelIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/@:-]{0,127}$`)

// SetAI installs the AI manager (called by cmd/pagent after the registry is
// open and synced).
func (s *Server) SetAI(m *ai.Manager) { s.aiMgr = m }

func (s *Server) registerAIRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ai/models", s.handleAIModels)
	mux.HandleFunc("GET /api/ai/capabilities", s.handleAICapabilities)
	mux.HandleFunc("PUT /api/ai/capabilities/{name}", s.requireAdminWrap(s.handleAISetDefault))
}

func (s *Server) handleAIModels(w http.ResponseWriter, r *http.Request) {
	if s.aiMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ai manager not available"})
		return
	}
	models, err := s.aiMgr.Status(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

func (s *Server) handleAICapabilities(w http.ResponseWriter, r *http.Request) {
	if s.aiMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ai manager not available"})
		return
	}
	caps, err := s.aiMgr.Capabilities(r.Context())
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"capabilities": caps})
}

// handleAISetDefault switches the default model for a capability. The
// switch is metadata-only: indexes keep serving until Search V2 migrates
// them (docs/architecture-v2.md §6), so a wrong choice is reversible.
func (s *Server) handleAISetDefault(w http.ResponseWriter, r *http.Request) {
	if s.aiMgr == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "ai manager not available"})
		return
	}
	name := r.PathValue("name")
	if !modelIDRe.MatchString(name) || strings.Contains(name, "/") {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid capability"})
		return
	}
	var in struct {
		ModelID string `json:"model_id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	in.ModelID = strings.TrimSpace(in.ModelID)
	if _, err := s.aiMgr.Model(in.ModelID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown model"})
		return
	}
	if err := s.aiMgr.SetBinding(name, in.ModelID); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// aiSyncEmbed imports the current embedding settings into the registry.
// Called at boot and after Settings saves a new embedding config.
func (s *Server) aiSyncEmbed(ctx context.Context) {
	if s.aiMgr == nil {
		return
	}
	cfg, _ := embedcfg.Load(s.embedPath)
	if err := s.aiMgr.SyncEmbeddingConfig(ctx, cfg); err != nil {
		s.log.Warn("ai: embedding config sync failed", "err", err)
	}
}

// localEmbedProbe reports which pinned models are installed on the local
// :18261 service. Only a loopback endpoint is probed — a remote config
// must never see its credentials sent to a status call (SEC-6), and remote
// install state is unknowable anyway.
// LocalEmbedProbe reports which pinned models are installed on the local
// :18261 service (exported for cmd/pagent wiring).
func LocalEmbedProbe(baseURL string) func(ctx context.Context, modelID string) (bool, error) {
	host := strings.TrimPrefix(strings.TrimRight(baseURL, "/"), "http://")
	host = hostBeforePort(host)
	if host != "127.0.0.1" && host != "localhost" && host != "[::1]" {
		return nil
	}
	catalogURL := strings.TrimRight(baseURL, "/")
	if i := strings.LastIndex(catalogURL, "/embeddings"); i >= 0 {
		catalogURL = catalogURL[:i]
	}
	catalogURL += "/catalog"
	return func(ctx context.Context, modelID string) (bool, error) {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, catalogURL, nil)
		if err != nil {
			return false, err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false, errors.New("catalog status " + resp.Status)
		}
		var cat struct {
			Models []struct {
				ID        string `json:"id"`
				Installed bool   `json:"installed"`
			} `json:"models"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&cat); err != nil {
			return false, err
		}
		for _, m := range cat.Models {
			if m.ID == modelID {
				return m.Installed, nil
			}
		}
		return false, nil
	}
}

func hostBeforePort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	if i := strings.Index(host, "/"); i >= 0 { // strip path remnant
		host = host[:i]
	}
	return host
}
