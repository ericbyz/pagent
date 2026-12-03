package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"

	"github.com/ericbyz/pagent/internal/policy"
)

var policyMu sync.Mutex

// handleGetPolicy returns the effective policy (runtime engine values).
func (s *Server) handleGetPolicy(w http.ResponseWriter, _ *http.Request) {
	e := s.policy.Load()
	writeJSON(w, http.StatusOK, map[string]any{
		"preset": string(e.Preset()),
		"allow":  e.AllowList(),
		"deny":   e.DenyList(),
	})
}

// handlePutPolicy switches the runtime policy and persists it as a state
// override (/var/lib/pagent is writable under ProtectSystem=strict; /etc is
// not). The override wins over config.json on the next start.
func (s *Server) handlePutPolicy(w http.ResponseWriter, r *http.Request) {
	policyMu.Lock()
	defer policyMu.Unlock()

	var in struct {
		Preset string   `json:"preset"`
		Allow  []string `json:"allow"`
		Deny   []string `json:"deny"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	engine := policy.New(policy.Preset(in.Preset), in.Allow, in.Deny)
	s.policy.Store(engine)

	override := struct {
		PolicyPreset string   `json:"policy_preset"`
		PolicyAllow  []string `json:"policy_allow,omitempty"`
		PolicyDeny   []string `json:"policy_deny,omitempty"`
	}{
		PolicyPreset: string(engine.Preset()),
		PolicyAllow:  in.Allow,
		PolicyDeny:   in.Deny,
	}
	data, err := json.MarshalIndent(override, "", "  ")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	path := filepath.Join(s.cfg.DataDir, "policy.override.json")
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"preset": string(engine.Preset()),
	})
}

var _ = sync.Mutex{}
