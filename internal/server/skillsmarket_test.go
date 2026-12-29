package server

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/ericbyz/pagent/internal/skills"
)

func TestSkillMarket(t *testing.T) {
	ts, s := newAuthedTestServer(t)
	admin := newAuthedClient(t, ts, testTOSCookie())
	user := newUserClient(t, ts)
	check := func(r *http.Response, code int, out any) {
		t.Helper()
		defer r.Body.Close()
		if r.StatusCode != code {
			t.Fatalf("%s %s: got %d want %d", r.Request.Method, r.Request.URL, r.StatusCode, code)
		}
		if out != nil {
			if err := json.NewDecoder(r.Body).Decode(out); err != nil {
				t.Fatal(err)
			}
		}
	}
	const market = "/api/skills/market"
	resp, err := http.Get(ts.URL + market)
	if err != nil {
		t.Fatal(err)
	}
	check(resp, 401, nil)
	var list []skills.Listing
	check(user.Get(market), 200, &list)
	if len(list) < 3 {
		t.Fatal("missing market items")
	}
	check(user.Post(market+"/"+list[0].Name, "{}"), 403, nil)
	check(admin.Post(market+"/unknown", "{}"), 404, nil)
	check(admin.Get(market+"/unknown"), 404, nil)
	seen := map[string]bool{}
	for _, item := range list {
		if seen[item.Name] || item.Example == "" || len(item.Revision) != 40 || item.License == "" {
			t.Fatal(item.Name)
		}
		seen[item.Name] = true
		path := market + "/" + item.Name
		var files map[string]string
		check(user.Get(path), 200, &files)
		if files["SKILL.md"] == "" || files["LICENSE.txt"] == "" {
			t.Fatal(item.Name)
		}
		var info skills.Info
		check(admin.Post(path, "{}"), 201, &info)
		if info.Name != item.Name || !info.Market || info.Builtin {
			t.Fatal(info)
		}
		check(admin.Post(path, "{}"), 409, nil)
		for f, content := range files {
			data, err := os.ReadFile(filepath.Join(info.Dir, f))
			if err != nil || string(data) != content {
				t.Fatal(item.Name, f, err)
			}
		}
	}
	var mine, other []skills.Info
	check(admin.Get("/api/skills"), 200, &mine)
	check(user.Get("/api/skills"), 200, &other)
	if len(mine) != len(list) || len(other) != 0 {
		t.Fatalf("tenant isolation: %d / %d", len(mine), len(other))
	}
	for _, skill := range mine {
		if !skill.Market || !seen[skill.Name] {
			t.Fatal(skill)
		}
		req, _ := http.NewRequest("DELETE", ts.URL+"/api/skills/"+skill.Name, nil)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		check(resp, 200, nil)
	}
	dir := filepath.Join(s.TenantFor("qaq").cfg.InstalledSkillsDir, list[0].Name)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "SKILL.md")
	if err := os.WriteFile(file, []byte("custom"), 0600); err != nil {
		t.Fatal(err)
	}
	check(admin.Post(market+"/"+list[0].Name, "{}"), 409, nil)
	if data, _ := os.ReadFile(file); string(data) != "custom" {
		t.Fatal("local skill overwritten")
	}
}
