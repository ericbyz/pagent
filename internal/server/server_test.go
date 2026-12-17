package server

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ericbyz/pagent/internal/config"
)

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	assets := fstest.MapFS{
		"index.html":    &fstest.MapFile{Data: []byte("<html>pagent shell</html>")},
		"assets/app.js": &fstest.MapFile{Data: []byte("console.log('app')")},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(config.Config{Port: 0}, logger, assets, nil, nil)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts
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

func TestChatInputBeforeModelSetup(t *testing.T) {
	ts := newTestServer(t)
	for input, want := range map[string]string{
		`{"message":"  \t\n　"}`: "missing message",
		`{"message":"你好"}`:      "no chat model configured",
	} {
		resp, err := http.Post(ts.URL+"/api/chat/prompt", "application/json", strings.NewReader(input))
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
	resp, body := get(t, ts.URL+"/api/nope")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q, want JSON", ct)
	}
	if want := "{\"error\":\"not found\"}\n"; body != want {
		t.Errorf("body = %q, want %q", body, want)
	}
}

func TestBridgePolicyEndpoint(t *testing.T) {
	ts := newTestServer(t)

	post := func(t *testing.T, body string) (*http.Response, string) {
		t.Helper()
		resp, err := http.Post(ts.URL+"/api/bridge/policy", "application/json", strings.NewReader(body))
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

	for _, tc := range []struct{ tool, want string }{
		{"read", `{"decision":"allow"`},
		{"bash", `{"decision":"deny"`},
		{"grep", `{"decision":"deny"`},
	} {
		resp, err := http.Post(ts.URL+"/api/bridge/policy", "application/json",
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
