package server

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPortalAccess(t *testing.T) {
	_, srv := newAuthedTestServer(t)
	for _, tc := range []struct {
		name, fields, access string
		status               int
		want                 string
	}{
		{"no role", "", "false", 403, "app_not_authorized"},
		{"member", `,"role":"users"`, "true", 200, `"admin":false`},
		{"root group", `,"role":"root"`, "false", 200, `"admin":true`},
		{"admin", `,"user_role":0`, "false", 200, `"admin":true`},
		{"no grant", `,"user_role":2`, "false", 403, "app_not_authorized"},
		{"invalid grant response", `,"user_role":2`, "null", 503, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tos := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-Csrf-Token") != testTOSCSRF {
					t.Error("missing csrf")
				}
				switch r.URL.Path {
				case "/v2/desktop/init":
					w.Write([]byte(`{"is_login":true,"code":true,"data":{"tosuser":"member"` + tc.fields + `}}`))
				case "/v2/app/check_access/pagent":
					w.Write([]byte(`{"is_login":true,"code":true,"data":` + tc.access + `}`))
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer tos.Close()
			srv.authz.TOS.Base = func() string { return tos.URL }
			for _, prefix := range []string{"", "/pagent", "/v2/proxy/pagent"} {
				for _, path := range []string{"/api/auth", "/api/version"} {
					req := httptest.NewRequest("GET", prefix+path, nil)
					req.Header.Set("Cookie", testUserTOSCookie())
					req.Header.Set("X-Csrf-Token", testTOSCSRF)
					w := httptest.NewRecorder()
					srv.Handler().ServeHTTP(w, req)
					if w.Code != tc.status || (path == "/api/auth" && !strings.Contains(w.Body.String(), tc.want)) {
						t.Errorf("%s%s: %d %s", prefix, path, w.Code, w.Body)
					}
				}
			}
		})
	}
}

func TestPortalSessionsAndStream(t *testing.T) {
	ts, _ := newAuthedTestServer(t)
	for _, cookie := range []string{testTOSCookie(), testUserTOSCookie()} {
		client := &http.Client{Transport: authedTransport{inner: http.DefaultTransport, cookie: cookie}, Timeout: 3 * time.Second}
		for _, prefix := range []string{"", "/pagent", "/v2/proxy/pagent"} {
			for _, path := range []string{"/api/chat/sessions", "/api/chat/events"} {
				resp, err := client.Get(ts.URL + prefix + path)
				if err != nil {
					t.Fatal(err)
				}
				if resp.StatusCode != http.StatusOK {
					resp.Body.Close()
					t.Fatalf("%s%s: %d", prefix, path, resp.StatusCode)
				}
				if strings.HasSuffix(path, "events") {
					line, err := bufio.NewReader(resp.Body).ReadString('\n')
					if err != nil || line != "event: ready\n" || resp.Header.Get("Content-Type") != "text/event-stream" {
						t.Errorf("%s: %s %v", prefix, line, err)
					}
				}
				resp.Body.Close()
			}
		}
	}
}
