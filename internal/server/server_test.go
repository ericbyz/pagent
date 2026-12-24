package server

import (
	"io"
	"log/slog"
	"path/filepath"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/config"
)

// The identity fixtures (authz Phase C): a fake TOS plus the session
// cookies a logged-in administrator would carry. testTOSCookie() is the
// credential string tests inject the same way the real browser does.
const (
	testAdminSession = "sess-admin" // TMSESSNAME the fake TOS accepts as admin
	testUserSession  = "sess-user"  // TMSESSNAME accepted as a normal user
	testTOSCSRF      = "csrf-test"
)

func testTOSCookie() string {
	return "TMSESSNAME=" + testAdminSession + "; X-Csrf-Token=" + testTOSCSRF
}

func testUserTOSCookie() string {
	return "TMSESSNAME=" + testUserSession + "; X-Csrf-Token=" + testTOSCSRF
}

// newUserClient returns a client authenticated as the authorized normal
// user (paguser, role 2) — the role the per-user tenant tests exercise.
// authedClient is a tiny wrapper giving tests Get/Post/Put with the
// identity/CSRF headers already injected by the transport.
type authedClient struct {
	client *http.Client
	base   string
	t      *testing.T
}

func (a *authedClient) Get(path string) *http.Response {
	a.t.Helper()
	resp, err := a.client.Get(a.base + path)
	if err != nil {
		a.t.Fatalf("GET %s: %v", path, err)
	}
	return resp
}

func (a *authedClient) Post(path, body string) *http.Response {
	a.t.Helper()
	resp, err := a.client.Post(a.base+path, "application/json", strings.NewReader(body))
	if err != nil {
		a.t.Fatalf("POST %s: %v", path, err)
	}
	return resp
}

func (a *authedClient) Put(path, body string) *http.Response {
	a.t.Helper()
	req, err := http.NewRequest(http.MethodPut, a.base+path, strings.NewReader(body))
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		a.t.Fatalf("PUT %s: %v", path, err)
	}
	return resp
}

// newUserClient returns a client authenticated as the authorized normal
// user (paguser, role 2) — the role the per-user tenant tests exercise.
func newUserClient(t *testing.T, ts *httptest.Server) *authedClient {
	t.Helper()
	c := &http.Client{Transport: authedTransport{inner: http.DefaultTransport, cookie: testUserTOSCookie()}}
	return &authedClient{client: c, base: ts.URL, t: t}
}

// newAuthedClient returns a client authenticated as the fake TOS admin.
func newAuthedClient(t *testing.T, ts *httptest.Server, cookie string) *authedClient {
	t.Helper()
	c := &http.Client{Transport: authedTransport{inner: http.DefaultTransport, cookie: cookie}}
	return &authedClient{client: c, base: ts.URL, t: t}
}

// fakeTOS speaks enough of the TOS web API for the fixtures: identity from
// the session cookie (administrator "qaq") plus one whitelisted GET. The
// folders argument is the raw /v2/folder/list body.
func fakeTOS(t *testing.T, folders string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	authed := func(w http.ResponseWriter, r *http.Request) bool {
		ck, err := r.Cookie("TMSESSNAME")
		if err != nil || (ck.Value != testAdminSession && ck.Value != testUserSession) {
			_, _ = w.Write([]byte(`{"is_login":false,"code":false,"msg":"please login"}`))
			return false
		}
		return true
	}
	mux.HandleFunc("/v2/desktop/init", func(w http.ResponseWriter, r *http.Request) {
		ck, err := r.Cookie("TMSESSNAME")
		if err != nil {
			_, _ = w.Write([]byte(`{"is_login":false,"code":false,"msg":"please login"}`))
			return
		}
		switch ck.Value {
		case testAdminSession:
			_, _ = w.Write([]byte(`{"is_login":true,"code":true,"data":{"tosuser":"qaq","user_role":0}}`))
		case testUserSession:
			_, _ = w.Write([]byte(`{"is_login":true,"code":true,"data":{"tosuser":"paguser","user_role":2}}`))
		default:
			_, _ = w.Write([]byte(`{"is_login":false,"code":false,"msg":"please login"}`))
		}
	})
	mux.HandleFunc("/v2/login/state", func(w http.ResponseWriter, r *http.Request) {
		if !authed(w, r) {
			return
		}
		_, _ = w.Write([]byte(`{"is_login":true,"code":true,"data":true}`))
	})
	mux.HandleFunc("/v2/app/check_access/pagent", func(w http.ResponseWriter, r *http.Request) {
		if !authed(w, r) {
			return
		}
		_, _ = w.Write([]byte(`{"is_login":true,"code":true,"data":true}`))
	})
	mux.HandleFunc("/v2/folder/list", func(w http.ResponseWriter, r *http.Request) {
		if !authed(w, r) {
			return
		}
		_, _ = w.Write([]byte(folders))
	})
	return httptest.NewServer(mux)
}

