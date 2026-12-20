package server

// HTTP transport for authentication (SEC-1/2/3 + authz Phase C in
// docs/review-2026-12-17.md and architecture.md「鉴权与凭据」).
//
// There is no local account: a human request is authenticated by the
// platform session cookies it carries (resolved into a Subject via
// internal/authz), a pi child by its per-spawn token. All decisions live
// in internal/authz; this file is the thin adapter (middleware, context,
// the identity endpoint).

import (
	"net"
	"net/http"
	"os"
	"strings"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/authz"
)

const (
	clientHeader = "X-Pagent-Client" // forces CORS preflight; blocks simple-form CSRF
	bridgeHeader = "X-Pagent-Token"
)

// bridgeAllowed reports whether a path is within the bridge token scope.
func bridgeAllowed(path string) bool {
	return authz.BridgeAllowed(path)
}

func (s *Server) csrfOK(r *http.Request, principal string) bool {
	return authz.CSRF(r, principal, clientHeader)
}

func sameHost(origin, host string) bool {
	return authz.SameHost(origin, host)
}

// ---- middleware ----

// authWrap enforces authentication and CSRF for /api/*. /api/health and
// the identity probe stay open; everything outside /api/ is the SPA shell.
func (s *Server) authWrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/api/health" || p == "/api/auth" {
			next.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(p, "/api/") {
			next.ServeHTTP(w, r) // SPA shell
			return
		}
		principal, sub, ok := s.authenticate(w, r)
		if !ok {
			return
		}
		if !s.csrfOK(r, principal) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-site request rejected"})
			return
		}
		if sub != nil {
			r = r.WithContext(authz.WithSubject(r.Context(), sub))
		}
		next.ServeHTTP(w, r)
	})
}

// authenticate resolves the request principal: bridge token (scoped,
// belongs to a live pi child) or the TOS session the browser presents.
// On success it reports the principal name and — for humans — the Subject.
// Failure has already written the response (401/403).
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (string, *authz.Subject, bool) {
	// 1. bridge token, scoped — carries its owner so handlers resolve the
	// right tenant (authz Phase C)
	if tok := r.Header.Get(bridgeHeader); tok != "" {
		if owner, ok := agent.ValidBridgeToken(tok); ok && bridgeAllowed(r.URL.Path) {
			var sub *authz.Subject
			if owner != "" {
				sub = &authz.Subject{Name: owner, Cookie: ""}
			}
			return authz.BridgePrincipal, sub, true
		}
	}
	// 2. TOS session → Subject (admin, or a user the platform authorized
	// for this app — the control-panel per-user grant)
	if ck := r.Header.Get("Cookie"); ck != "" {
		if sub, err := s.authz.TOS.Identify(ck, r.Header.Get("X-Csrf-Token")); err == nil {
			if !sub.Admin && !s.authz.TOS.AppAccess(ck, r.Header.Get("X-Csrf-Token"), "pagent") {
				writeJSON(w, http.StatusForbidden, map[string]any{
					"error":  "forbidden",
					"reason": "app_not_authorized",
					"user":   sub.Identity(),
				})
				return "", nil, false
			}
			return authz.UserPrincipal, sub, true
		}
	}
	// 3. development identity: only on loopback and only when explicitly
	// enabled via the environment (never set on deployed units).
	if dev := devSubject(r); dev != nil {
		return authz.UserPrincipal, dev, true
	}
	writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	return "", nil, false
}

// devSubject honors PAGENT_DEV_USER for loopback requests (development
// checkouts have no TOS to talk to). Nil when the env is unset or the
// request is not from loopback.
func devSubject(r *http.Request) *authz.Subject {
	name := strings.TrimSpace(os.Getenv(authz.DevUserEnv))
	if name == "" {
		return nil
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return nil
	}
	return &authz.Subject{Name: name, Role: 0, Admin: true}
}

// handleGetAuth reports the identity surface for the UI (no secrets):
// {authenticated:false} when no valid session, else the resolved user.
func (s *Server) handleGetAuth(w http.ResponseWriter, r *http.Request) {
	if ck := r.Header.Get("Cookie"); ck != "" {
		if sub, err := s.authz.TOS.Identify(ck, r.Header.Get("X-Csrf-Token")); err == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"authenticated": true,
				"user":          sub.Identity(),
			})
			return
		}
	}
	if dev := devSubject(r); dev != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": true,
			"user":          dev.Identity(),
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"authenticated": false,
	})
}
