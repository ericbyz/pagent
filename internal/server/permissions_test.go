package server

import (
	"io"
	"net/http/httptest"
	"strings"
	"testing"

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
