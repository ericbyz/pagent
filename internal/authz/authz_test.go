package authz

import (
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestLocalAdminRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.json")
	a := OpenLocalAdmin(path)
	if a.PasswordSet() {
		t.Fatal("fresh store must have no password")
	}
	if a.Verify("whatever") {
		t.Fatal("verify without password must fail")
	}
	if err := a.SetPassword("hunter22"); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err == nil && runtime.GOOS != "windows" {
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("admin.json mode %v, want 0600", info.Mode().Perm())
		}
	}
	if !a.Verify("hunter22") || a.Verify("hunter23") {
		t.Fatal("verify mismatch")
	}
	// reopen: state is file-backed
	if !OpenLocalAdmin(path).Verify("hunter22") {
		t.Fatal("reopened store lost the password")
	}
}

func TestSessionsLifecycle(t *testing.T) {
	s := NewSessions(50 * time.Millisecond)
	tok, exp := s.New()
	if !s.Valid(tok) || exp.Before(time.Now()) {
		t.Fatalf("fresh token invalid: %v", exp)
	}
	s.Drop(tok)
	if s.Valid(tok) {
		t.Fatal("dropped token still valid")
	}
	time.Sleep(60 * time.Millisecond)
	if s.Valid(tok) {
		t.Fatal("expired token still valid")
	}
	if s.Valid("") {
		t.Fatal("empty token valid")
	}
}

func TestTOSValidatorCachesAndHonorsBase(t *testing.T) {
	v := NewTOSValidator()
	v.Base = func() string {
		return "http://127.0.0.1:1" // nothing listens; validation fails
	}
	if v.Valid("ck=1") {
		t.Fatal("unreachable TOS must not validate")
	}
	v.Base = func() string { return "" }
	if v.Valid("ck=1") {
		t.Fatal("empty base must not validate")
	}
}

func TestCSRFRules(t *testing.T) {
	mk := func(modify func(*http.Request)) *http.Request {
		r, _ := http.NewRequest(http.MethodPost, "http://nas:18260/api/policy", nil)
		r.Host = "nas:18260"
		r.Header.Set("X-Pagent-Client", "web")
		r.Header.Set("Origin", "http://nas:18260")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		if modify != nil {
			modify(r)
		}
		return r
	}
	if !CSRF(mk(nil), UserPrincipal, "X-Pagent-Client") {
		t.Fatal("same-origin POST with client header rejected")
	}
	if CSRF(mk(func(r *http.Request) { r.Header.Del("X-Pagent-Client") }), UserPrincipal, "X-Pagent-Client") {
		t.Fatal("missing client header accepted")
	}
	if CSRF(mk(func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }), UserPrincipal, "X-Pagent-Client") {
		t.Fatal("cross-origin accepted")
	}
	if CSRF(mk(func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }), UserPrincipal, "X-Pagent-Client") {
		t.Fatal("cross-site fetch accepted")
	}
	if !CSRF(mk(nil), BridgePrincipal, "X-Pagent-Client") {
		t.Fatal("bridge principal must skip CSRF")
	}
	if !CSRF(mk(func(r *http.Request) { r.Method = http.MethodGet }), UserPrincipal, "X-Pagent-Client") {
		t.Fatal("GET must skip CSRF")
	}
}

func TestBridgeScope(t *testing.T) {
	for _, ok := range []string{"/api/bridge/policy", "/api/fs/list", "/api/search", "/api/library/media"} {
		if !BridgeAllowed(ok) {
			t.Errorf("%s should be bridge-allowed", ok)
		}
	}
	for _, no := range []string{"/api/auth/login", "/api/models", "/api/search/spaces", "/api/library/roots"} {
		if BridgeAllowed(no) {
			t.Errorf("%s must NOT be bridge-allowed", no)
		}
	}
}

func TestLoginLimiterWindow(t *testing.T) {
	l := NewLoginLimiter()
	for i := 0; i < loginMaxFails; i++ {
		l.Fail("1.2.3.4")
	}
	if l.Allow("1.2.3.4") {
		t.Fatal("limit exceeded but allowed")
	}
	if !l.Allow("5.6.7.8") {
		t.Fatal("other IP blocked")
	}
}
