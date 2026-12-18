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

// FTS5 trigram channel + RRF fusion: a CJK substring that only occurs
// mid-text is found through the keyword channel, filename matches stay a
// separate channel, and multi-channel files outrank single-channel ones.
func TestFTSKeywordAndRRFLabels(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	vec := []float32{0.5, 0.5}
	if err := st.UpsertPath([]Chunk{
		{Path: "/d/news.txt", MTime: 1, Pos: 0, Text: "今日发布房价调控新政细则全文", Vec: vec},
		{Path: "/d/weather.txt", MTime: 1, Pos: 0, Text: "天气预报多云转晴", Vec: vec},
		{Path: "/d/调控新政笔记.txt", MTime: 2, Pos: 0, Text: "关于调研安排的笔记", Vec: vec},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertFiles([]FileRow{
		{Path: "/d/news.txt", Name: "调控新闻.txt", Kind: "document", Size: 10, MTime: 1},
		{Path: "/d/调控新政笔记.txt", Name: "调控新政笔记.txt", Kind: "document", Size: 10, MTime: 2},
		{Path: "/d/weather.txt", Name: "weather.txt", Kind: "document", Size: 10, MTime: 1},
	}); err != nil {
		t.Fatal(err)
	}
	// both files share one model tag so the legacy scan serves them
	if _, err := st.db.Exec(`INSERT OR REPLACE INTO file_models(path,model)
		SELECT path, 'taghash' FROM files`); err != nil {
		t.Fatal(err)
	}
	st.model = "taghash"

	hits, err := st.hybridIn(context.Background(), []float32{0.5, 0.5}, "调控新政", 10, []string{"/d"}, "")
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]Hit{}
	for _, h := range hits {
		byPath[h.Path] = h
	}
	hA, okA := byPath["/d/news.txt"]
	hB, okB := byPath["/d/调控新政笔记.txt"]
	if !okA || !okB {
		t.Fatalf("want both files, got %+v", hits)
	}
	// news.txt matches content (调控新政) AND filename → keyword channel
	if hA.Match != "keyword" {
		t.Fatalf("content match label = %s, want keyword", hA.Match)
	}
	// 调控笔记.txt: name-only match → filename channel
	if hB.Match != "filename" {
		t.Fatalf("filename match label = %s, want filename", hB.Match)
	}
	// fused: news.txt matches two channels, so its RRF score must beat
	// the single-channel file
	if hA.Score <= hB.Score {
		t.Fatalf("RRF should favor multi-channel files: %v vs %v", hA.Score, hB.Score)
	}
}
