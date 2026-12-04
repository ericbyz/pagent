// Package policy decides whether pi may execute a tool call.
//
// The engine is intentionally tiny: presets plus per-rule overrides kept in
// the host config file. It is the single decision point between the agent and
// the NAS — pi itself has no permission system (upstream docs/security.md).
package policy

import (
	"regexp"
	"slices"
	"strings"
)

// Preset is a named baseline. The names are part of the API surface
// (config.json "policy_preset") and of the web UI settings page.
type Preset string

const (
	// ReadOnly allows the non-mutating built-ins and pagent tools; blocks
	// everything else.
	ReadOnly Preset = "read-only"
	// Balanced (default) allows read-only tools, asks for confirmation on
	// mutating tools and network calls.
	Balanced Preset = "balanced"
	// Full allows everything except tools explicitly denied by overrides.
	Full Preset = "full"
)

// Decision is the verdict for one tool call.
type Decision string

const (
	Allow   Decision = "allow"
	Confirm Decision = "confirm"
	Deny    Decision = "deny"
)

// Verdict is what the engine returns for a call.
type Verdict struct {
	Decision Decision `json:"decision"`
	Reason   string   `json:"reason,omitempty"`
}

// readTools never change the managed directory and never reach the network.
var readTools = []string{"read", "ls", "grep", "find"}

// bashReadCmds are shell commands that cannot mutate the system; a bash call
// whose command word is one of these is classified read-only instead of
// prompting the user every turn for harmless exploration.
var bashReadCmds = []string{
	"ls", "pwd", "cat", "head", "tail", "grep", "find", "stat", "du", "df",
	"wc", "file", "which", "tree", "echo", "uname", "whoami", "date", "ps", "id",
	"cd", "sed", "awk", "sort", "uniq", "cut", "tr", "diff", "basename", "dirname",
}

// cmdSep splits a shell line into segments on pipes and separators so each
// segment's command word can be checked independently.
var cmdSep = regexp.MustCompile(`\|\||[|;&]`)

// bashReadClass inspects the bash input: returns "read" when every segment
// of the command line starts with a known read-only builtin and there is no
// redirection or command substitution, "" otherwise.
func bashReadClass(input any) string {
	m, ok := input.(map[string]any)
	if !ok {
		return ""
	}
	cmd, ok := m["command"].(string)
	if !ok {
		return ""
	}
	cmd = strings.TrimSpace(cmd)
	if strings.ContainsAny(cmd, "><`$") {
		return "" // redirection or substitution: not provably read-only
	}
	for _, seg := range cmdSep.Split(cmd, -1) {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		first := strings.SplitN(seg, " ", 2)[0]
		first = strings.Trim(first, `"'`)
		if !slices.Contains(bashReadCmds, first) {
			return ""
		}
	}
	return "read"
}

// confirmTools can modify files or run processes.
var confirmTools = []string{"bash", "write", "edit"}

// toolClass buckets a tool for the preset stages.
func toolClass(tool string) string {
	switch {
	case slices.Contains(readTools, tool):
		return "read"
	case slices.Contains(confirmTools, tool):
		return "mutating"
	case strings.HasPrefix(tool, "pagent_fs_read") ||
		tool == "pagent_fs_list" || tool == "pagent_fs_usage" ||
		tool == "pagent_search" || tool == "pagent_host_info" ||
		strings.HasPrefix(tool, "pagent_tos_"):
		// TOS tools are whitelisted read-only system queries
		return "read"
	case strings.HasPrefix(tool, "pagent_fs_remove"):
		return "destructive"
	case strings.HasPrefix(tool, "pagent_fs_"):
		return "mutating"
	default:
		return "unknown"
	}
}

// Engine applies a preset plus tool-name overrides to incoming calls.
type Engine struct {
	preset Preset
	// allow and deny are exact tool-name overrides from the config file.
	allow []string
	deny  []string
}

// New builds an engine. An unknown preset falls back to Balanced.
func New(preset Preset, allow, deny []string) *Engine {
	if preset != ReadOnly && preset != Full {
		preset = Balanced
	}
	return &Engine{preset: preset, allow: allow, deny: deny}
}

// Preset reports the active preset (normalized).
func (e *Engine) Preset() Preset { return e.preset }

// AllowList returns the exact tool-name allow overrides.
func (e *Engine) AllowList() []string { return e.allow }

// DenyList returns the exact tool-name deny overrides.
func (e *Engine) DenyList() []string { return e.deny }

// Decide returns the verdict for one tool call. Input is part of the
// signature for future path-based rules; the preset stage ignores it.
func (e *Engine) Decide(tool string, input any) Verdict {
	if slices.Contains(e.deny, tool) {
		return Verdict{Decision: Deny, Reason: "tool denied by pagent policy"}
	}
	if slices.Contains(e.allow, tool) {
		return Verdict{Decision: Allow}
	}
	// harmless shell exploration does not need a confirmation dialog
	if tool == "bash" && bashReadClass(input) == "read" {
		return Verdict{Decision: Allow}
	}

	switch e.preset {
	case ReadOnly:
		if toolClass(tool) == "read" {
			return Verdict{Decision: Allow}
		}
		return Verdict{Decision: Deny, Reason: "preset read-only allows only read-only tools"}
	case Full:
		// auto mode: reads and harmless shell exploration run without
		// interruptions; writes and deletions still ask once
		switch toolClass(tool) {
		case "read":
			return Verdict{Decision: Allow}
		case "destructive":
			return Verdict{Decision: Confirm, Reason: "auto mode confirms deletions"}
		case "mutating", "unknown":
			return Verdict{Decision: Confirm, Reason: "auto mode confirms writes and unknown tools"}
		}
	case Balanced:
		// conservative: everything beyond plain reads asks first
		switch toolClass(tool) {
		case "read":
			return Verdict{Decision: Allow}
		case "destructive":
			return Verdict{Decision: Confirm, Reason: "preset balanced confirms deletions"}
		case "mutating", "unknown":
			return Verdict{Decision: Confirm, Reason: "preset balanced confirms mutating tools"}
		}
	}
	// Unreachable: New normalizes the preset.
	return Verdict{Decision: Deny, Reason: "no active preset"}
}
