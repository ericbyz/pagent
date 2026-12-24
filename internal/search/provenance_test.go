package search

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/embedcfg"
)

func TestReuseMatchingIndexesAndLabelPages(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "share")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	doc := filepath.Join(root, "guide.txt")
	stamp := time.Unix(1700000000, 0)
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	write(doc, "guide")
	write(filepath.Join(root, "movie.mp4"), "video")
	lib := filepath.Join(tmp, "library.json")
	saveRoots(t, lib, root)
	ix := New(filepath.Join(tmp, "search.db"), filepath.Join(tmp, "embed.json"), lib, nil)
	emb := stubEmbeddings()
	defer emb.Close()
	var calls atomic.Int32
	counted := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		emb.Config.Handler.ServeHTTP(w, r)
	}))
	defer counted.Close()
	configure := func(name string) {
		t.Helper()
		if err := ix.Configure(embedcfg.Config{Model: name, BaseURL: counted.URL}); err != nil {
			t.Fatal(err)
		}
	}
	scan := func(want int32, skipped int) {
		t.Helper()
		calls.Store(0)
		if err := ix.begin(context.Background(), []string{root}, false); err != nil {
			t.Fatal(err)
		}
		p := ix.snapshot()
		if p.Phase != "complete" || p.Skipped != skipped || calls.Load() != want {
			t.Fatalf("calls=%d progress=%+v", calls.Load(), p)
		}
	}
	configure("first")
	scan(2, 0)
	scan(0, 2)
	for i, scope := range []string{"content", "filename"} {
		rows, counts, total, err := ix.Browse(root, "", "", 1, i)
		if err != nil || len(rows) != 1 || total != 2 || counts["video"] != 1 {
			t.Fatal(rows, err)
		}
		info := rows[0].Index
		if info == nil || info.Model != "first" || !info.Current || info.Scope != scope {
			t.Fatalf("page %d: %+v", i, info)
		}
	}
	write(doc, "longer text, same timestamp")
	scan(1, 1)
	configure("second")
	rows, _, _, err := ix.Browse(root, "document", "", 20, 0)
	if err != nil || len(rows) != 1 || rows[0].Index.Current || rows[0].Index.Model != "first" {
		t.Fatalf("old model lost: %v %v", rows, err)
	}
	scan(2, 0)
	hits, err := ix.QueryIn(context.Background(), "guide", 10, root, "document")
	if err != nil || len(hits) != 1 || hits[0].Index == nil || hits[0].Index.Model != "second" {
		t.Fatal(hits, err)
	}
}

func TestMediaLabelsAndSpaceCoverage(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	st.modelName, st.model = "embed", "tag"
	path := "/d/clip.mp4"
	row := FileRow{Path: path, Kind: KindVideo, MTime: 2, Size: 500}
	if err := st.UpsertFiles([]FileRow{row}); err != nil {
		t.Fatal(err)
	}
	pending, err := st.indexLabels([]string{path})
	if err != nil || pending[path] == nil || pending[path].Scope != "none" {
		t.Fatal("manifest-only entry must not claim an index", pending, err)
	}
	transcript := "[00:01 语音] speech\n[00:02 文字] text\n[00:02 画面推测] tree"
	chunks := []Chunk{{Path: path, MTime: 2, Vec: []float32{1}}, {Path: path, MTime: 2, Pos: 1, Vec: []float32{2}}}
	if err := st.writeIndex(chunks, &transcript, "v1"); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListFiles([]string{"/d"}, "", "", 10, 0)
	if err != nil || len(rows) != 1 || rows[0].Index.Scope != "media" || len(rows[0].Index.Tasks) != 3 {
		t.Fatal(rows, err)
	}
	saved, err := st.savedIndexes()
	if err != nil || !saved[path].canReuseMedia("v1") || saved[path].canReuseMedia("v2") {
		t.Fatal(saved, err)
	}
	st.writeSpace = "another"
	saved, err = st.savedIndexes()
	if err != nil || len(saved) != 0 {
		t.Fatal("empty target cannot be skipped", saved, err)
	}
	if err := st.writeIndex(chunks, &transcript, "v1"); err != nil {
		t.Fatal(err)
	}
	saved, err = st.savedIndexes()
	if err != nil || !saved[path].embedded {
		t.Fatal("complete target should be skipped", saved, err)
	}
	if _, err := st.db.Exec("DELETE FROM chunk_embeddings WHERE pos=1"); err != nil {
		t.Fatal(err)
	}
	saved, err = st.savedIndexes()
	if err != nil || len(saved) != 0 {
		t.Fatal("partial target cannot be skipped", saved, err)
	}
	if _, err := st.db.Exec("DELETE FROM file_index_details"); err != nil {
		t.Fatal(err)
	}
	st.model, st.modelName = "new", "other"
	rows, err = st.ListFiles([]string{"/d"}, "", "", 10, 0)
	if err != nil || len(rows) != 1 || rows[0].Index.Model != "" || rows[0].Index.Current {
		t.Fatal("mislabelled legacy model", rows, err)
	}
}
