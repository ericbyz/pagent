package server

// Tenant isolation + role semantics through the real handler tree
// (authz Phase C / F-17): each TOS user sees only their own state, the
// normal authorized user can work but not manage, and no identity means
// nothing is reachable.

import (
	"encoding/json"
	"io"
	"net/http"
	"testing"
)

func TestTenantAutomationIsolation(t *testing.T) {
	ts, _ := newAuthedTestServer(t)
	admin := newAuthedClient(t, ts, testTOSCookie())
	user := newUserClient(t, ts)

	// each user registers one automation with a distinct name
	create := func(c *authedClient, name string) {
		t.Helper()
		resp := c.Post("/api/automations", `{"tasks":[{"name":"`+name+`","interval_m":60,"prompt":"hi-`+name+`","enabled":true}]}`)
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("create %s: %d %s", name, resp.StatusCode, b)
		}
	}
	create(admin, "from-admin")
	create(user, "from-user")

	// each side lists exactly its own task
	assertOne := func(c *authedClient, name string) {
		t.Helper()
		resp := c.Get("/api/automations")
		defer resp.Body.Close()
		var tasks []struct{ Name string }
		if err := json.NewDecoder(resp.Body).Decode(&tasks); err != nil {
			t.Fatal(err)
		}
		if len(tasks) != 1 || tasks[0].Name != name {
			t.Fatalf("automations for %s: %+v, want only %s", name, tasks, name)
		}
	}
	assertOne(admin, "from-admin")
	assertOne(user, "from-user")
}

func TestNormalUserCanWorkButNotManage(t *testing.T) {
	ts, _ := newAuthedTestServer(t)
	user := newUserClient(t, ts)
	admin := newAuthedClient(t, ts, testTOSCookie())

	expect := func(label string, resp *http.Response, want int) {
		t.Helper()
		defer resp.Body.Close()
		if resp.StatusCode != want {
			b, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s: %d %s, want %d", label, resp.StatusCode, b, want)
		}
	}

	// the admin seeds one provider the normal user must not touch
	expect("admin seeds provider", admin.Put("/api/models",
		`{"providers":[{"name":"DeepSeek","base_url":"https://api.deepseek.com/v1","api":"openai-completions","model":"deepseek-chat"}],"active":0}`), 200)

	// work: own policy + own ui prefs + reading the model list
	expect("user PUT policy", user.Put("/api/policy", `{"preset":"read-only"}`), 200)

	expect("user PUT ui-prefs", user.Put("/api/ui-prefs", `{"locale":"en"}`), 200)

	expect("user GET models", user.Get("/api/models"), 200)

	// manage: admin-only writes refuse the normal user. Adding their own
	// provider alongside the admin's is fine; removing the admin's is not.
	expect("user adds own provider", user.Put("/api/models",
		`{"providers":[
			{"name":"DeepSeek","base_url":"https://api.deepseek.com/v1","api":"openai-completions","model":"deepseek-chat"},
			{"name":"Mine","base_url":"https://api.mine.com/v1","api":"openai-completions","model":"gpt-x"}],
		 "active":0}`), 200)
	expect("user deletes admin provider", user.Put("/api/models",
		`{"providers":[{"name":"Mine","base_url":"https://api.mine.com/v1","api":"openai-completions","model":"gpt-x"}],"active":0}`), 403)
	expect("user PUT embed", user.Put("/api/embed", `{"base_url":"http://x/v1","model":"m"}`), 403)
	expect("user install skill", user.Post("/api/skills", `{}`), 403)
}

func TestUnauthenticatedGetsNothing(t *testing.T) {
	ts := newTestServer(t)
	for _, path := range []string{
		"/api/chat/sessions", "/api/automations", "/api/policy",
		"/api/models", "/api/library", "/api/ai/capabilities",
	} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("GET %s unauthenticated: %d, want 401", path, resp.StatusCode)
		}
	}
}
