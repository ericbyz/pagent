package search

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/embedcfg"
)

// TestLocalIndexSpeed measures real local inference and SQLite writes on
// synthetic Chinese text. It never opens the user's library or search DB.
func TestLocalIndexSpeed(t *testing.T) {
	if os.Getenv("PAGENT_TEST_SPEED") != "1" {
		t.Skip("requires the local BGE service")
	}
	for _, tc := range []struct{ chars, n int }{{100, 30}, {480, 12}, {2000, 5}, {10000, 2}} {
		tmp := t.TempDir()
		root := filepath.Join(tmp, "docs")
		check := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		check(os.Mkdir(root, 0700))
		cfg := filepath.Join(tmp, "embed.json")
		check(embedcfg.Save(cfg, embedcfg.Config{BaseURL: "http://127.0.0.1:18261/v1", Model: "bge-small-zh-v1.5"}))
		lib := filepath.Join(tmp, "library.json")
		saveRoots(t, lib, root)
		ix := New(filepath.Join(tmp, "index.db"), cfg, lib, nil)
		for i := 0; i < tc.n; i++ {
			body := []rune(fmt.Sprintf("第%d份记录。", i) + strings.Repeat("资料库每晚备份项目文件，保留三十天。管理员每周抽查恢复结果，记录存储空间和传输速度。", tc.chars/30+1))
			check(os.WriteFile(filepath.Join(root, fmt.Sprintf("%d.txt", i)), []byte(string(body[:tc.chars])), 0600))
		}
		for _, mode := range []string{"new", "unchanged"} {
			start := time.Now()
			check(ix.begin(context.Background(), []string{root}, false))
			secs := time.Since(start).Seconds()
			s := ix.Status()
			if s.Progress.Phase != "complete" || s.Progress.Failed != 0 || s.Files != tc.n || s.Chunks == 0 || (mode == "unchanged" && s.Progress.Skipped != tc.n) {
				t.Fatalf("%+v", s)
			}
			t.Logf("%s chars=%d files=%d chunks=%d sec=%.4f files/s=%.3f skipped=%d", mode, tc.chars, tc.n, s.Chunks, secs, float64(tc.n)/secs, s.Progress.Skipped)
		}
	}
}

// TestThousandDocuments benchmarks an explicitly selected, dedicated NAS folder.
// Only the temporary test directory receives a database and model settings.
func TestThousandDocuments(t *testing.T) {
	root := os.Getenv("PAGENT_TEST_1000_DIR")
	if root == "" {
		t.Skip("set PAGENT_TEST_1000_DIR to the 1000-document corpus")
	}
	tmp := t.TempDir()
	lib := filepath.Join(tmp, "library.json")
	saveRoots(t, lib, root)
	cfg := filepath.Join(tmp, "embed.json")
	if err := embedcfg.Save(cfg, embedcfg.Config{BaseURL: "http://127.0.0.1:18261/v1", Model: "bge-small-zh-v1.5"}); err != nil {
		t.Fatal(err)
	}
	ix := New(filepath.Join(tmp, "index.db"), cfg, lib, nil)
	ix.SetSessionPath("/usr/local/pagent/data/tos.session.json")
	for _, mode := range []string{"new", "unchanged"} {
		start := time.Now()
		if err := ix.StartFolders([]string{root}); err != nil {
			t.Fatal(err)
		}
		last := 0
		for ix.running.Load() {
			p := ix.snapshot()
			if p.Done-last >= 100 {
				t.Logf("%d/%d %.2fs", p.Done, p.Total, time.Since(start).Seconds())
				last = p.Done
			}
			time.Sleep(10 * time.Millisecond)
		}
		secs := time.Since(start).Seconds()
		s := ix.Status()
		t.Logf("%s elapsed=%.3fs files=%d chunks=%d skipped=%d failed=%d rate=%.2f files/s", mode, secs, s.Files, s.Chunks, s.Progress.Skipped, s.Progress.Failed, float64(s.Files)/secs)
		if s.Progress.Phase != "complete" || s.Files != 1000 || s.Progress.Failed != 0 || s.Chunks < 1000 || (mode == "unchanged" && s.Progress.Skipped != 1000) {
			t.Fatalf("%+v", s)
		}
	}
	hits, err := ix.Query(context.Background(), "明月", 5)
	if err != nil || len(hits) == 0 || hits[0].Match != "keyword" {
		t.Fatalf("keyword lookup failed: %v", err)
	}
	t.Logf("keyword hits=%d top=%s", len(hits), filepath.Base(hits[0].Path))
}
