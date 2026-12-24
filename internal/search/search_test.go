package search

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ericbyz/pagent/internal/library"
)

func TestEmbeddingOutageStillSearchesText(t *testing.T) {
	tmp, root := t.TempDir(), writeTree(t)
	lib := filepath.Join(tmp, "library.json")
	saveRoots(t, lib, root)
	cfg := filepath.Join(tmp, "embed.json")
	emb := stubEmbeddings()
	defer emb.Close()
	if err := os.WriteFile(cfg, []byte(`{"base_url":"`+emb.URL+`","model":"test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	ix := New(filepath.Join(tmp, "search.db"), cfg, lib, nil)
	ctx := context.Background()
	if err := ix.begin(ctx, ix.Roots(), false); err != nil {
		t.Fatal(err)
	}
	emb.Close()
	for query, want := range map[string]int{"30 days": 1, "会议纪要": 0} {
		hits, degraded, err := ix.QueryWithStatus(ctx, query, 5, "", "")
		if err != nil || !degraded || len(hits) != want || (want > 0 && hits[0].Match != "keyword") {
			t.Fatalf("%s: degraded=%v hits=%v error=%v", query, degraded, hits, err)
		}
	}
}

func TestModelChangeDoesNotReuseSameDimension(t *testing.T) {
	tmp := t.TempDir()
	root := writeTree(t)
	lib := filepath.Join(tmp, "library.json")
	saveRoots(t, lib, root)
	cfg := filepath.Join(tmp, "embed.json")
	emb := stubEmbeddings()
	defer emb.Close()
	set := func(model string) {
		t.Helper()
		if err := os.WriteFile(cfg, []byte(`{"base_url":"`+emb.URL+`","model":"`+model+`"}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	set("english")
	ix := New(filepath.Join(tmp, "search.db"), cfg, lib, nil)
	ctx := context.Background()
	if err := ix.begin(ctx, ix.Roots(), false); err != nil {
		t.Fatal(err)
	}
	before := ix.Status().Chunks
	if before == 0 {
		t.Fatal("no initial vectors")
	}
	set("multilingual")
	if ix.Status().Chunks != 0 {
		t.Fatal("old vectors counted as current")
	}
	if hits, err := ix.Query(ctx, "unrelated", 5); err != nil || len(hits) != 0 {
		t.Fatalf("stale semantic result: %v %v", hits, err)
	}
	if hits, err := ix.Query(ctx, "30 days", 5); err != nil || len(hits) != 1 || hits[0].Match != "keyword" {
		t.Fatalf("missing keyword result: %v %v", hits, err)
	}
	if err := ix.begin(ctx, ix.Roots(), false); err != nil {
		t.Fatal(err)
	}
	if ix.Status().Chunks != before {
		t.Fatal("unchanged files were not re-embedded")
	}
	if hits, err := ix.Query(ctx, "unrelated", 5); err != nil || len(hits) == 0 {
		t.Fatal("new model is not searchable")
	}
}

func TestHybridLongDocument(t *testing.T) {
	root := t.TempDir()
	tmp := t.TempDir()
	name := filepath.Join(root, "long.txt")
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(os.WriteFile(name, []byte("ZX-742"+strings.Repeat("段落", chunkSize*embedBatch)+"ZX-999"), 0600))
	lib := filepath.Join(tmp, "library.json")
	saveRoots(t, lib, root)
	emb := stubEmbeddings()
	defer emb.Close()
	cfg := filepath.Join(tmp, "embed.json")
	check(os.WriteFile(cfg, []byte(`{"base_url":"`+emb.URL+`","model":"stub"}`), 0600))
	ix := New(filepath.Join(tmp, "index.db"), cfg, lib, nil)
	ctx := context.Background()
	if err := ix.begin(ctx, ix.Roots(), false); err != nil {
		t.Fatal(err)
	}
	if ix.Status().Chunks <= embedBatch {
		t.Fatal("lost chunks across batches")
	}
	check(os.Remove(cfg))
	for _, q := range []string{"zx-742", "ZX-999", "long.txt"} {
		hits, err := ix.Query(ctx, q, 5)
		check(err)
		if len(hits) != 1 || hits[0].Path != name || (q == "zx-742" && hits[0].Part != 1) {
			t.Fatalf("%s: %+v", q, hits)
		}
	}
	saveRoots(t, lib, t.TempDir())
	hits, err := ix.Query(ctx, "zx-742", 5)
	check(err)
	if len(hits) != 0 {
		t.Fatal("returned deselected file")
	}
}

// TestHybridExactMatchBeatsChunkHeavyFile guards the RRF fusion against
// per-chunk double counting: a file whose chunks arrive in strictly
// improving cosine order must not collect one contribution per chunk and
// outrank a small file's exact keyword hit.
func TestHybridExactMatchBeatsChunkHeavyFile(t *testing.T) {
	root := t.TempDir()
	tmp := t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	needle := "qqzzecho"
	note := filepath.Join(root, "note.txt")
	check(os.WriteFile(note, []byte(needle+strings.Repeat("f", 30)), 0o644))
	// book.txt spans exactly chunkSize/(chunkSize-chunkOverlap) chunks; each
	// chunk carries more 'q' characters than the previous one, so every
	// chunk improves the file's best cosine and used to append another
	// fusion entry per improvement.
	cells := make([]string, 0, 40)
	for i := 0; i < 40; i++ {
		cells = append(cells, strings.Repeat("q", 4*(i+1))+strings.Repeat("f", chunkSize-chunkOverlap-4*(i+1)))
	}
	book := filepath.Join(root, "book.txt")
	check(os.WriteFile(book, []byte(strings.Join(cells, "")), 0o644))

	lib := filepath.Join(tmp, "library.json")
	saveRoots(t, lib, root)
	emb := stubEmbeddings()
	defer emb.Close()
	cfg := filepath.Join(tmp, "embed.json")
	check(os.WriteFile(cfg, []byte(`{"base_url":"`+emb.URL+`","model":"stub"}`), 0600))
	ix := New(filepath.Join(tmp, "index.db"), cfg, lib, nil)
	ctx := context.Background()
	if err := ix.begin(ctx, ix.Roots(), false); err != nil {
		t.Fatal(err)
	}
	if ix.Status().Chunks < 41 {
		t.Fatalf("expected both files indexed, got %d chunks", ix.Status().Chunks)
	}
	hits, err := ix.Query(ctx, needle, 5)
	check(err)
	if len(hits) == 0 || hits[0].Path != note || hits[0].Match != "keyword" {
		t.Fatalf("exact keyword hit lost to chunk-heavy file: %+v", hits)
	}
}

func TestClassify(t *testing.T) {
	cases := map[string]string{
		"notes.md": KindDocument, "REPORT.PDF": KindDocument, "song.MP3": KindAudio,
		"movie.mkv": KindVideo, "photo.heic": KindImage, "data.xlsx": KindDocument,
		".pdf": KindDocument,
	}
	for name, want := range cases {
		if got := classify(filepath.Ext(name)); got != want {
			t.Errorf("classify(%q) = %q, want %q", name, got, want)
		}
	}
}

// stubEmbeddings answers deterministic 8-dim vectors (bag-of-character
// hashing) so ranking is stable without a model.
func stubEmbeddings() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []string `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		out := make([]map[string]any, 0, len(body.Input))
		for i, s := range body.Input {
			v := make([]float64, 8)
			for _, c := range s {
				v[int(c)%8] += 1
			}
			out = append(out, map[string]any{"index": i, "embedding": v})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": out})
	}))
}

func writeTree(t *testing.T) string {
	dir := t.TempDir()
	root := filepath.Join(dir, "share")
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"meeting-notes.md":  "# Meeting\nThe backup retention policy is 30 days.",
		"sub/季度报告.txt":      "Q3 revenue grew 12% quarter over quarter.",
		"年度总结会议录音.mp3":      "fake-audio-bytes",
		"holiday-photo.jpg": "fake-image-bytes",
		"spreadsheet.xlsx":  "fake-xlsx-bytes",
		"sub/.hidden.txt":   "secret",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func waitForScan(t *testing.T, ix *Indexer, baseline int64) int64 {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cur := ix.Scans.Load(); cur > baseline {
			return cur
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("scan did not finish in time")
	return ix.Scans.Load()
}

func saveRoots(t *testing.T, path, root string) {
	t.Helper()
	data, err := json.Marshal(library.Roots{Paths: []string{root}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanManifestWithoutModel(t *testing.T) {
	root := writeTree(t)
	tmp := t.TempDir()
	libPath := filepath.Join(tmp, "library.json")
	saveRoots(t, libPath, root)

	ix := New(filepath.Join(tmp, "search.db"), filepath.Join(tmp, "embed.cfg.json"), libPath, nil)
	if err := ix.StartFolders(ix.Roots()); err != nil {
		t.Fatal(err)
	}
	waitForScan(t, ix, 0)

	rows, err := ix.ListFiles("", "", 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("manifest-only files visible: %v", rows)
	}
	if n, err := ix.CountFiles("", ""); err != nil || n != 0 {
		t.Fatalf("total %d: %v", n, err)
	}
	if kinds, err := ix.CountByKind(); err != nil || len(kinds) != 0 {
		t.Fatalf("badges %v: %v", kinds, err)
	}
	if hits, err := ix.Query(context.Background(), "meeting-notes", 5); err != nil || len(hits) != 0 {
		t.Fatalf("unindexed hits %v: %v", hits, err)
	}
	counts := ix.Status().Kinds
	if counts[KindDocument] != 3 || counts[KindAudio] != 1 || counts[KindImage] != 1 {
		t.Errorf("counts = %v", counts)
	}
}

// fakeTOSFiles serves a /Volume1 share over the file manager API the way the
// real TOS does: local walk fails (no such directory on the test machine),
// so the scan must fall back to the delegated TOS session.
func fakeTOSFiles(t *testing.T) *httptest.Server {
	tree := map[string]string{"/Volume1/share": "", "/Volume1/share/notes.md": "# 季度总结\n备份策略与归档流程说明。"}
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/fileManage/list", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("path") == "" {
			w.Write([]byte(`{"code":false}`))
			return
		}
		dir := r.URL.Query().Get("path")
		out := []map[string]any{}
		for p := range tree {
			if p == dir {
				continue
			}
			if path.Dir(p) != dir {
				continue
			}
			isDir := tree[p] == ""
			e := map[string]any{
				"name": path.Base(p), "path": p,
				"f_type": map[bool]string{true: "folder", false: "file"}[isDir],
				"size":   0, "m_time_stamp": 1796700000, "hidden": false,
			}
			if !isDir {
				e["size"] = 42
			}
			out = append(out, e)
		}
		w.Write([]byte(`{"code":true,"data":{"total":` + itoa(len(out)) + `,"data":` + mustJSON(out) + `}}`))
	})
	mux.HandleFunc("/v2/fileManage/fileDownload", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Query().Get("paths")
		body, ok := tree[p]
		if !ok || body == "" {
			w.Write([]byte(`{"code":false,"msg":"download path not found"}`))
			return
		}
		w.Write([]byte(body))
	})
	return httptest.NewServer(mux)
}

func itoa(n int) string { return strconv.Itoa(n) }

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func TestScanViaTosSession(t *testing.T) {
	tmp := t.TempDir()
	libPath := filepath.Join(tmp, "library.json")
	saveRoots(t, libPath, "/Volume1/share") // does not exist locally

	tos := fakeTOSFiles(t)
	cfgPath := filepath.Join(tmp, "embed.cfg.json")
	if err := os.WriteFile(cfgPath,
		[]byte(`{"base_url":"`+stubEmbeddings().URL+`","model":"stub-embed"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sessPath := filepath.Join(tmp, "tos.session.json")
	// SaveSession stamps CapturedAt; LoadSession ignores stale captures.
	if err := library.SaveSession(sessPath, library.Session{Cookie: "TMSESSNAME=x", Base: tos.URL}); err != nil {
		t.Fatal(err)
	}

	ix := New(filepath.Join(tmp, "search.db"), cfgPath, libPath, nil)
	ix.SetSessionPath(sessPath)
	if err := ix.StartFolders(ix.Roots()); err != nil {
		t.Fatal(err)
	}
	waitForScan(t, ix, 0)

	rows, err := ix.ListFiles("", "", 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Name != "notes.md" || rows[0].Kind != KindDocument {
		t.Fatalf("api-walk manifest = %+v, lastErr=%q", rows, ix.LastErr.Load())
	}
	if ix.LastErr.Load() != "" {
		t.Errorf("last_error = %q, want empty", ix.LastErr.Load())
	}
	// content was read through the API and embedded
	hits, err := ix.Query(context.Background(), "备份策略", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || !strings.Contains(hits[0].Path, "notes.md") {
		t.Errorf("api-walk content search failed, got %+v", hits)
	}
}

func TestScanEmbedsAndRemovesStale(t *testing.T) {
	root := writeTree(t)
	tmp := t.TempDir()
	libPath := filepath.Join(tmp, "library.json")
	saveRoots(t, libPath, root)

	emb := stubEmbeddings()
	defer emb.Close()
	cfgPath := filepath.Join(tmp, "embed.cfg.json")
	if err := os.WriteFile(cfgPath,
		[]byte(`{"base_url":"`+emb.URL+`","model":"stub-embed"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	ix := New(filepath.Join(tmp, "search.db"), cfgPath, libPath, nil)
	if err := ix.StartFolders(ix.Roots()); err != nil {
		t.Fatal(err)
	}
	waitForScan(t, ix, 0)

	st, done, err := ix.openStore()
	if err != nil {
		t.Fatal(err)
	}
	n, err := st.Count()
	done()
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Fatal("no chunks embedded")
	}

	// semantic hit on document content
	hits, err := ix.Query(context.Background(), "backup retention policy", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || !strings.Contains(hits[0].Path, "meeting-notes.md") {
		t.Errorf("top hit should be meeting-notes.md, got %+v", hits)
	}
	// media matched by file name
	hits, err = ix.Query(context.Background(), "年度总结会议录音", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || !strings.Contains(hits[0].Path, "年度总结会议录音.mp3") {
		t.Errorf("media name match failed, got %+v", hits)
	}

	// remove one file → manifest and chunks both drop it
	if err := os.Remove(filepath.Join(root, "meeting-notes.md")); err != nil {
		t.Fatal(err)
	}
	gen := ix.Scans.Load()
	if err := ix.StartFolders(ix.Roots()); err != nil {
		t.Fatal(err)
	}
	waitForScan(t, ix, gen)
	rows, _ := ix.ListFiles("", "", 100, 0)
	for _, r := range rows {
		if strings.Contains(r.Path, "meeting-notes.md") {
			t.Errorf("removed file still in manifest: %+v", rows)
		}
	}
}
