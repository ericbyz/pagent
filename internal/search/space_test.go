package search

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/ai"
	"github.com/ericbyz/pagent/internal/db"
	"github.com/ericbyz/pagent/internal/model"
)

func tempSpaceDB(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "pagent-space-test")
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
	return path
}

func pinnedMap() map[string]*model.Manifest {
	m := map[string]*model.Manifest{}
	for _, pin := range ai.PinnedLocalEmbedders() {
		m[pin.ModelID] = pin
	}
	return m
}

// V2-2: pre-V2 vectors from a locally pinned ONNX model are verified
// legacy; remote/unknown hashes are legacy_unverified and never bound.
func TestLegacySpaceRegistration(t *testing.T) {
	path := tempSpaceDB(t)
	ss, err := OpenSpaces(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	// legacy tables exist from the pre-V2 writer; materialize them like
	// store.Open does on a device database
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	cur := model.LegacyEndpointHash("http://127.0.0.1:18261/v1", "bge-small-zh-v1.5")
	if _, err := st.db.Exec("INSERT INTO file_models(path,model) VALUES('/d/f.txt',?)", cur); err != nil {
		t.Fatal(err)
	}
	st.Close()

	if err := ss.RegisterLegacySpaces(
		model.LegacyEndpointHash("http://127.0.0.1:18261/v1", "bge-small-zh-v1.5"),
		"bge-small-zh-v1.5", pinnedMap()); err != nil {
		t.Fatal(err)
	}
	if _, err := ss.Space(LegacySpaceID("deadbeef")); err == nil {
		t.Fatal("unknown hash should not exist")
	}
	verified, err := ss.Space(LegacySpaceID(
		model.LegacyEndpointHash("http://127.0.0.1:18261/v1", "bge-small-zh-v1.5")))
	if err != nil {
		t.Fatal(err)
	}
	if err != nil || verified.Status != SpaceLegacy {
		t.Fatalf("pinned legacy space: %+v %v", verified, err)
	}
	bound, err := ss.BoundSpace()
	if err != nil || bound == nil || bound.ID != verified.ID {
		t.Fatalf("verified legacy must be bound: %+v %v", bound, err)
	}
	// a remote-model group would be unverified and must NOT take the binding
	unv, _, err := ss.EnsureLegacySpace("remotehash", "BAAI/bge-m3", pinnedMap())
	if err != nil || unv.Status != SpaceLegacyUnverified {
		t.Fatalf("remote legacy: %+v %v", unv, err)
	}
	_ = unv
	if err := ss.DeleteSpace(unv.ID); err == nil {
		t.Fatal("legacy_unverified must be undeletable")
	}
}

// dual-write + space isolation (V2-2): rows land per space, reads never
// mix, legacy tables stay intact.
func TestDualWriteAndIsolation(t *testing.T) {
	path := tempSpaceDB(t)
	ss, err := OpenSpaces(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	a, err := ss.CreateSpace(&model.Manifest{ModelID: "m-a", Provider: "onnx",
		Backend: "onnxruntime", Capabilities: []string{CapabilityDocument},
		Dimensions: 4, Pooling: "cls", Normalization: "l2",
		Artifacts: []model.Artifact{{Format: "onnx", SHA256: testSHAForSpace()}}})
	if err != nil {
		t.Fatal(err)
	}
	b, err := ss.CreateSpace(&model.Manifest{ModelID: "m-b", Provider: "onnx",
		Backend: "onnxruntime", Capabilities: []string{CapabilityDocument},
		Dimensions: 4, Pooling: "cls", Normalization: "l2",
		Artifacts: []model.Artifact{{Format: "onnx", SHA256: testSHAForSpace2()}}})
	if err != nil {
		t.Fatal(err)
	}
	if a.ID == b.ID {
		t.Fatal("distinct models must map to distinct spaces")
	}

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	// write under space A only
	st.writeSpace = a.ID
	vec := []float32{1, 0, 0, 0}
	if err := st.UpsertPath([]Chunk{
		{Path: "/d/file.txt", MTime: 100, Pos: 0, Text: "hello world", Vec: vec},
	}); err != nil {
		t.Fatal(err)
	}
	// legacy rows intact
	var legacyChunks int
	if err := st.db.QueryRow("SELECT COUNT(*) FROM chunks").Scan(&legacyChunks); err != nil || legacyChunks != 1 {
		t.Fatalf("legacy chunks: %d %v", legacyChunks, err)
	}

	// read from A: semantic hit
	st.readSpace = a.ID
	hits, err := st.Search([]float32{1, 0, 0, 0}, 5)
	if err != nil || len(hits) != 1 || hits[0].Path != "/d/file.txt" {
		t.Fatalf("space A read: %v %+v", err, hits)
	}
	// read from B: no vectors → empty index signal, no hits
	st.readSpace = b.ID
	hits, err = st.Search([]float32{1, 0, 0, 0}, 5)
	if !errors.Is(err, ErrNoIndex) || len(hits) != 0 {
		t.Fatalf("space B read must be empty: %v %+v", err, hits)
	}
	// legacy scan: model tag mismatch (never written) → no semantic hit
	st.readSpace = ""
	st.model = "otherhash"
	hits, err = st.Search([]float32{1, 0, 0, 0}, 5)
	if !errors.Is(err, ErrNoIndex) || len(hits) != 0 {
		t.Fatalf("legacy scan: %v %+v", err, hits)
	}

	// activate gate: coverage incomplete (space B has no rows)
	if err := ss.VerifyCoverage(b.ID); err == nil {
		t.Fatal("empty space must fail the gate")
	}
	if err := ss.VerifyCoverage(a.ID); err != nil {
		t.Fatal(err)
	}
	// A vector for pos=0 cannot cover another chunk in the same file.
	if _, err := st.db.Exec("INSERT INTO chunks(path,mtime,pos,text,vec) VALUES('/d/file.txt',100,1,'second',?)", vecBlob(vec)); err != nil {
		t.Fatal(err)
	}
	if err := ss.VerifyCoverage(a.ID); err == nil {
		t.Fatal("partially embedded file passed the gate")
	}
	// after binding A, deleting it is refused
	if err := ss.BindDefault(a.ID); err != nil {
		t.Fatal(err)
	}
	if err := ss.DeleteSpace(a.ID); !errors.Is(err, ErrSpaceActive) {
		t.Fatalf("delete active: %v", err)
	}
	// building space deletes fine
	if err := ss.DeleteSpace(b.ID); err != nil {
		t.Fatalf("delete building: %v", err)
	}
}

func testSHAForSpace() string {
	return "aaaa000000000000000000000000000000000000000000000000000000000001"
}

func testSHAForSpace2() string {
	return "bbbb000000000000000000000000000000000000000000000000000000000002"
}

var _ = context.Background
