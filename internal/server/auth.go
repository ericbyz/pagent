package server

// Authentication for the HTTP API (SEC-1/2/3 in docs/review-2026-12-17.md).
//
// The API is reachable from the LAN (open_path), so loopback alone proves
// nothing. Three principals are accepted:
//
//   - bridge: a live pi child presenting its per-spawn token
//     (X-Pagent-Token, registered in internal/agent). Scoped to the
//     endpoints the bridge actually calls.
//   - user via local admin session: a pagent_session cookie issued after
//     POST /api/auth/login against the hashed admin password (optional,
//     stored in DataDir/admin.json).
//   - user via TOS passthrough: the browser's TOS cookies are host-scoped,
//     so a user logged into the TOS web UI carries a valid session here.
//     Validated against TOS /v2/login/state with a short-lived cache.
//
// CSRF: browsers attach cookies regardless of who initiated the request,
// so state-changing user requests must carry a custom header (forcing a
// CORS preflight) and a same-origin Origin/Sec-Fetch-Site. Bridge-token
// requests skip CSRF: the token cannot appear in a cross-site form.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/tosbridge"
)

const (
	sessionCookie = "pagent_session"
	clientHeader  = "X-Pagent-Client" // forces CORS preflight; blocks simple-form CSRF
	bridgeHeader  = "X-Pagent-Token"

	pbkdf2Iterations = 210000 // OWASP 2023 recommendation for PBKDF2-HMAC-SHA256
	sessionTTL       = 7 * 24 * time.Hour
	confirmTimeout   = 2 * time.Minute // unanswered extension UI requests die here
	tosCachePositive = 60 * time.Second
	tosCacheNegative = 15 * time.Second
	tosCacheMax      = 256
	loginMaxFails    = 20 // per IP per window
	loginWindow      = 15 * time.Minute
)

// ---- pbkdf2 (stdlib-only; avoids a new dependency for one call site) ----

func pbkdf2Key(password, salt []byte, iterations, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hashLen := prf.Size()
	numBlocks := (keyLen + hashLen - 1) / hashLen
	var dk [sha256.Size]byte // keyLen is fixed at 32, one block
	if numBlocks != 1 {
		panic("pbkdf2Key: unsupported key length")
	}
	prf.Reset()
	prf.Write(salt)
	prf.Write([]byte{0, 0, 0, 1})
	u := prf.Sum(nil)
	copy(dk[:], u)
	for i := 1; i < iterations; i++ {
		prf.Reset()
		prf.Write(u)
		u = prf.Sum(nil)
		for j := range dk {
			dk[j] ^= u[j]
		}
	}
	return dk[:]
}

// ---- admin password state (DataDir/admin.json) ----

type adminState struct {
	Salt       string `json:"salt"`
	Hash       string `json:"hash"`
	Iterations int    `json:"iterations"`
}

func (s *Server) loadAdmin() adminState {
	data, err := os.ReadFile(s.adminPath)
	if err != nil {
		return adminState{}
	}
	var st adminState
	if json.Unmarshal(data, &st) != nil || st.Hash == "" {
		return adminState{}
	}
	return st
}

func (s *Server) adminPasswordSet() bool { return s.loadAdmin().Hash != "" }

func (s *Server) verifyAdminPassword(password string) bool {
	st := s.loadAdmin()
	if st.Hash == "" {
		return false
	}
	salt, err1 := hex.DecodeString(st.Salt)
	want, err2 := hex.DecodeString(st.Hash)
	if err1 != nil || err2 != nil {
		return false
	}
	iter := st.Iterations
	if iter < 1 {
		iter = pbkdf2Iterations
	}
	got := pbkdf2Key([]byte(password), salt, iter, sha256.Size)
	return subtle.ConstantTimeCompare(got, want) == 1
}

func (s *Server) saveAdminPassword(password string) error {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	st := adminState{
		Salt:       hex.EncodeToString(salt),
		Hash:       hex.EncodeToString(pbkdf2Key([]byte(password), salt, pbkdf2Iterations, sha256.Size)),
		Iterations: pbkdf2Iterations,
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.adminPath + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.adminPath)
}

// ---- web sessions (memory-only: a host restart logs browsers out) ----

func (s *Server) newWebSession() (token string, expiry time.Time) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic("server: crypto/rand unavailable: " + err.Error())
	}
	token = hex.EncodeToString(buf)
	expiry = time.Now().Add(sessionTTL)
	s.sessMu.Lock()
	// lazy purge of expired entries
	now := time.Now()
	for k, exp := range s.webSessions {
		if now.After(exp) {
			delete(s.webSessions, k)
		}
	}
	s.webSessions[token] = expiry
	s.sessMu.Unlock()
	return token, expiry
}

