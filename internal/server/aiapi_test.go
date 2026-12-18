package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/ai"
	"github.com/ericbyz/pagent/internal/db"
	"github.com/ericbyz/pagent/internal/embedcfg"
	modelreg "github.com/ericbyz/pagent/internal/model"
)

// stubEmbeddings serves a minimal OpenAI-compatible embeddings endpoint.
func stubEmbeddings(t *testing.T, dim int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string   `json:"model"`
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", 400)
			return
		}
		vec := make([]float64, dim)
		for i := range vec {
			vec[i] = 0.1
		}
		data := make([]map[string]any, len(req.Input))
		for i := range data {
			data[i] = map[string]any{"index": i, "embedding": vec}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"model": req.Model, "data": data})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// wireAI migrates a temp database, opens the registry, syncs the given
// embedding config and installs the manager on the test server.
func wireAI(t *testing.T, s *Server, cfg embedcfg.Config) *ai.Manager {
	t.Helper()
	dir, err := os.MkdirTemp("", "pagent-aiapi")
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
	reg, err := modelreg.Open(path)
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	t.Cleanup(func() { reg.Close() })
	mgr := ai.NewManager(reg)
	if err := mgr.SyncEmbeddingConfig(context.Background(), cfg); err != nil {
		t.Fatalf("sync: %v", err)
	}
	s.SetAI(mgr)
	return mgr
}

// Q-2: every new API answers 401 without credentials.
func TestAIRequiresAuth(t *testing.T) {
	ts := newTestServer(t) // plain client: no session cookie
	for _, path := range []string{
		"/api/ai/models", "/api/ai/capabilities",
	} {
		resp, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status %d, want 401", path, resp.StatusCode)
		}
	}
	req, _ := http.NewRequest(http.MethodPut,
		ts.URL+"/api/ai/capabilities/document_embedding",
		strings.NewReader(`{"model_id":"bge-small-zh-v1.5"}`))
	req.Header.Set("Content-Type", "application/json")
	// http.DefaultClient on purpose: ts.Client() auto-authenticates
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("unauthed PUT: status %d, want 401", resp.StatusCode)
	}
}

// authenticated but no CSRF header → 403 (SEC-2 applies to new routes too).
func TestAISetDefaultRequiresCSRF(t *testing.T) {
	ts, srv := newAuthedTestServer(t)
	token, _ := srv.newWebSession()
	c := &http.Client{Transport: authedTransport{inner: http.DefaultTransport, cookie: token, csrfless: true}}
	req, _ := http.NewRequest(http.MethodPut,
		ts.URL+"/api/ai/capabilities/document_embedding",
		strings.NewReader(`{"model_id":"bge-small-zh-v1.5"}`))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("PUT without client header: status %d, want 403", resp.StatusCode)
	}
}

// authed: the model list reflects the imported local pins.
func TestAIModelsList(t *testing.T) {
	ts, s := newAuthedTestServer(t)
	srv := stubEmbeddings(t, 512)
	wireAI(t, s, embedcfg.Config{BaseURL: srv.URL, Model: "bge-small-zh-v1.5"})
	resp, err := ts.Client().Get(ts.URL + "/api/ai/models")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	var out struct {
		Models []ai.ModelStatus `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if len(out.Models) != 3 {
		t.Fatalf("got %d models, want 3 pins", len(out.Models))
	}
	for _, m := range out.Models {
		if m.Fingerprint == "" || m.SpaceStatus != "verified" {
			t.Errorf("%s: fingerprint/space wrong: %q %q", m.ModelID, m.Fingerprint, m.SpaceStatus)
		}
	}
	if out.Models[0].DefaultFor == nil || len(out.Models[0].DefaultFor) == 0 {
		// only the bound model carries the default marker
		var bound int
		for _, m := range out.Models {
			if len(m.DefaultFor) == 1 && m.DefaultFor[0] == "document_embedding" {
				bound++
			}
		}
		if bound != 1 {
			t.Fatalf("expected exactly one default-bound model, got %d", bound)
		}
	}
}

// authed: default binding switch works and validates input (Q-2).
func TestAISetDefaultBinding(t *testing.T) {
	ts, s := newAuthedTestServer(t)
	srv := stubEmbeddings(t, 384)
	mgr := wireAI(t, s, embedcfg.Config{BaseURL: srv.URL, Model: "bge-small-zh-v1.5"})

	put(t, ts, "/api/ai/capabilities/document_embedding",
		`{"model_id":"ghost"}`, http.StatusNotFound)
	put(t, ts, "/api/ai/capabilities/bad%20cap", `{"model_id":"x"}`, http.StatusBadRequest)
	put(t, ts, "/api/ai/capabilities/document_embedding",
		`{"model_id":"bge-small-en-v1.5"}`, http.StatusOK)
	caps, err := mgr.Capabilities(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var def string
	for _, c := range caps {
		if c.Name == "document_embedding" {
			def = c.DefaultID
		}
	}
	if def != "bge-small-en-v1.5" {
		t.Fatalf("default after switch: %q", def)
	}
}

func put(t *testing.T, ts *httptest.Server, path, body string, want int) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, ts.URL+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("PUT %s: status %d, want %d", path, resp.StatusCode, want)
	}
}
