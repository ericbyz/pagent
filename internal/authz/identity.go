package authz

import (
	"context"
	"regexp"
	"strings"
)

// Subject is the authenticated principal of a request (authz Phase C):
// the TOS user the browser session belongs to, resolved from
// /v2/desktop/init at session-validation time.
//
// M1 scope: only administrators pass the gate (AppCenter rule: admins can
// open every app; normal users need a per-app grant, opened up in M2 via
// the app-access check). Name is the isolation key for per-user state from
// M2 on.
type Subject struct {
	Name  string `json:"name"`      // TOS username ("tosuser")
	Role  int    `json:"role"`      // raw user_role from desktop/init (0 = admin)
	Admin bool   `json:"admin"`     // Explicit numeric admin or TOS root group
	Cookie string `json:"-"`        // raw TOS cookie header (delegation source)
}

// Identity is what GET /api/auth reports for the UI (no secrets).
type Identity struct {
	Name  string `json:"name"`
	Role  int    `json:"role"`
	Admin bool   `json:"admin"`
}

// Identity projects the subject for the API surface.
func (s *Subject) Identity() Identity {
	if s == nil {
		return Identity{}
	}
	return Identity{Name: s.Name, Role: s.Role, Admin: s.Admin}
}

type subjectKey struct{}

// WithSubject stores the resolved subject on the request context.
func WithSubject(ctx context.Context, sub *Subject) context.Context {
	return context.WithValue(ctx, subjectKey{}, sub)
}

// SubjectFrom returns the request's subject or nil (bridge/dev-less callers).
func SubjectFrom(ctx context.Context) *Subject {
	sub, _ := ctx.Value(subjectKey{}).(*Subject)
	return sub
}

// SubjectNameFrom returns the TOS username on the request context
// ("" for bridge or unauthenticated callers).
func SubjectNameFrom(ctx context.Context) string {
	if sub := SubjectFrom(ctx); sub != nil {
		return sub.Name
	}
	return ""
}

// devUserEnv is the optional development identity (PAGENT_DEV_USER). It is
// honored only for loopback requests and only when the environment variable
// is set — production units never set it (scripts/validate.py checks the
// shipped unit), so it cannot become a backdoor.
const DevUserEnv = "PAGENT_DEV_USER"

// devNameSanitize keeps usernames directory-safe: TOS names are already
// restricted by the platform, this is defense in depth for data/users/<name>.
var devNameSanitize = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

// SanitizeName makes a TOS username safe as a path segment.
func SanitizeName(name string) string {
	return devNameSanitize.ReplaceAllString(strings.TrimSpace(name), "_")
}
