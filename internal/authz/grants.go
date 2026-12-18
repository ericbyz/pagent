package authz

import (
	"strings"
	"sync"
	"time"
)

// Grant scopes. Once consumes itself on first match; Session lives until
// the host clears grants (logout/restart/policy change); Timed carries an
// expiry. Grants are host-scoped today (single-tenant NAS) and get
// namespaced per TOS user in phase C.
type GrantScope string

const (
	GrantOnce    GrantScope = "once"
	GrantSession GrantScope = "session"
	GrantTimed   GrantScope = "timed"
)

// Grant is one scoped authorization: tool calls matching the signature
// are allowed without re-confirmation until the scope expires.
type Grant struct {
	Tool       string     // exact tool name ("" = any tool)
	PathPrefix string     // longest-prefix path scope ("" = any path)
	CmdClass   CmdClass   // command class for command tools ("" = any)
	Scope      GrantScope
	Expires    time.Time  // Timed only
	CreatedAt  time.Time
	LastPath   string     // diagnostic: what the user originally approved
}

// Grants is the runtime scoped-authorization store. Match is consulted by
// the policy engine before presets/rules.
type Grants struct {
	mu     sync.Mutex
	grants []Grant
}

// NewGrants builds the store.
func NewGrants() *Grants { return &Grants{} }

// Add records a grant, replacing an identical-signature entry.
func (g *Grants) Add(grant Grant) {
	now := time.Now()
	if grant.CreatedAt.IsZero() {
		grant.CreatedAt = now
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.grants = pruneLocked(g.grants, now)
	// same signature replaces (refresh)
	kept := g.grants[:0]
	for _, e := range g.grants {
		if e.Tool != grant.Tool || e.PathPrefix != grant.PathPrefix || e.CmdClass != grant.CmdClass {
			kept = append(kept, e)
		}
	}
	g.grants = append(kept, grant)
}

// Match reports whether a live grant covers the call. Once-scope grants
// are consumed on match; expired grants are dropped lazily.
func (g *Grants) Match(tool, path string, class CmdClass) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	g.grants = pruneLocked(g.grants, now)
	best := -1
	for i, e := range g.grants {
		if e.Tool != "" && e.Tool != tool {
			continue
		}
		if e.PathPrefix != "" && !strings.HasPrefix(path, e.PathPrefix) {
			continue
		}
		if e.CmdClass != "" && e.CmdClass != class && !(class == CmdUnknown && e.CmdClass == CmdExec) {
			continue
		}
		if best < 0 || len(e.PathPrefix) > len(g.grants[best].PathPrefix) {
			best = i // longest path scope wins
		}
	}
	if best < 0 {
		return false
	}
	switch g.grants[best].Scope {
	case GrantOnce:
		g.grants = append(g.grants[:best], g.grants[best+1:]...)
	case GrantSession, GrantTimed:
		// stays until cleared/expired
	}
	return true
}

// Clear drops every grant (policy change, logout, host shutdown).
func (g *Grants) Clear() {
	g.mu.Lock()
	g.grants = nil
	g.mu.Unlock()
}

// Active returns the live grants (diagnostics/API).
func (g *Grants) Active() []Grant {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.grants = pruneLocked(g.grants, time.Now())
	out := make([]Grant, len(g.grants))
	copy(out, g.grants)
	return out
}

func pruneLocked(grants []Grant, now time.Time) []Grant {
	kept := grants[:0]
	for _, e := range grants {
		if e.Scope == GrantTimed && now.After(e.Expires) {
			continue
		}
		kept = append(kept, e)
	}
	return kept
}
