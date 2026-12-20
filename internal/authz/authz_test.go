package authz

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// fakeTOS serves /v2/desktop/init the way the platform does: sessions are
// the TMSESSNAME values in `live`, mapping to (name, role).
func fakeTOS(t *testing.T, live map[string]identity) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/desktop/init", func(w http.ResponseWriter, r *http.Request) {
		ck, err := r.Cookie("TMSESSNAME")
		if err != nil {
			_, _ = w.Write([]byte(`{"is_login":false,"code":false,"msg":"please login"}`))
			return
		}
		id, ok := live[ck.Value]
		if !ok {
			_, _ = w.Write([]byte(`{"is_login":false,"code":false,"msg":"please login"}`))
			return
		}
		_, _ = w.Write([]byte(`{"is_login":true,"code":true,"data":{"tosuser":"` +
			id.name + `","user_role":` + itoa(id.role) + `}}`))
	})
	return httptest.NewServer(mux)
}

type identity struct {
	name string
	role int
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := ""
	for n > 0 {
		digits = string(rune('0'+n%10)) + digits
		n /= 10
	}
	return digits
}

func TestIdentifyAdminSession(t *testing.T) {
	tos := fakeTOS(t, map[string]identity{"sess1": {"qaq", 0}})
	defer tos.Close()
	v := NewTOSValidator()
	v.Base = func() string { return tos.URL }

	sub, err := v.Identify("TMSESSNAME=sess1; X-Csrf-Token=ct", "ct")
	if err != nil {
		t.Fatalf("identify: %v", err)
	}
	if !sub.Admin || sub.Name != "qaq" || sub.Role != 0 || sub.Cookie == "" {
		t.Errorf("subject = %+v", sub)
	}
	// the request-level CSRF header is optional (browser fetch always sends
	// it; non-browser callers may omit it)
	sub, err = v.Identify("TMSESSNAME=sess1; X-Csrf-Token=ct", "")
	if err != nil {
		t.Fatalf("identify without csrf header: %v", err)
	}
	if !sub.Admin {
		t.Errorf("role 0 must be admin: %+v", sub)
	}
}

func TestIdentifyNormalUserRole(t *testing.T) {
	tos := fakeTOS(t, map[string]identity{"sess2": {"paguser", 2}})
	defer tos.Close()
	v := NewTOSValidator()
	v.Base = func() string { return tos.URL }

	sub, err := v.Identify("TMSESSNAME=sess2; X-Csrf-Token=ct", "ct")
	if err != nil {
		t.Fatalf("identify: %v", err)
	}
	if sub.Admin || sub.Name != "paguser" || sub.Role != 2 {
		t.Errorf("subject = %+v", sub)
	}
}

func TestIdentifyChannelContract(t *testing.T) {
	tos := fakeTOS(t, map[string]identity{"sess1": {"qaq", 0}})
	defer tos.Close()
	v := NewTOSValidator()
	v.Base = func() string { return tos.URL }

	// §8.10: both cookies mandatory in the passthrough header
	if _, err := v.Identify("TMSESSNAME=sess1", ""); err == nil {
		t.Error("missing X-Csrf-Token cookie accepted")
	}
	if _, err := v.Identify("X-Csrf-Token=ct", ""); err == nil {
		t.Error("missing TMSESSNAME accepted")
	}
	if _, err := v.Identify("", ""); err == nil {
		t.Error("empty header accepted")
	}
	// request-level csrf header must equal the cookie value
	if _, err := v.Identify("TMSESSNAME=sess1; X-Csrf-Token=ct", "wrong"); err == nil {
		t.Error("csrf mismatch accepted")
	}
}

func TestIdentifyFailClosed(t *testing.T) {
	tos := fakeTOS(t, map[string]identity{"sess1": {"qaq", 0}})
	defer tos.Close()
	v := NewTOSValidator()
	v.Base = func() string { return tos.URL }

	if _, err := v.Identify("TMSESSNAME=ghost; X-Csrf-Token=ct", ""); err == nil {
		t.Error("unknown session accepted")
	}
	// TOS unreachable = rejection (no fallback, ever)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	down.Close()
	v2 := NewTOSValidator()
	v2.Base = func() string { return down.URL }
	if _, err := v2.Identify("TMSESSNAME=sess1; X-Csrf-Token=ct", ""); err == nil {
		t.Error("unreachable TOS accepted")
	}
	// no base configured = rejection
	v3 := NewTOSValidator()
	if _, err := v3.Identify("TMSESSNAME=sess1; X-Csrf-Token=ct", ""); err == nil {
		t.Error("unset base accepted")
	}
}

func TestIdentifyCache(t *testing.T) {
	live := map[string]identity{"sess1": {"qaq", 0}}
	tos := fakeTOS(t, live)
	defer tos.Close()
	v := NewTOSValidator()
	v.Base = func() string { return tos.URL }

	if _, err := v.Identify("TMSESSNAME=sess1; X-Csrf-Token=ct", ""); err != nil {
		t.Fatal(err)
	}
	// session revoked server-side: the positive cache still serves it
	delete(live, "sess1")
	if _, err := v.Identify("TMSESSNAME=sess1; X-Csrf-Token=ct", ""); err != nil {
		t.Fatalf("cached subject lost: %v", err)
	}
	// a different header bypasses the cache and must fail
	if _, err := v.Identify("TMSESSNAME=sess1; X-Csrf-Token=ct2", ""); err == nil {
		t.Error("revoked session accepted via cache-miss")
	}
}

func TestSameHostPortTolerance(t *testing.T) {
	cases := []struct{ origin, host string; want bool }{
		{"http://nas:8181", "nas:8181", true},      // exact
		{"http://nas:8181", "nas", true},           // proxy stripped the port
		{"http://nas", "nas:8181", true},           // origin without port
		{"https://nas", "nas:8181", true},          // scheme ignored (proxy offload)
		{"http://evil:8181", "nas:8181", false},    // different hostname
		{"http://nas:9999", "nas:8181", false},     // both ports, different
		{"http://nas.evil.com", "nas", false},      // suffix match must not pass
	}
	for _, tc := range cases {
		if got := SameHost(tc.origin, tc.host); got != tc.want {
			t.Errorf("SameHost(%q, %q) = %v, want %v", tc.origin, tc.host, got, tc.want)
		}
	}
}

func TestSanitizeName(t *testing.T) {
	if SanitizeName("qaq") != "qaq" {
		t.Error("plain name changed")
	}
	// the traversal run collapses to a single placeholder — no separator survives
	if got := SanitizeName("../etc"); got != "_etc" {
		t.Errorf("path traversal kept: %q", got)
	}
}
