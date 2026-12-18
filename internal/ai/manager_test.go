package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/db"
	"github.com/ericbyz/pagent/internal/embedcfg"
	"github.com/ericbyz/pagent/internal/model"
)

func tempDBPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pagent-ai-test")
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
	return filepath.Join(dir, "search.db")
}

func newManager(t *testing.T) (*Manager, *model.Registry) {
	t.Helper()
	path := tempDBPath(t)
	if err := db.Migrate(path); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	reg, err := model.Open(path)
	if err != nil {
		t.Fatalf("registry: %v", err)
	}
	t.Cleanup(func() { reg.Close() })
	return NewManager(reg), reg
}

// stubEmbeddings serves a minimal OpenAI-compatible endpoint and records
// the last requested model name.
func stubEmbeddings(t *testing.T, dim int, lastModel *atomic.Value) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req embedRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", 400)
			return
		}
		if lastModel != nil {
			lastModel.Store(req.Model)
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

func TestSyncEmbeddingConfigImportsLocalPin(t *testing.T) {
	m, reg := newManager(t)
	srv := stubEmbeddings(t, 512, nil)
	cfg := embedcfg.Config{BaseURL: srv.URL, Model: modelBGEZh}
	if err := m.SyncEmbeddingConfig(context.Background(), cfg); err != nil {
		t.Fatalf("sync: %v", err)
	}
	id, err := reg.DefaultModel("document_embedding")
	if err != nil || id != modelBGEZh {
		t.Fatalf("default binding: %q %v", id, err)
	}
	// all three pins are registered so users can switch spaces without a
	// restart
	entries, err := reg.ListModels()
	if err != nil || len(entries) != 3 {
		t.Fatalf("pins registered: %v (%d)", err, len(entries))
	}
	vecs, err := m.Embed(context.Background(), "document_embedding",
		[]string{"你好", "世界"}, "")
	if err != nil || len(vecs) != 2 || len(vecs[0]) != 512 {
		t.Fatalf("embed: %v (%d vecs, %d dims)", err, len(vecs), len(vecs[0]))
	}
	st, err := m.Status(context.Background())
	if err != nil || len(st) != 3 {
		t.Fatalf("status: %v", err)
	}
}

func TestEmbedRequiresBindingAndProvider(t *testing.T) {
	m, _ := newManager(t)
	if _, err := m.Embed(context.Background(), "document_embedding", []string{"x"}, ""); !errors.Is(err, ErrNoBinding) {
		t.Fatalf("want ErrNoBinding, got %v", err)
	}
	if err := m.reg.PutModel(&model.Manifest{ModelID: "orphan", Provider: "p",
		Backend: "remote", Capabilities: []string{"document_embedding"}}, true); err != nil {
		t.Fatal(err)
	}
	if err := m.reg.SetBinding("document_embedding", "orphan", true); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Embed(context.Background(), "document_embedding", []string{"x"}, ""); !errors.Is(err, ErrNoProvider) {
		t.Fatalf("want ErrNoProvider, got %v", err)
	}
}

func TestEmbedOverrideSelectsModel(t *testing.T) {
	m, _ := newManager(t)
	var last atomic.Value
	srv := stubEmbeddings(t, 384, &last)
	cfg := embedcfg.Config{BaseURL: srv.URL, Model: modelBGeMulti}
	if err := m.SyncEmbeddingConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	// default is multi; ask explicitly for the EN space
	if _, err := m.Embed(context.Background(), "document_embedding",
		[]string{"hello"}, modelBGEEn); err != nil {
		t.Fatal(err)
	}
	if got := last.Load(); got != modelBGEEn {
		t.Fatalf("override ignored: served model %v", got)
	}
}

func TestRemoteModelImportUsesRemoteNamespace(t *testing.T) {
	m, reg := newManager(t)
	srv := stubEmbeddings(t, 1024, nil)
	cfg := embedcfg.Config{BaseURL: srv.URL, Model: "BAAI/bge-m3"}
	if err := m.SyncEmbeddingConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	id, err := reg.DefaultModel("document_embedding")
	if err != nil || id != "remote:BAAI/bge-m3" {
		t.Fatalf("remote id: %q %v", id, err)
	}
	e, err := reg.Model(id)
	if err != nil {
		t.Fatal(err)
	}
	if e.SpaceStatus() != "unverified" {
		t.Fatalf("remote model must start unverified, got %s", e.SpaceStatus())
	}
	// its vectors are served through the manager like any other model
	vecs, err := m.Embed(context.Background(), "document_embedding", []string{"q"}, "")
	if err != nil || len(vecs[0]) != 1024 {
		t.Fatalf("remote embed: %v", err)
	}
}

func TestSyncInvalidConfigIsNoop(t *testing.T) {
	m, reg := newManager(t)
	if err := m.SyncEmbeddingConfig(context.Background(), embedcfg.Config{}); err != nil {
		t.Fatalf("empty config must not error: %v", err)
	}
	entries, err := reg.ListModels()
	if err != nil || len(entries) != 0 {
		t.Fatalf("empty config registered models: %v (%d)", err, len(entries))
	}
}

func TestStatusDegradesWhenProbeMissing(t *testing.T) {
	m, _ := newManager(t)
	srv := stubEmbeddings(t, 512, nil)
	if err := m.SyncEmbeddingConfig(context.Background(),
		embedcfg.Config{BaseURL: srv.URL, Model: modelBGEZh}); err != nil {
		t.Fatal(err)
	}
	m.SetInstalledProbe(func(ctx context.Context, modelID string) (bool, error) {
		return false, errors.New("catalog unreachable")
	})
	st, err := m.Status(context.Background())
	if err != nil {
		t.Fatalf("status must not fail on probe error: %v", err)
	}
	for _, s := range st {
		if s.Installed != nil {
			t.Fatalf("%s: probe error leaked into status: %v", s.ModelID, *s.Installed)
		}
	}
}
