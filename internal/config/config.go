// Package config loads the host configuration.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
)

// Config is the host configuration, stored at /etc/pagent/config.json on TOS.
//
// Runtime state (sessions, installed skills, secrets) lives under DataDir and
// is never written back to the config file.
type Config struct {
	// Port is the HTTP port of the web UI and API.
	Port int `json:"port"`
	// DataDir is the writable state directory.
	DataDir string `json:"data_dir"`
	// PolicyPreset is one of "read-only", "balanced", "full" (default).
	// "full" is the auto mode: tools run without confirmation dialogs.
	PolicyPreset string `json:"policy_preset,omitempty"`
	// PolicyAllow / PolicyDeny are exact tool-name overrides applied on top
	// of the preset (deny wins over allow).
	PolicyAllow []string `json:"policy_allow,omitempty"`
	PolicyDeny  []string `json:"policy_deny,omitempty"`

	// Chat runtime paths. Defaults match the deb layout; a development
	// checkout overrides them in the config file.
	PiBinary   string `json:"pi_binary,omitempty"`
	BridgePath string `json:"bridge_path,omitempty"`
	WorkDir    string `json:"work_dir,omitempty"`
	AgentDir   string `json:"agent_dir,omitempty"`
	ModelPath  string `json:"model_path,omitempty"`
	ProviderID string `json:"provider_id,omitempty"`

	// BuiltinSkillsDir ships read-only with the deb; InstalledSkillsDir is
	// the user layer (zip uploads), entries there win on name collisions.
	BuiltinSkillsDir   string `json:"builtin_skills_dir,omitempty"`
	InstalledSkillsDir string `json:"installed_skills_dir,omitempty"`

	// SessionsDir holds pi's persisted conversation JSONL trees.
	SessionsDir string `json:"sessions_dir,omitempty"`

	// TOSConfigPath holds the optional TOS bridge credentials state.
	TOSConfigPath string `json:"tos_config_path,omitempty"`

	// FSRoots are additional browsable trees for the agent's NAS tools.
	// The workdir is always read-write; roots default to read-only unless
	// mode is "rw". Paths must be absolute.
	FSRoots []FSRoot `json:"fs_roots,omitempty"`
}

// FSRoot is one fenced NAS tree (see internal/nasfs).
type FSRoot struct {
	Path string `json:"path"`
	Mode string `json:"mode,omitempty"` // "ro" (default) | "rw"
}

// Defaults matching packaging-extras/pagent.config.default. The port must be
// kept in sync with config.ini (scripts/validate.py checks it).
const (
	DefaultPort    = 18260
	DefaultDataDir = "/var/lib/pagent"
)

// DefaultPath returns the default config file path. $PAGENT_CONFIG overrides
// it, which is also how a development checkout runs outside TOS.
func DefaultPath() string {
	if p := os.Getenv("PAGENT_CONFIG"); p != "" {
		return p
	}
	return "/etc/pagent/config.json"
}

// Load reads the config from path. A missing file is not an error: defaults
// are used instead, so `go run ./cmd/pagent` works on a developer machine.
// $PAGENT_PORT and $PAGENT_DATA_DIR override the loaded values.
func Load(path string) (Config, error) {
	var cfg Config
	if path != "" {
		data, err := os.ReadFile(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return cfg, fmt.Errorf("read config: %w", err)
		default:
			if err := json.Unmarshal(data, &cfg); err != nil {
				return cfg, fmt.Errorf("parse %s: %w", path, err)
			}
		}
	}
	if cfg.Port == 0 {
		cfg.Port = DefaultPort
	}
	if cfg.DataDir == "" {
		cfg.DataDir = DefaultDataDir
	}
	if cfg.PiBinary == "" {
		cfg.PiBinary = "/usr/local/pagent/pi/pi"
	}
	if cfg.BridgePath == "" {
		cfg.BridgePath = "/usr/local/pagent/bridge/index.js"
	}
	if cfg.WorkDir == "" {
		cfg.WorkDir = DefaultDataDir + "/workspace"
	}
	if cfg.AgentDir == "" {
		cfg.AgentDir = DefaultDataDir + "/pi-home"
	}
	if cfg.ModelPath == "" {
		// state, not config: it holds an API key and /etc is read-only under
		// the unit's ProtectSystem=strict; /var/lib/pagent is whitelisted
		cfg.ModelPath = DefaultDataDir + "/models.cfg.json"
	}
	if cfg.ProviderID == "" {
		cfg.ProviderID = "pagent"
	}
	if cfg.BuiltinSkillsDir == "" {
		cfg.BuiltinSkillsDir = "/usr/local/pagent/resources/skills"
	}
	if cfg.InstalledSkillsDir == "" {
		cfg.InstalledSkillsDir = DefaultDataDir + "/skills"
	}
	if cfg.SessionsDir == "" {
		cfg.SessionsDir = DefaultDataDir + "/sessions"
	}
	if len(cfg.FSRoots) == 0 {
		// a NAS assistant should at least see the home trees and the TOS
		// storage volume read-only; writes stay fenced to the workdir
		cfg.FSRoots = []FSRoot{{Path: "/home", Mode: "ro"}, {Path: "/Volume1", Mode: "ro"}}
	}
	if cfg.PolicyPreset == "" {
		// auto mode by default: no confirmation dialogs unless the user
		// switches presets in Settings (deny-list always wins)
		cfg.PolicyPreset = "full"
	}
	if cfg.TOSConfigPath == "" {
		cfg.TOSConfigPath = DefaultDataDir + "/tos.cfg.json"
	}
	if v := os.Getenv("PAGENT_PORT"); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil {
			return cfg, fmt.Errorf("PAGENT_PORT: %w", err)
		}
		cfg.Port = port
	}
	if v := os.Getenv("PAGENT_DATA_DIR"); v != "" {
		cfg.DataDir = v
	}
	if cfg.Port < 1 || cfg.Port > 65535 {
		return cfg, fmt.Errorf("invalid port %d", cfg.Port)
	}
	return cfg, nil
}
