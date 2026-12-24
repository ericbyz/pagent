package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/embedcfg"
)

// Run after npm run build in bridge. This uses the compiled extension, the
// real policy hook, owner-scoped token, HTTP routes and a disposable workspace.
func TestRegisteredTools(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node not installed")
	}
	bridge := filepath.Join("..", "..", "bridge")
	if _, err := os.Stat(filepath.Join(bridge, "dist", "index.js")); err != nil {
		t.Skip("build the bridge first")
	}
	tos := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ck, err := r.Cookie("TMSESSNAME")
		if err != nil || ck.Value != testUserSession {
			http.Error(w, "invalid TOS session", 401)
			return
		}
		switch r.URL.Path {
		case "/v2/app/list":
			io.WriteString(w, `{"code":true,"data":{"install_list":{"a":{"name":"example"}}}}`)
		case "/v2/storage/list/volume", "/v2/desktop/init":
			io.WriteString(w, `{"code":true,"data":{}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer tos.Close()
	cfg := config.Config{DataDir: testDir(t), TOSBaseURL: tos.URL, PolicyPreset: "balanced"}
	srv := New(cfg, nil, nil)
	t.Cleanup(srv.CloseTenants)
	host := httptest.NewServer(srv.Handler())
	defer host.Close()
	tenant := srv.TenantFor("paguser")
	cookie := testUserTOSCookie()
	tenant.chatCookie.Store(&cookie)
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	if err := tenant.ix.Configure(embedcfg.Config{Model: "test", BaseURL: dead.URL}); err != nil {
		t.Fatal(err)
	}
	token, release := agent.NewBridgeToken("paguser")
	defer release()
	other, done := agent.NewBridgeToken("qaq")
	defer done()
	req, _ := http.NewRequest("POST", host.URL+"/api/tos/get", strings.NewReader(`{"path":"/v2/desktop/init"}`))
	req.Header.Set(bridgeHeader, other)
	req.Header.Set("Cookie", cookie)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatal("another tenant must not borrow this session", res.StatusCode)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", filepath.Join(bridge, "test", "tools.mjs"))
	cmd.Env = append(os.Environ(), "PAGENT_HOST_URL="+host.URL, "PAGENT_ROOT_DIR="+tenant.cfg.WorkDir, "PAGENT_BRIDGE_TOKEN="+token, "PAGENT_INTERACTIVE=1")
	out, err := cmd.CombinedOutput()
	t.Log(string(out))
	if err != nil {
		t.Fatal(err)
	}
}
