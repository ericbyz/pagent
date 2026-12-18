package server

// HTTP transport for authentication (SEC-1/2/3 in docs/review-2026-12-17.md).
//
// All logic lives in internal/authz (the independent permission layer);
// this file is the thin adapter: wire constants, the authWrap middleware,
// cookie writing and the auth endpoints. See docs/architecture.md
// 「权限层目标形态」— later phases move the tool policy and file fence
// behind the same Decision interface.

import (
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/authz"
)

const (
	sessionCookie = "pagent_session"
	clientHeader  = "X-Pagent-Client" // forces CORS preflight; blocks simple-form CSRF
	bridgeHeader  = "X-Pagent-Token"

	confirmTimeout = 2 * time.Minute // unanswered extension UI requests die here
)

// ---- thin delegations onto the authz service (method shapes kept so the
// rest of the server package and the tests are untouched) ----

func (s *Server) adminPasswordSet() bool { return s.authz.Admin.PasswordSet() }

func (s *Server) verifyAdminPassword(password string) bool {
	return s.authz.Admin.Verify(password)
}

func (s *Server) saveAdminPassword(password string) error {
	return s.authz.Admin.SetPassword(password)
}

func (s *Server) newWebSession() (token string, expiry time.Time) {
	return s.authz.Sessions.New()
}

func (s *Server) validWebSession(token string) bool {
	return s.authz.Sessions.Valid(token)
}

func (s *Server) dropWebSession(token string) {
	s.authz.Sessions.Drop(token)
}

func (s *Server) tosOK(cookieHeader string) bool {
	return s.authz.TOS.Valid(cookieHeader)
}

func bridgeAllowed(path string) bool {
	return authz.BridgeAllowed(path)
}

func (s *Server) csrfOK(r *http.Request, principal string) bool {
	return authz.CSRF(r, principal, clientHeader)
}

func sameHost(origin, host string) bool {
	return authz.SameHost(origin, host)
}

func (s *Server) loginLimiterAllow(ip string) bool {
	return s.authz.Limiter.Allow(ip)
}

func (s *Server) loginLimiterFail(ip string) {
	s.authz.Limiter.Fail(ip)
}

// ---- middleware ----

// authWrap enforces authentication and CSRF for /api/*. /api/health and
// the SPA shell stay open.
func (s *Server) authWrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p == "/api/health" || p == "/api/auth" || p == "/api/auth/login" ||
			p == "/api/auth/password" || p == "/api/auth/logout" {
			next.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(p, "/api/") {
			next.ServeHTTP(w, r) // SPA shell
			return
		}
		principal, ok := s.authenticate(w, r)
		if !ok {
			return
		}
		if !s.csrfOK(r, principal) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "cross-site request rejected"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// authenticate resolves the request principal: bridge token (scoped),
// local admin session, or TOS cookie passthrough. Failure renders the
// 401 body (transport concern, kept here).
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (string, bool) {
	// 1. bridge token, scoped
	if tok := r.Header.Get(bridgeHeader); tok != "" {
		if agent.ValidBridgeToken(tok) && bridgeAllowed(r.URL.Path) {
			return authz.BridgePrincipal, true
		}
	}
	// 2. local admin session
	if c, err := r.Cookie(sessionCookie); err == nil && s.validWebSession(c.Value) {
		return authz.UserPrincipal, true
	}
	// 3. TOS cookie passthrough
	if ck := r.Header.Get("Cookie"); ck != "" && s.tosOK(ck) {
		return authz.UserPrincipal, true
	}
	writeJSON(w, http.StatusUnauthorized, map[string]any{
		"error":        "unauthorized",
		"password_set": s.adminPasswordSet(),
	})
	return "", false
}

func isLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ---- endpoints ----

// handleGetAuth reports the login surface for the UI (no secrets).
func (s *Server) handleGetAuth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"password_set": s.adminPasswordSet(),
		"tos_enabled":  s.loadTOS().Valid(),
	})
}

// handleAuthLogin exchanges the admin password for a session cookie.
func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if !s.loginLimiterAllow(clientIP(r)) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "尝试过于频繁，请稍后再试"})
		return
	}
	if !s.verifyAdminPassword(in.Password) {
		s.loginLimiterFail(clientIP(r))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "密码不正确"})
		return
	}
	token, expiry := s.newWebSession()
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookie,
		Value:    token,
		Path:     "/",
		Expires:  expiry,
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		// No Secure flag: the UI is served over plain HTTP on the LAN.
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		s.dropWebSession(c.Value)
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleAuthPassword sets or changes the admin password. Allowed when
// already authenticated (middleware passed), or as bootstrap: no password
// configured yet and the request is either from loopback or carries a
// valid TOS session (same rule as normal access, minus the fallback).
func (s *Server) handleAuthPassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if l := len(in.Password); l < 6 || l > 128 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "密码长度需为 6–128 个字符"})
		return
	}
	authenticated := false
	if c, err := r.Cookie(sessionCookie); err == nil && s.validWebSession(c.Value) {
		authenticated = true
	} else if ck := r.Header.Get("Cookie"); ck != "" && s.tosOK(ck) {
		authenticated = true
	}
	if !authenticated {
		if s.adminPasswordSet() || !(isLoopback(r) || s.tosOK(r.Header.Get("Cookie"))) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		// bootstrap: first password, from loopback or a valid TOS session
	}
	if err := s.saveAdminPassword(in.Password); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
