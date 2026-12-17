package search

import (
	"context"
	"github.com/ericbyz/pagent/internal/embedcfg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestExplicitScopeAndStop(t *testing.T) {
	root := writeTree(t)
	tmp := t.TempDir()
	lib := filepath.Join(tmp, "library.json")
	saveRoots(t, lib, root)
	ix := New(filepath.Join(tmp, "search.db"), filepath.Join(tmp, "embed.json"), lib, nil)
	for _, paths := range [][]string{nil, {tmp}, {root, filepath.Join(root, "sub")}} {
		if ix.StartFolders(paths) == nil {
			t.Fatal("accepted empty, external or overlapping selection")
		}
	}
	dirs, _, err := ix.FolderPage(context.Background(), root, 0)
	if err != nil || len(dirs) != 1 || dirs[0] != filepath.Join(root, "sub") {
		t.Fatalf("children %v %v", dirs, err)
	}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-release
	}))
	defer slow.Close()
	defer close(release)
	if err := ix.Configure(embedcfg.Config{BaseURL: slow.URL, Model: "slow"}); err != nil {
		t.Fatal(err)
	}
	if ix.running.Load() {
		t.Fatal("model change started a scan")
	}
	if err := ix.StartFolders(dirs); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("scan did not reach embed")
	}
	if ix.StartFolders(dirs) == nil {
		t.Fatal("concurrent job accepted")
	}
	if p := ix.snapshot(); p.Total != 1 || p.Phase != "indexing" {
		t.Fatalf("unexpected scope %+v", p)
	}
	ix.Stop()
	waitForScan(t, ix, 0)
	if p := ix.snapshot(); p.Phase != "stopped" {
		t.Fatalf("stop failed %+v", p)
	}
	emb := stubEmbeddings()
	defer emb.Close()
	if err := ix.Configure(embedcfg.Config{BaseURL: emb.URL, Model: "new"}); err != nil {
		t.Fatal(err)
	}
	if err := ix.StartFolders(dirs); err != nil {
		t.Fatal(err)
	}
	waitForScan(t, ix, 1)
	if s := ix.Status(); s.Files != 1 || s.Progress.Done != 1 || s.Progress.Phase != "complete" {
		t.Fatalf("unexpected progress %+v", s)
	}
	if err := ix.StartFolders([]string{root}); err != nil {
		t.Fatal(err)
	}
	waitForScan(t, ix, 2)
	if err := os.Remove(filepath.Join(dirs[0], "季度报告.txt")); err != nil {
		t.Fatal(err)
	}
	if err := ix.StartFolders(dirs); err != nil {
		t.Fatal(err)
	}
	waitForScan(t, ix, 3)
	if s := ix.Status(); s.Files != 4 {
		t.Fatalf("pruned unrelated siblings: %+v", s)
	}
}

func TestProgressDoesNotExtrapolateInFlightFile(t *testing.T) {
	ix := &Indexer{progress: Progress{Phase: "indexing", Done: 2, Total: 1003}, processing: time.Now().Add(-53 * time.Second), completedWork: 5, totalWork: 1800, sampled: 2 * time.Second}
	if ix.snapshot().ETA != -1 {
		t.Fatal("too few completed units")
	}
	ix.completedWork = 20
	ix.totalWork = 1020
	if got := ix.snapshot().ETA; got != 100 {
		t.Fatalf("expected 100s, got %d", got)
	}
}

func TestQuotedPoem(t *testing.T) {
	root := t.TempDir()
	st, err := Open(filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	path := filepath.Join(root, "帝京篇.txt")
	if err := st.UpsertPath([]Chunk{{Path: path, Text: "巖廊罷機務，崇文聊駐輦。", Vec: []float32{1}}}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"巖廊罷機務 崇文聊駐輦", "「巖廊罷機務，崇文聊駐輦。」", "崇文聊駐輦"} {
		hits, err := st.hybrid(context.Background(), nil, q, 3, []string{root})
		if err != nil || len(hits) != 1 || hits[0].Match != "keyword" {
			t.Fatalf("%q: %v %v", q, hits, err)
		}
	}
}

func TestSharedFolderScope(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "TestAI")
	lib := filepath.Join(tmp, "library.json")
	saveRoots(t, lib, root)
	ix := New(filepath.Join(tmp, "search.db"), filepath.Join(tmp, "embed.json"), lib, nil)
	st, done, err := ix.openStore()
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(root, "clip.mp4"), filepath.Join(root, "clip.txt"), filepath.Join(root+"2", "clip.mp4")} {
		if err := st.UpsertFiles([]FileRow{{Path: path, Name: filepath.Base(path), Kind: classify(filepath.Ext(path))}}); err != nil {
			t.Fatal(err)
		}
		if err := st.UpsertPath([]Chunk{{Path: path, Text: "unique phrase", Vec: []float32{1}}}); err != nil {
			t.Fatal(err)
		}
	}
	done()
	rows, counts, total, err := ix.Browse(root, "video", "clip", 1, 0)
	if err != nil || total != 1 || counts["document"] != 1 || counts["video"] != 1 || len(rows) != 1 || rows[0].Path != filepath.Join(root, "clip.mp4") {
		t.Fatal(rows, counts, total, err)
	}
	hits, err := ix.QueryIn(context.Background(), "unique phrase", 1, root, "document")
	if err != nil || len(hits) != 1 || hits[0].Path != filepath.Join(root, "clip.txt") {
		t.Fatal(hits, err)
	}
	if _, _, _, err := ix.Browse(tmp, "", "", 10, 0); err != ErrLibraryRoot {
		t.Fatal(err)
	}
	if _, err := ix.QueryIn(context.Background(), "clip", 1, root+"2", ""); err != ErrLibraryRoot {
		t.Fatal(err)
	}
}
