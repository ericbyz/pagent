// Package policy decides whether pi may execute a tool call.
//
// The engine is intentionally tiny: presets plus per-rule overrides kept in
// the host config file. It is the single decision point between the agent and
// the NAS — pi itself has no permission system (upstream docs/security.md).
package policy

import (
	"slices"
	"strings"

	"github.com/ericbyz/pagent/internal/authz"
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

// Only tools with a known non-mutating contract qualify for read-only.
// Shell commands can execute arbitrary programs even via seemingly safe flags.
var readTools = []string{
	"read", "ls", "grep", "find",
	"pagent_fs_read", "pagent_fs_list", "pagent_fs_usage", "pagent_fs_search",
	"pagent_search", "pagent_host_info",
	"pagent_tos_apps", "pagent_tos_storage", "pagent_tos_desktop",
	// pagent_tos_cli is a fixed read-only allowlist (internal/toscli); the
	// agent picks a query key and cannot pass arguments, so the whole tool
	// is non-mutating by construction.
	"pagent_tos_cli",
}

// Rule is one policy-v2 rule (P1-8: scope and parameters, not just tool
// names). A rule matches when every non-empty field matches:
//
//	Tool       exact tool name ("" = any tool)
//	PathPrefix path argument must start with this ("/Volume1/docs/")
//	CmdClass   command class for command tools: read|write|exec
//	Decision   allow | confirm | deny
//
// Rules apply after hard denials and before the preset. First match wins.
type Rule struct {
	Tool       string   `json:"tool,omitempty"`
	PathPrefix string   `json:"path_prefix,omitempty"`
	CmdClass   string   `json:"cmd_class,omitempty"`
	Decision   Decision `json:"decision"`
	Reason     string   `json:"reason,omitempty"`
}

// GrantMatcher consults the scoped-authorization store (authz.Grants).
// A match allows the call before any rule or preset.
type GrantMatcher interface {
	Match(tool, path string, class authz.CmdClass) bool
}

// Engine applies a preset plus tool-name overrides to incoming calls.
type Engine struct {
	preset Preset
	// allow and deny are exact tool-name overrides from the config file.
	allow  []string
	deny   []string
	rules  []Rule
	grants GrantMatcher
}

// New builds an engine. An unknown preset falls back to Balanced.
func New(preset Preset, allow, deny []string) *Engine {
	if preset != ReadOnly && preset != Full {
		preset = Balanced
	}
	return &Engine{preset: preset, allow: allow, deny: deny}
}

// NewV2 builds an engine with parameter rules and a scoped-grant matcher
// (both optional). Same preset normalization as New.
func NewV2(preset Preset, allow, deny []string, rules []Rule, grants GrantMatcher) *Engine {
	e := New(preset, allow, deny)
	e.rules = rules
	e.grants = grants
	return e
}

// Rules returns the configured parameter rules.
func (e *Engine) Rules() []Rule { return e.rules }

// callArgs extracts the policy-relevant arguments from a tool call's
// input: the file path for fs tools and the command line for shells.
// Extra/unknown shapes degrade to empty values (tool-name rules still
// apply).
func callArgs(input any) (path, command string) {
	m, ok := input.(map[string]any)
	if !ok {
		return "", ""
	}
	if v, ok := m["path"].(string); ok {
		path = v
	}
	if v, ok := m["command"].(string); ok {
		command = v
	}
	return path, command
}

// Preset reports the active preset (normalized).
func (e *Engine) Preset() Preset { return e.preset }

// AllowList returns the exact tool-name allow overrides.
func (e *Engine) AllowList() []string { return e.allow }

// DenyList returns the exact tool-name deny overrides.
func (e *Engine) DenyList() []string { return e.deny }

// Decide applies hard denials, then scoped grants, then parameter rules,
// then the preset/user exceptions (first match wins). The input carries
// the tool call's arguments as pi saw them (bridge forwards them verbatim).
func (e *Engine) Decide(tool string, input any) Verdict {
	path, command := callArgs(input)

	// 1. hard denials stay absolute: a scoped grant must never resurrect
	// a denied tool (unchanged invariant)
	if slices.Contains(e.deny, tool) {
		return Verdict{Decision: Deny, Reason: "tool denied by pagent policy"}
	}

	// 2. scoped grants from earlier confirmations
	if e.grants != nil {
		class := authz.CmdUnknown
		if command != "" {
			class = authz.ClassifyCommand(command)
		}
		if e.grants.Match(tool, path, class) {
			return Verdict{Decision: Allow, Reason: "authorized by an earlier scoped confirmation"}
		}
	}

	// 2. parameter rules (P1-8): first match wins
	for _, r := range e.rules {
		if r.Tool != "" && r.Tool != tool {
			continue
		}
		if r.PathPrefix != "" && !strings.HasPrefix(path, r.PathPrefix) {
			continue
		}
		if r.CmdClass != "" {
			class := authz.CmdUnknown
			if command != "" {
				class = authz.ClassifyCommand(command)
			}
			if !strings.EqualFold(string(r.CmdClass), string(class)) {
				continue
			}
		}
		switch r.Decision {
		case Allow, Deny:
			return Verdict{Decision: r.Decision, Reason: r.Reason}
		case Confirm:
			return Verdict{Decision: Confirm, Reason: orDefault(r.Reason, "matched a confirm rule")}
		}
	}

	// 3. preset + user exceptions (unchanged behavior)
	if e.preset == Full || slices.Contains(readTools, tool) {
		return Verdict{Decision: Allow}
	}
	if e.preset == ReadOnly {
		return Verdict{Decision: Deny, Reason: "preset read-only allows only read-only tools"}
	}
	if slices.Contains(e.allow, tool) {
		return Verdict{Decision: Allow}
	}
	return Verdict{Decision: Confirm, Reason: "preset balanced requires confirmation for this tool"}
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
