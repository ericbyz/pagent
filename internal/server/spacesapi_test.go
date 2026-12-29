package server

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/db"
	"github.com/ericbyz/pagent/internal/embedcfg"
	"github.com/ericbyz/pagent/internal/search"
)

// wireSpaces builds an authed server with a real indexer whose embedding
// config points at the stub endpoint, plus the V2 space store. Returns
// the shared database path for direct fixture writes.
func wireSpaces(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	ts, s := newAuthedTestServer(t)
	dir, err := os.MkdirTemp("", "pagent-spaces")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for i := 0; i < 10; i++ {
			if os.RemoveAll(dir) == nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	path := filepath.Join(dir, "search.db")
	if err := db.Migrate(path); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	cfgPath := filepath.Join(dir, "embed.cfg.json")
	srv := stubEmbeddings(t, 8)
	cfg := embedcfg.Config{BaseURL: srv.URL, Model: "bge-small-zh-v1.5"}
	if err := embedcfg.Save(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}
	ix := search.New(path, cfgPath, filepath.Join(dir, "library.json"), nil)
	// materialize the legacy tables (chunks/files/file_models) like a
	// device database has them
	if st, err := search.Open(path); err != nil {
		t.Fatal(err)
	} else {
		st.Close()
	}
	ss, err := search.OpenSpaces(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	ix.SetSpaces(ss)
	s.SetSearch(ix)
	return ts, path
}

func newReq(method, url string) *http.Request {
	req, _ := http.NewRequest(method, url, nil)
	return req
}

// Q-2: spaces routes answer 401 without credentials.
func TestSpacesRequireAuth(t *testing.T) {
	ts := newTestServer(t)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/api/search/spaces"},
		{"POST", "/api/search/spaces"},
		{"POST", "/api/search/spaces/x/build"},
		{"POST", "/api/search/spaces/x/activate"},
		{"DELETE", "/api/search/spaces/x"},
	} {
		req, _ := http.NewRequest(tc.method, ts.URL+tc.path, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req) // unauthenticated on purpose
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s: status %d, want 401", tc.method, tc.path, resp.StatusCode)
		}
	}
}

func TestSpacesAdminOnly(t *testing.T) {
	ts, _ := wireSpaces(t)
	user := newUserClient(t, ts)
	for _, route := range []struct{ method, path string }{
		{"GET", ""}, {"POST", ""}, {"POST", "/x/build"}, {"POST", "/x/activate"}, {"DELETE", "/x"},
	} {
		resp, err := user.client.Do(newReq(route.method, ts.URL+"/api/search/spaces"+route.path))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s: got %d", route.method, route.path, resp.StatusCode)
		}
	}
}

func TestTenantInheritsCurrentEmbedConfig(t *testing.T) {
	ts, s := newAuthedTestServer(t)
	save := func(body string) {
		t.Helper()
		req, _ := http.NewRequest("PUT", ts.URL+"/api/embed", strings.NewReader(body))
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("save: %d", resp.StatusCode)
		}
	}
	first := s.TenantFor("first")
	save(`{"base_url":"http://localhost:8081/v1","model":"test","api_key":"dummy"}`)
	second := s.TenantFor("second")
	for _, tenant := range []*Tenant{first, second} {
		if cfg, ok := tenant.ix.Config(); !ok || cfg.Model != "test" || cfg.APIKey != "dummy" {
			t.Errorf("%s: missing configuration", tenant.name)
		}
	}
	save("{}")
	for _, tenant := range []*Tenant{first, second, s.TenantFor("third")} {
		if _, ok := tenant.ix.Config(); ok {
			t.Errorf("%s: unexpected configuration after reset", tenant.name)
		}
	}
}

func TestSpacesLifecycleAPI(t *testing.T) {
	ts, path := wireSpaces(t)

	// create from the configured embedding model
	resp, err := ts.Client().Post(ts.URL+"/api/search/spaces", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var created search.Space
	json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	if resp.StatusCode != 200 || created.ID == "" || created.Status != search.SpaceBuilding {
		t.Fatalf("create: %d %+v", resp.StatusCode, created)
	}

	// same fingerprint → same space (idempotent)
	resp, err = ts.Client().Post(ts.URL+"/api/search/spaces", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var again search.Space
	json.NewDecoder(resp.Body).Decode(&again)
	resp.Body.Close()
	if again.ID != created.ID {
		t.Fatalf("duplicate create made %s vs %s", again.ID, created.ID)
	}

	// unknown space: build → 409, delete → 404
	resp, err = ts.Client().Post(ts.URL+"/api/search/spaces/nope/build", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("build unknown: %d", resp.StatusCode)
	}
	resp, err = ts.Client().Do(newReq(http.MethodDelete, ts.URL+"/api/search/spaces/nope"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("delete unknown: %d", resp.StatusCode)
	}

	// activate gate: an empty space must be refused with 409
	resp, err = ts.Client().Post(ts.URL+"/api/search/spaces/"+created.ID+"/activate",
		"application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("activate empty: %d", resp.StatusCode)
	}

	// coverage rows written directly (the store's writeSpace field is
	// unexported; the API-level flow is what this test exercises)
	dbh, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	vec := make([]byte, 32)
	if _, err := dbh.Exec(`INSERT INTO chunks(path,mtime,pos,text,vec) VALUES('/d/a.txt',1,0,'hello',?)`, vec); err != nil {
		t.Fatal(err)
	}
	if _, err := dbh.Exec(`INSERT INTO chunk_embeddings(path,mtime,pos,space_id,dimensions,vector,created_at)
		VALUES('/d/a.txt',1,0,?,8,?,1)`, created.ID, vec); err != nil {
		t.Fatal(err)
	}
	if _, err := dbh.Exec(`INSERT INTO files(path,name,kind,size,mtime) VALUES('/d/a.txt','a.txt','document',5,1)`); err != nil {
		t.Fatal(err)
	}
	dbh.Close()

	resp, err = ts.Client().Post(ts.URL+"/api/search/spaces/"+created.ID+"/activate",
		"application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var activated search.Space
	json.NewDecoder(resp.Body).Decode(&activated)
	resp.Body.Close()
	if resp.StatusCode != 200 || !activated.BoundDefault {
		t.Fatalf("activate: %d %+v", resp.StatusCode, activated)
	}

	// the active space refuses deletion
	resp, err = ts.Client().Do(newReq(http.MethodDelete, ts.URL+"/api/search/spaces/"+created.ID))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("delete active: %d", resp.StatusCode)
	}

	// list shows it bound
	resp, err = ts.Client().Get(ts.URL + "/api/search/spaces")
	if err != nil {
		t.Fatal(err)
	}
	var list struct {
		Spaces []search.Space `json:"spaces"`
	}
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list.Spaces) != 1 || !list.Spaces[0].BoundDefault || list.Spaces[0].Chunks != 1 {
		t.Fatalf("list: %+v", list.Spaces)
	}
}