// testDir is a TempDir whose cleanup tolerates Windows async sqlite file
// release (modernc keeps the main db locked for a while after Close; the
// retry loop below outwaits it instead of failing the test).
func testDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pagent-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 50; i++ {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return dir
}

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	ts, _ := newAuthedTestServer(t)
	return ts
}

// newAuthedTestServer builds a server whose default client authenticates as
// the fake TOS's administrator (session cookies + CSRF header), the same
// way the real browser does. The raw *Server is returned for tests that
// wire extra state.
func newAuthedTestServer(t *testing.T) (*httptest.Server, *Server) {
	t.Helper()
	assets := fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte("<html>pagent shell</html>")},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('app')")},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Config{Port: 0, DataDir: testDir(t), ModelPath: filepath.Join(testDir(t), "models.cfg.json")}
	cfg.TOSBaseURL = fakeTOS(t, `{"is_login":true,"code":true,"data":[]}`).URL
	srv := New(cfg, logger, assets)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(srv.CloseTenants)

	ts.Client().Transport = authedTransport{inner: ts.Client().Transport, cookie: testTOSCookie()}
	return ts, srv
}

// authedTransport injects the TOS session cookies (or a bridge token) and
// the CSRF custom header; the request-level X-Csrf-Token is derived from
// the cookies (the platform channel contract). csrfless drops the client
// header to assert the 403 path.
type authedTransport struct {
	inner    http.RoundTripper
	cookie   string // full TOS cookie header, e.g. testTOSCookie()
	bridge   string
	csrfless bool
}

func (a authedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req2 := req.Clone(req.Context())
	if a.cookie != "" {
		if prev := req2.Header.Get("Cookie"); prev != "" {
			req2.Header.Set("Cookie", prev+"; "+a.cookie)
		} else {
			req2.Header.Set("Cookie", a.cookie)
		}
		if !strings.HasPrefix(req2.URL.Path, "/api/bridge/") && req2.Header.Get("X-Csrf-Token") == "" {
			for _, part := range strings.Split(a.cookie, "; ") {
				if strings.HasPrefix(part, "X-Csrf-Token=") {
					req2.Header.Set("X-Csrf-Token", strings.TrimPrefix(part, "X-Csrf-Token="))
					break
				}
			}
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
	token, release := agent.NewBridgeToken("qaq")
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

	info, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/bridge/info", nil)
	info.Header.Set(bridgeHeader, token)
	result, err := http.DefaultClient.Do(info)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(result.Body)
	result.Body.Close()
	if err != nil || result.StatusCode != 200 || !strings.Contains(string(body), "\"version\"") || strings.Contains(string(body), "workdir") {
		t.Fatalf("unexpected bridge info: %d %s %v", result.StatusCode, body, err)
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
	ts := newTestServer(t)
	c := &http.Client{Transport: authedTransport{inner: http.DefaultTransport, cookie: testTOSCookie(), csrfless: true}}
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
		inner: http.DefaultTransport, cookie: testTOSCookie(),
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
	cfg := config.Config{
		Port:         0,
		PolicyPreset: "read-only",
		PolicyDeny:   []string{"grep"},
	}
	cfg.TOSBaseURL = fakeTOS(t, `{"is_login":true,"code":true,"data":[]}`).URL
	srv := New(cfg, logger, assets)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(srv.CloseTenants)
	ts.Client().Transport = authedTransport{inner: ts.Client().Transport, cookie: testTOSCookie()}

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
