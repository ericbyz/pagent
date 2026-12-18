package server

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ericbyz/pagent/internal/authz"
	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/policy"
)

func TestPresetSwitchKeepsRules(t *testing.T) {
	s := New(config.Config{DataDir: t.TempDir(), PolicyAllow: []string{"edit"}, PolicyDeny: []string{"bash"}}, nil, nil, nil, nil)
	tok, _ := s.newWebSession()
	update := func(body string, status int) {
		t.Helper()
		req := httptest.NewRequest("PUT", "/api/policy", strings.NewReader(body))
		req.Header.Set("Cookie", sessionCookie+"="+tok)
		req.Header.Set(clientHeader, "web")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("policy %d: %s", w.Code, w.Body.String())
		}
	}
	update(`{"preset":"full"}`, 200)
	e := s.policy.Load()
	if e.Decide("bash", nil).Decision != policy.Deny || e.Decide("write", nil).Decision != policy.Allow || len(e.AllowList()) != 1 {
		t.Fatal("mode switch lost rules")
	}
	update(`{"preset":"balanced","allow":[],"deny":[]}`, 200)
	if s.policy.Load().Decide("bash", nil).Decision != policy.Confirm {
		t.Fatal("explicit reset failed")
	}
	s.cfg.DataDir = t.TempDir() + "/missing"
	update(`{"preset":"full"}`, 500)
	if s.policy.Load().Preset() != policy.Balanced {
		t.Fatal("failed save changed live policy")
	}
}

func TestTOSUsesConfiguredServer(t *testing.T) {
	for _, name := range []string{"first", "second"} {
		tos := fakeTOS(t, `{"code":true,"data":"`+name+`"}`)
		t.Cleanup(tos.Close)
		host, _, _ := newLibraryServer(t, tos.URL)
		resp, err := host.Client().Post(host.URL+"/api/tos/get", "application/json", strings.NewReader(`{"path":"/v2/folder/list"}`))
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || !strings.Contains(string(data), name) {
			t.Fatalf("TOS reply: %s %v", data, err)
		}
	}
}

func TestBridgeAddress(t *testing.T) {
	cfg := config.Config{Port: 18290}
	t.Setenv("PAGENT_HOST_URL", "")
	if cfg.HostURL() != "http://127.0.0.1:18290" {
		t.Fatal(cfg.HostURL())
	}
	t.Setenv("PAGENT_HOST_URL", "http://nas:19000")
	if cfg.HostURL() != "http://nas:19000" {
		t.Fatal(cfg.HostURL())
	}
}

// Policy v2 rules: PUT persists and validates, GET reflects (Q-2).
func TestPolicyRulesRoundTrip(t *testing.T) {
	ts, srv := newAuthedTestServer(t)
	srv.cfg.DataDir = t.TempDir() // keep policy.override.json out of the repo
	rules := []policy.Rule{
		{Tool: "bash", CmdClass: "read", Decision: policy.Allow, Reason: "ro shell"},
		{Tool: "pagent_fs_write", PathPrefix: "/Volume1/public/", Decision: policy.Allow},
	}
	body, _ := json.Marshal(map[string]any{
		"preset": "balanced",
		"rules":  rules,
	})
	req, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/policy", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("put: %d %s", resp.StatusCode, bodyBytes)
	}
	got := srv.policy.Load()
	if len(got.Rules()) != 2 || got.Rules()[0].Reason != "ro shell" {
		t.Fatalf("rules not applied: %+v", got.Rules())
	}
	// engine enforces: read-class bash allowed without confirmation
	if v := got.Decide("bash", map[string]any{"command": "ls /x"}); v.Decision != policy.Allow {
		t.Fatalf("rule not enforced: %+v", v)
	}
	// invalid decision → 400
	bad, _ := json.Marshal(map[string]any{"preset": "balanced", "rules": []policy.Rule{
		{Tool: "x", Decision: "maybe"},
	}})
	req, _ = http.NewRequest(http.MethodPut, ts.URL+"/api/policy", bytes.NewReader(bad))
	req.Header.Set("Content-Type", "application/json")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid rule: %d", resp.StatusCode)
	}
	// relative path prefix → 400
	bad, _ = json.Marshal(map[string]any{"preset": "balanced", "rules": []policy.Rule{
		{Tool: "pagent_fs_write", PathPrefix: "relative/path", Decision: policy.Allow},
	}})
	req, _ = http.NewRequest(http.MethodPut, ts.URL+"/api/policy", bytes.NewReader(bad))
	req.Header.Set("Content-Type", "application/json")
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("relative prefix: %d", resp.StatusCode)
	}
}

// Q-2 + behavior: scoped grants API requires auth, rejects invalid
// shapes (no matcher, relative path), and a recorded grant allows the
// matching tool call through the engine.
func TestGrantsAPI(t *testing.T) {
	// unauthenticated → 401
	plain := newTestServer(t)
	resp, err := http.Get(plain.URL + "/api/policy/grants")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth GET grants: %d", resp.StatusCode)
	}

	ts, srv := newAuthedTestServer(t)
	post := func(body string) int {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/policy/grants", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		r, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	// validation: no matcher → 400; relative path → 400; bad scope → 400
	if code := post(`{}`); code != http.StatusBadRequest {
		t.Fatalf("no matcher: %d", code)
	}
	if code := post(`{"tool":"pagent_fs_write","path_prefix":"rel/x","scope":"session"}`); code != http.StatusBadRequest {
		t.Fatalf("relative path: %d", code)
	}
	if code := post(`{"tool":"pagent_fs_write","scope":"forever"}`); code != http.StatusBadRequest {
		t.Fatalf("bad scope: %d", code)
	}
	if code := post(`{"tool":"bash","cmd_class":"nuke"}`); code != http.StatusBadRequest {
		t.Fatalf("bad cmd_class: %d", code)
	}

	// valid session grant → engine allows the matching call
	if code := post(`{"tool":"pagent_fs_write","path_prefix":"/Volume1/public/","scope":"session"}`); code != http.StatusOK {
		t.Fatalf("valid grant: %d", code)
	}
	e := srv.policy.Load()
	if v := e.Decide("pagent_fs_write", map[string]any{"path": "/Volume1/public/a.txt"}); v.Decision != policy.Allow {
		t.Fatalf("grant not enforced: %+v", v)
	}
	if v := e.Decide("pagent_fs_write", map[string]any{"path": "/Volume1/other/a.txt"}); v.Decision == policy.Allow {
		t.Fatalf("grant leaked outside prefix: %+v", v)
	}

	// list shows it
	resp, err = ts.Client().Get(ts.URL + "/api/policy/grants")
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Grants []authz.Grant `json:"grants"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if len(out.Grants) != 1 || out.Grants[0].PathPrefix != "/Volume1/public/" {
		t.Fatalf("list: %+v", out.Grants)
	}

	// delete clears; engine back to confirm
	req, _ := http.NewRequest(http.MethodDelete, ts.URL+"/api/policy/grants", nil)
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("delete: %d", resp.StatusCode)
	}
	if v := e.Decide("pagent_fs_write", map[string]any{"path": "/Volume1/public/a.txt"}); v.Decision != policy.Confirm {
		t.Fatalf("grant survived clear: %+v", v)
	}
}
