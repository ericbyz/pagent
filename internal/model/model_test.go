package model

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/db"
)

// tempDBPath mirrors internal/db's Windows-tolerant cleanup.
func tempDBPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pagent-model-test")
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

const testSHA = "15b717c382bcb518ba457b93ea6850ede7f4f1cd8937454aa06972366cd19bcc"

func testManifest() *Manifest {
	m := &Manifest{
		ModelID: "bge-small-zh-v1.5", DisplayName: "BGE Small Chinese",
		Family: "bge", Revision: "1.5",
		Provider: "onnx", Backend: "onnxruntime",
		Capabilities: []string{"document_embedding"},
		Artifacts: []Artifact{{
			Format: "onnx", Quantization: "int8", SHA256: testSHA,
			TokenizerSHA: "48cea5d44424912a6fd1ea647bf4fe50b55ab8b1e5879c3275f80e339e8fae26",
			SizeBytes:    24010842,
		}},
		Dimensions: 512, Pooling: "cls", Normalization: "l2", MaxTokens: 512,
	}
	return m
}

func TestManifestValidation(t *testing.T) {
	if err := testManifest().Validate(); err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	cases := map[string]func(*Manifest){
		"empty id":     func(m *Manifest) { m.ModelID = "" },
		"bad id":       func(m *Manifest) { m.ModelID = "bad id spaces" },
		"no provider":  func(m *Manifest) { m.Provider = "" },
		"no backend":   func(m *Manifest) { m.Backend = "" },
		"no caps":      func(m *Manifest) { m.Capabilities = nil },
		"dup caps":     func(m *Manifest) { m.Capabilities = []string{"a", "a"} },
		"bad artifact": func(m *Manifest) { m.Artifacts[0].SHA256 = "deadbeef" },
	}
	for name, mutate := range cases {
		m := testManifest()
		mutate(m)
		if err := m.Validate(); err == nil {
			t.Errorf("%s: manifest accepted", name)
		}
	}
}

func TestFingerprintStableAndExplicit(t *testing.T) {
	tok := "48cea5d44424912a6fd1ea647bf4fe50b55ab8b1e5879c3275f80e339e8fae26"
	a := Fingerprint(testSHA, tok, "1.5", "", "cls", "l2", 512)
	b := Fingerprint(testSHA, tok, "1.5", "", "cls", "l2", 512)
	if a != b {
		t.Fatal("fingerprint unstable")
	}
	if Fingerprint(testSHA, tok, "1.5", "", "cls", "l2", 512) ==
		Fingerprint(testSHA, tok, "1.5", "", "cls", "l2", 768) {
		t.Fatal("different dimensions share a fingerprint")
	}
	if FingerprintFromManifest(testManifest()) != a {
		t.Fatal("manifest fingerprint differs from explicit fields")
	}
	// endpoint URL must not be an input: same served model from two
	// providers stays in one space
	if Fingerprint(testSHA, tok, "1.5", "", "cls", "l2", 512) !=
		FingerprintFromManifest(&Manifest{ModelID: "bge-small-zh-v1.5", Provider: "onnx",
			Backend: "onnxruntime", Revision: "1.5", Capabilities: []string{"document_embedding"},
			Artifacts:  []Artifact{{Format: "onnx", SHA256: testSHA, TokenizerSHA: tok}},
			Dimensions: 512, Pooling: "cls", Normalization: "l2"}) {
		t.Fatal("fingerprint depends on non-identity fields")
	}
}

func TestLegacyEndpointHashMatchesStoreFor(t *testing.T) {
	// must reproduce internal/search storeFor byte-for-byte
	got := LegacyEndpointHash("http://127.0.0.1:18261/v1", "bge-small-zh-v1.5")
	if len(got) != 64 {
		t.Fatalf("legacy hash length %d", len(got))
	}
	// trailing slash must not change the tag (storeFor trims it)
	if LegacyEndpointHash("http://127.0.0.1:18261/v1/", "bge-small-zh-v1.5") != got {
		t.Fatal("trailing slash changes legacy hash")
	}
}

func openRegistry(t *testing.T) *Registry {
	t.Helper()
	path := tempDBPath(t)
	if err := db.Migrate(path); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	r, err := Open(path)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func TestRegistryRoundTrip(t *testing.T) {
	r := openRegistry(t)
	m := testManifest()
	if err := r.PutModel(m, true); err != nil {
		t.Fatalf("put: %v", err)
	}
	e, err := r.Model(m.ModelID)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if e.Manifest.ModelID != m.ModelID || !e.Enabled || len(e.Manifest.Artifacts) != 1 {
		t.Fatalf("round trip mismatch: %+v", e)
	}
	if e.SpaceStatus() != "verified" {
		t.Fatalf("local artifact model status = %s", e.SpaceStatus())
	}

	if err := r.SetBinding("document_embedding", m.ModelID, true); err != nil {
		t.Fatalf("bind: %v", err)
	}
	id, err := r.DefaultModel("document_embedding")
	if err != nil || id != m.ModelID {
		t.Fatalf("default = %q, %v", id, err)
	}
	entries, err := r.ListModels()
	if err != nil || len(entries) != 1 || len(entries[0].DefaultFor) != 1 {
		t.Fatalf("list: %v %+v", err, entries)
	}
	caps, err := r.Capabilities()
	if err != nil || len(caps) != 1 || caps[0].Fingerprint == "" || caps[0].SpaceStatus != "verified" {
		t.Fatalf("capabilities: %v %+v", err, caps)
	}
}

func TestRegistryDefaultIsExclusive(t *testing.T) {
	r := openRegistry(t)
	if err := r.PutModel(testManifest(), true); err != nil {
		t.Fatal(err)
	}
	remote := &Manifest{ModelID: "BAAI/bge-m3", Provider: "siliconflow",
		Backend: "remote", Capabilities: []string{"document_embedding"},
		Dimensions: 1024, BaseURL: "https://api.siliconflow.cn/v1"}
	if err := r.PutModel(remote, true); err != nil {
		t.Fatal(err)
	}
	if err := r.SetBinding("document_embedding", remote.ModelID, true); err != nil {
		t.Fatal(err)
	}
	id, err := r.DefaultModel("document_embedding")
	if err != nil || id != remote.ModelID {
		t.Fatalf("default switch failed: %q %v", id, err)
	}
	e, err := r.Model(remote.ModelID)
	if err != nil || e.SpaceStatus() != "unverified" {
		t.Fatalf("remote status: %v %+v", err, e)
	}
}

func TestRegistryNotFoundAndOrphans(t *testing.T) {
	r := openRegistry(t)
	if _, err := r.Model("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if _, err := r.DefaultModel("document_embedding"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	if err := r.SetBinding("document_embedding", "ghost", true); err == nil {
		t.Fatal("binding to unknown model accepted")
	}
}
