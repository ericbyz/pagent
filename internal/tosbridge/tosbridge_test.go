package tosbridge

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCookieClientForwardsAndRejects(t *testing.T) {
	var seen string
	var seenCsrf string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Cookie")
		seenCsrf = r.Header.Get("X-Csrf-Token")
		_, _ = w.Write([]byte(`{"code":true,"data":{"terai":{}}}`))
	}))
	defer srv.Close()

	c, err := NewCookieClient(srv.URL, "TMSESSNAME=s1; X-Csrf-Token=tok9; other=x")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := c.Get("/v2/app/list")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(raw) == "" || seenCsrf != "tok9" {
		t.Errorf("csrf not forwarded: %q", seenCsrf)
	}
	// the forwarded header must carry the same pairs (order is map-random)
	want := map[string]string{"TMSESSNAME": "s1", "X-Csrf-Token": "tok9", "other": "x"}
	got := map[string]string{}
	for _, part := range strings.Split(seen, "; ") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) == 2 {
			got[kv[0]] = kv[1]
		}
	}
	if len(got) != len(want) {
		t.Errorf("cookie header mutated: %q", seen)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("cookie %s = %q, want %q (header %q)", k, got[k], v, seen)
		}
	}

	// empty header is a construction error (fail closed)
	if _, err := NewCookieClient(srv.URL, ""); err == nil {
		t.Error("empty cookie header accepted")
	}
	// non-/v2 paths are rejected
	if _, err := c.Get("/etc/passwd"); err == nil {
		t.Error("non-/v2 path accepted")
	}
}

func TestGetRejectsTOSFailures(t *testing.T) {
	for _, reply := range []string{`{"code":false,"msg":"denied"}`, `{"is_login": false}`, "<html>login</html>"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(reply)) }))
		c, err := NewCookieClient(srv.URL, "sid=test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Get("/v2/app/list"); err == nil {
			t.Errorf("accepted %s", reply)
		}
		srv.Close()
	}
}
