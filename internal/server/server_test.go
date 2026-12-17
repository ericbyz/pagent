package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/config"
)

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	ts, _ := newAuthedTestServer(t)
	return ts
}

// newAuthedTestServer builds a server whose default client authenticates as
// a logged-in user (web session cookie + CSRF header), the same way the real
// browser does. The raw *Server is returned for tests that wire extra state.
func newAuthedTestServer(t *testing.T) (*httptest.Server, *Server) {
	t.Helper()
	assets := fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte("<html>pagent shell</html>")},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('app')")},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(config.Config{Port: 0}, logger, assets, nil, nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	token, _ := srv.newWebSession()
	ts.Client().Transport = authedTransport{inner: ts.Client().Transport, cookie: token}
	return ts, srv
}

// authedTransport injects session/bridge credentials and the CSRF custom
// header. csrfless disables the header to assert the 403 path.
type authedTransport struct {
	inner    http.RoundTripper
	cookie   string
	bridge   string
	csrfless bool
}

func (a authedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req2 := req.Clone(req.Context())
	if a.cookie != "" {
		session := sessionCookie + "=" + a.cookie
		if prev := req2.Header.Get("Cookie"); prev != "" {
			req2.Header.Set("Cookie", prev+"; "+session)
		} else {
			req2.Header.Set("Cookie", session)
		}
	}
	if a.bridge != "" {
		req2.Header.Set(bridgeHeader, a.bridge)
	}
	switch req2.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		if !a.csrfless {
			req2.Header.Set(clientHeader, "web")
		}
		if req2.Header.Get("Origin") == "" {
			req2.Header.Set("Origin", req2.URL.Scheme+"://"+req2.URL.Host)
		}
	}
	rt := a.inner
	if rt == nil {
		rt = http.DefaultTransport
	}
	return rt.RoundTrip(req2)
}

func get(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	body := make([]byte, 512)
	n, _ := resp.Body.Read(body)
	return resp, string(body[:n])
}

func TestAuthRequired(t *testing.T) {
	ts := newTestServer(t) // plain client: no session, no token
	paths := []struct{ method, path string }{
		{"GET", "/api/chat/sessions"},
		{"GET", "/api/fs/usage?path=/"},
		{"GET", "/api/policy"},
		{"GET", "/api/version"},
		{"POST", "/api/chat/prompt"},
		{"POST", "/api/bridge/policy"},
		{"PUT", "/api/library/roots"},
		{"PUT", "/api/policy"},
	}
	for _, tc := range paths {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", tc.method, tc.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s: status = %d, want 401", tc.method, tc.path, resp.StatusCode)
		}
	}
	// health and the SPA shell stay open
	if resp, _ := get(t, ts.URL+"/api/health"); resp.StatusCode != 200 {
		t.Errorf("health: status = %d, want 200", resp.StatusCode)
	}
	if resp, _ := get(t, ts.URL+"/"); resp.StatusCode != 200 {
		t.Errorf("SPA shell: status = %d, want 200", resp.StatusCode)
	}
}

func TestBridgeTokenScope(t *testing.T) {
	ts := newTestServer(t)
	token, release := agent.NewBridgeToken()
	t.Cleanup(release)

	// token grants the bridge endpoints
	req0, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/bridge/policy",
		strings.NewReader(`{"tool":"read"}`))
	req0.Header.Set("Content-Type", "application/json")
	req0.Header.Set(bridgeHeader, token)
	resp, err := http.DefaultClient.Do(req0)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("bridge/policy with token: status = %d, want 200", resp.StatusCode)
	}

	// token does not grant user endpoints
	for _, path := range []string{"/api/policy", "/api/chat/sessions", "/api/version"} {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+path, nil)
		req.Header.Set(bridgeHeader, token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("GET %s with bridge token: status = %d, want 401", path, resp.StatusCode)
		}
	}

	// a stale token is rejected everywhere
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/fs/usage?path=/", nil)
	req.Header.Set(bridgeHeader, "dead-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("stale token: status = %d, want 401", resp.StatusCode)
	}
}

