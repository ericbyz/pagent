package search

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

	"github.com/ericbyz/pagent/internal/library"
)

func TestClassify(t *testing.T) {
	cases := map[string]string{
		"notes.md": KindDocument, "REPORT.PDF": KindDocument, "song.MP3": KindAudio,
		"movie.mkv": KindVideo, "photo.heic": KindImage, "data.xlsx": "",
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
		"meeting-notes.md":         "# Meeting\nThe backup retention policy is 30 days.",
		"sub/季度报告.txt":            "Q3 revenue grew 12% quarter over quarter.",
		"年度总结会议录音.mp3":             "fake-audio-bytes",
		"holiday-photo.jpg":        "fake-image-bytes",
		"ignored-spreadsheet.xlsx": "fake-xlsx-bytes",
		"sub/.hidden.txt":          "secret",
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
	ix.Reindex()
	waitForScan(t, ix, 0)

	rows, err := ix.ListFiles("", "", 100, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range rows {
		got[r.Name] = r.Kind
	}
	for name, want := range map[string]string{
		"meeting-notes.md": KindDocument, "季度报告.txt": KindDocument,
		"年度总结会议录音.mp3": KindAudio, "holiday-photo.jpg": KindImage,
	} {
		if got[name] != want {
			t.Errorf("manifest[%q] = %q, want %q", name, got[name], want)
		}
	}
	if _, ok := got["ignored-spreadsheet.xlsx"]; ok {
		t.Error("xlsx should not be listed (unknown extension)")
	}
	if _, ok := got[".hidden.txt"]; ok {
		t.Error("dotfiles must be skipped")
	}
	counts, _ := ix.CountByKind()
	if counts[KindDocument] != 2 || counts[KindAudio] != 1 || counts[KindImage] != 1 {
		t.Errorf("counts = %v", counts)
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
	ix.Reindex()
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
	ix.Reindex()
	waitForScan(t, ix, gen)
	rows, _ := ix.ListFiles("", "", 100, 0)
	for _, r := range rows {
		if strings.Contains(r.Path, "meeting-notes.md") {
			t.Errorf("removed file still in manifest: %+v", rows)
		}
	}
}
