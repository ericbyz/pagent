package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ericbyz/pagent/internal/authz"
	"github.com/ericbyz/pagent/internal/policy"
)

var policyMu sync.Mutex

// handleGetPolicy returns the effective policy (runtime engine values).
func (t *Tenant) handleGetPolicy(w http.ResponseWriter, _ *http.Request) {
	e := t.policy.Load()
	writeJSON(w, http.StatusOK, map[string]any{
		"preset": string(e.Preset()),
		"allow":  e.AllowList(),
		"deny":   e.DenyList(),
		"rules":  e.Rules(),
	})
}

// validateRule checks one policy-v2 rule's shape.
func validateRule(r policy.Rule) error {
	switch r.Decision {
	case policy.Allow, policy.Confirm, policy.Deny:
	default:
		return errBad("decision must be allow/confirm/deny")
	}
	switch authz.CmdClass(strings.ToLower(r.CmdClass)) {
	case "", authz.CmdRead, authz.CmdWrite, authz.CmdExec:
	default:
		return errBad("cmd_class must be read/write/exec or empty")
	}
	if r.Tool == "" && r.PathPrefix == "" && r.CmdClass == "" {
		return errBad("rule needs at least one matcher (tool / path_prefix / cmd_class)")
	}
	// POSIX (TOS /Volume1/...) or Windows drive roots; absPath accepts
	// both regardless of the build host's OS
	if r.PathPrefix != "" && !absPath(r.PathPrefix) {
		return errBad("path_prefix must be absolute: " + r.PathPrefix)
	}
	return nil
}

func errBad(msg string) error { return &badRule{msg} }

type badRule struct{ msg string }

func (e *badRule) Error() string { return e.msg }

// handlePutPolicy switches the runtime policy and persists it as a state
// override (the data dir is writable under ProtectSystem=strict; /etc is
// not). The override wins over config.json on the next start.
func (t *Tenant) handlePutPolicy(w http.ResponseWriter, r *http.Request) {
	policyMu.Lock()
	defer policyMu.Unlock()

	var in struct {
		Preset string        `json:"preset"`
		Allow  []string      `json:"allow"`
		Deny   []string      `json:"deny"`
		Rules  []policy.Rule `json:"rules"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if len(in.Rules) > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "too many rules (max 128)"})
		return
	}
	for i := range in.Rules {
		in.Rules[i].CmdClass = strings.ToLower(in.Rules[i].CmdClass)
		if err := validateRule(in.Rules[i]); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
	}
	current := t.policy.Load()
	if in.Allow == nil {
		in.Allow = current.AllowList()
	}
	if in.Deny == nil {
		in.Deny = current.DenyList()
	}
	engine := policy.NewV2(policy.Preset(in.Preset), in.Allow, in.Deny, in.Rules, t.grants)

	override := struct {
		PolicyPreset string        `json:"policy_preset"`
		PolicyAllow  []string      `json:"policy_allow,omitempty"`
		PolicyDeny   []string      `json:"policy_deny,omitempty"`
		PolicyRules  []policy.Rule `json:"policy_rules,omitempty"`
	}{
		PolicyPreset: string(engine.Preset()),
		PolicyAllow:  in.Allow,
		PolicyDeny:   in.Deny,
		PolicyRules:  in.Rules,
	}
	data, err := json.MarshalIndent(override, "", "  ")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	path := filepath.Join(t.cfg.DataDir, "policy.override.json")
	if err := os.WriteFile(path+".tmp", append(data, '\n'), 0o644); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		os.Remove(path + ".tmp")
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	t.policy.Store(engine)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"preset": string(engine.Preset()),
	})
}

// ---- scoped grants API (policy v2) ----

// handleGetGrants lists live scoped grants (diagnostics / Settings UI).
func (t *Tenant) handleGetGrants(w http.ResponseWriter, _ *http.Request) {
	grants := t.grants.Active()
	if grants == nil {
		grants = []authz.Grant{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": grants})
}

// handlePostGrant records a scoped authorization from a user confirmation
// ("allow this folder for the session", "allow this command once", ...).
// Validation is strict: an absolute path prefix or an explicit tool/class
// matcher is required so a grant can never mean "everything".
func (t *Tenant) handlePostGrant(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Tool       string `json:"tool"`
		PathPrefix string `json:"path_prefix"`
		CmdClass   string `json:"cmd_class"`
		Scope      string `json:"scope"`
		TTLSeconds int    `json:"ttl_seconds"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	in.CmdClass = strings.ToLower(strings.TrimSpace(in.CmdClass))
	if in.Tool == "" && in.PathPrefix == "" && in.CmdClass == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "grant needs at least one matcher (tool / path_prefix / cmd_class)"})
		return
	}
	if in.PathPrefix != "" && !absPath(in.PathPrefix) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "path_prefix must be absolute: " + in.PathPrefix})
		return
	}
	if in.CmdClass != "" {
		switch authz.CmdClass(in.CmdClass) {
		case authz.CmdRead, authz.CmdWrite, authz.CmdExec:
		default:
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cmd_class must be read/write/exec"})
			return
		}
	}
	g := authz.Grant{Tool: in.Tool, PathPrefix: in.PathPrefix, CmdClass: authz.CmdClass(in.CmdClass)}
	switch in.Scope {
	case "", "once":
		g.Scope = authz.GrantOnce
	case "session":
		g.Scope = authz.GrantSession
	case "timed":
		ttl := in.TTLSeconds
		if ttl <= 0 || ttl > 24*3600 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "timed grants need ttl_seconds in 1..86400"})
			return
		}
		g.Scope = authz.GrantTimed
		g.Expires = time.Now().Add(time.Duration(ttl) * time.Second)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "scope must be once/session/timed"})
		return
	}
	t.grants.Add(g)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleDeleteGrants clears every scoped grant (logout / Settings reset).
func (t *Tenant) handleDeleteGrants(w http.ResponseWriter, _ *http.Request) {
	t.grants.Clear()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