func (s *Server) validWebSession(token string) bool {
	if token == "" {
		return false
	}
	s.sessMu.Lock()
	defer s.sessMu.Unlock()
	exp, ok := s.webSessions[token]
	return ok && time.Now().Before(exp)
}

func (s *Server) dropWebSession(token string) {
	s.sessMu.Lock()
	delete(s.webSessions, token)
	s.sessMu.Unlock()
}

// ---- TOS session validation cache ----

type tosCacheEntry struct {
	ok bool
	at time.Time
}

// tosOK reports whether the request's TOS cookie header is a logged-in
// session on the configured TOS. Results are cached per cookie hash: the
// login/state round trip is a TOS API call and browsers send the header on
// every request.
func (s *Server) tosOK(cookieHeader string) bool {
	if strings.TrimSpace(cookieHeader) == "" {
		return false
	}
	sum := sha256.Sum256([]byte(cookieHeader))
	key := hex.EncodeToString(sum[:])
	now := time.Now()
	s.tosMu.Lock()
	if e, ok := s.tosCache[key]; ok {
		ttl := tosCacheNegative
		if e.ok {
			ttl = tosCachePositive
		}
		if now.Sub(e.at) < ttl {
			s.tosMu.Unlock()
			return e.ok
		}
	}
	s.tosMu.Unlock()

	ok := false
	if c, err := tosbridge.NewCookieClient(s.tosBaseURL(), cookieHeader); err == nil {
		// /v2/login/state is on the read allowlist; any auth failure makes
		// getContext return an error for cookie clients.
		_, err := c.Get("/v2/login/state")
		ok = err == nil
	}

	s.tosMu.Lock()
	if len(s.tosCache) > tosCacheMax {
		s.tosCache = map[string]tosCacheEntry{}
	}
	s.tosCache[key] = tosCacheEntry{ok: ok, at: now}
	s.tosMu.Unlock()
	return ok
}

// ---- bridge token scope ----

// bridgePrefixes are the endpoints a pi child needs. The token grants
// nothing else (auth management, policy edits and model config stay with
// the user).
var bridgePrefixes = []string{
	"/api/bridge/",
	"/api/fs/",
	"/api/search",
	"/api/library/media",
	"/api/library/folders",
	"/api/tos/get",
}

func bridgeAllowed(path string) bool {
	for _, p := range bridgePrefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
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

func (s *Server) authenticate(w http.ResponseWriter, r *http.Request) (string, bool) {
	// 1. bridge token, scoped
	if tok := r.Header.Get(bridgeHeader); tok != "" {
		if agent.ValidBridgeToken(tok) && bridgeAllowed(r.URL.Path) {
			return "bridge", true
		}
	}
	// 2. local admin session
	if c, err := r.Cookie(sessionCookie); err == nil && s.validWebSession(c.Value) {
		return "user", true
	}
	// 3. TOS cookie passthrough
	if ck := r.Header.Get("Cookie"); ck != "" && s.tosOK(ck) {
		return "user", true
	}
	writeJSON(w, http.StatusUnauthorized, map[string]any{
		"error":        "unauthorized",
		"password_set": s.adminPasswordSet(),
	})
	return "", false
}

func (s *Server) csrfOK(r *http.Request, principal string) bool {
	if principal == "bridge" {
		return true
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	// custom header: cross-site simple forms cannot carry it, and it
	// triggers a CORS preflight we never answer
	if r.Header.Get(clientHeader) == "" {
		return false
	}
	if o := r.Header.Get("Origin"); o != "" && !sameHost(o, r.Host) {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "", "same-origin", "none":
	default:
		return false
	}
	return true
}

func sameHost(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Host == host
}

func isLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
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

// ---- login rate limiting ----

type loginFails struct {
	count int
	start time.Time
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (s *Server) loginLimiterAllow(ip string) bool {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	now := time.Now()
	if f, ok := s.loginFails[ip]; ok && now.Sub(f.start) < loginWindow && f.count >= loginMaxFails {
		return false
	}
	return true
}

func (s *Server) loginLimiterFail(ip string) {
	s.loginMu.Lock()
	defer s.loginMu.Unlock()
	now := time.Now()
	f, ok := s.loginFails[ip]
	if !ok || now.Sub(f.start) >= loginWindow {
		s.loginFails[ip] = loginFails{count: 1, start: now}
		return
	}
	f.count++
	s.loginFails[ip] = f
}