func TestCSRFRejected(t *testing.T) {
	// authenticated user, but the mutating request lacks the custom header
	// (what a cross-site simple form looks like) → 403
	ts, srv := newAuthedTestServer(t)
	token, _ := srv.newWebSession()
	c := &http.Client{Transport: authedTransport{inner: http.DefaultTransport, cookie: token, csrfless: true}}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/chat/prompt",
		strings.NewReader(`{"message":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", ts.URL) // same-origin, but no client header
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("authed POST without client header: status = %d, want 403", resp.StatusCode)
	}

	// wrong origin → 403
	c2 := &http.Client{Transport: authedTransport{
		inner: http.DefaultTransport, cookie: token,
	}}
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/chat/prompt",
		strings.NewReader(`{"message":"hi"}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set(clientHeader, "web")
	req2.Header.Set("Origin", "https://evil.example")
	resp2, err := c2.Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusForbidden {
		t.Errorf("authed POST with foreign Origin: status = %d, want 403", resp2.StatusCode)
	}
}

func TestChatInputBeforeModelSetup(t *testing.T) {
	ts := newTestServer(t)
	for input, want := range map[string]string{
		`{"message":"  \t\n　"}`: "missing message",
		`{"message":"你好"}`:      "no chat model configured",
	} {
		resp, err := ts.Client().Post(ts.URL+"/api/chat/prompt", "application/json", strings.NewReader(input))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 400 || !strings.Contains(string(body), want) {
			t.Errorf("input %s: got %d %s (%v), want 400 including %q", input, resp.StatusCode, body, err, want)
		}
	}
}

func TestHealth(t *testing.T) {
	ts := newTestServer(t)
	resp, body := get(t, ts.URL+"/api/health")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if want := "{\"status\":\"ok\"}\n"; body != want {
		t.Errorf("body = %q, want %q", body, want)
	}
}

func TestUnknownAPIRouteIsJSON404(t *testing.T) {
	ts := newTestServer(t)
	resp, err := ts.Client().Get(ts.URL + "/api/nope")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q, want JSON", ct)
	}
	if want := "{\"error\":\"not found\"}\n"; string(raw) != want {
		t.Errorf("body = %q, want %q", raw, want)
	}
}

func TestBridgePolicyEndpoint(t *testing.T) {
	ts, _ := newAuthedTestServer(t)

	post := func(t *testing.T, body string) (*http.Response, string) {
		t.Helper()
		resp, err := ts.Client().Post(ts.URL+"/api/bridge/policy", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatalf("POST: %v", err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		return resp, string(raw)
	}

	cases := []struct {
		name   string
		body   string
		status int
		want   string
	}{
		{"read tool allowed", `{"tool":"read","input":{"path":"/Volume1/x"}}`, 200, `{"decision":"allow"}` + "\n"},
		{"bash requires confirmation", `{"tool":"bash","input":{"command":"ls"}}`, 200, `{"decision":"confirm","reason":"preset balanced requires confirmation for this tool"}` + "\n"},
		{"bash mutating command confirmed", `{"tool":"bash","input":{"command":"rm -rf /tmp/x"}}`, 200, `{"decision":"confirm","reason":"preset balanced requires confirmation for this tool"}` + "\n"},
		{"host info is read-only", `{"tool":"pagent_host_info","input":{}}`, 200, `{"decision":"allow"}` + "\n"},
		{"missing tool is 400", `{"input":{}}`, 400, `{"error":"missing tool"}` + "\n"},
		{"bad json is 400", `not json`, 400, `{"error":"invalid JSON body"}` + "\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := post(t, tc.body)
			if resp.StatusCode != tc.status {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.status)
			}
			if body != tc.want {
				t.Errorf("body = %q, want %q", body, tc.want)
			}
		})
	}
}

func TestBridgePolicyRespectsConfiguredPreset(t *testing.T) {
	assets := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("x")}}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(config.Config{
		Port:         0,
		PolicyPreset: "read-only",
		PolicyDeny:   []string{"grep"},
	}, logger, assets, nil, nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	tok, _ := srv.newWebSession()
	ts.Client().Transport = authedTransport{inner: ts.Client().Transport, cookie: tok}

	for _, tc := range []struct{ tool, want string }{
		{"read", `{"decision":"allow"`},
		{"bash", `{"decision":"deny"`},
		{"grep", `{"decision":"deny"`},
	} {
		resp, err := ts.Client().Post(ts.URL+"/api/bridge/policy", "application/json",
			strings.NewReader(`{"tool":"`+tc.tool+`"}`))
		if err != nil {
			t.Fatalf("POST %s: %v", tc.tool, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !strings.HasPrefix(string(raw), tc.want) {
			t.Errorf("tool %s: body = %q, want prefix %q", tc.tool, raw, tc.want)
		}
	}
}

func TestStatic(t *testing.T) {
	ts := newTestServer(t)
	cases := map[string]string{
		"/":              "<html>pagent shell</html>",
		"/index.html":    "<html>pagent shell</html>",
		"/assets/app.js": "console.log('app')",
		"/skills/abc":    "<html>pagent shell</html>", // client-side route
	}
	for path, want := range cases {
		resp, body := get(t, ts.URL+path)
		if resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s: status = %d, want 200", path, resp.StatusCode)
			continue
		}
		if body != want {
			t.Errorf("GET %s: body = %q, want %q", path, body, want)
		}
	}
}
