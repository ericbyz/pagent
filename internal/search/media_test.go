package search

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMediaUpgrade(t *testing.T) {
	root := t.TempDir()
	db, err := Open(filepath.Join(root, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	path := filepath.Join(root, "recording.wav")
	if err := db.UpsertFiles([]FileRow{{Path: path, Name: "recording.wav", Kind: KindAudio, MTime: 1}}); err != nil {
		t.Fatal(err)
	}
	chunks := []Chunk{{Path: path, MTime: 1, Text: "recording", Vec: []float32{1}}}
	if err := db.UpsertPath(chunks); err != nil {
		t.Fatal(err)
	}
	known, err := db.KnownMtimes(true)
	if err != nil || len(known) != 0 {
		t.Fatalf("skipped filename-only media: %v %v", known, err)
	}
	text := "[00:00 语音] 测试"
	if err := db.replacePath(chunks, &text); err != nil {
		t.Fatal(err)
	}
	known, err = db.KnownMtimes(true)
	if err != nil || known[path] != 1 {
		t.Fatalf("missing extracted recording: %v %v", known, err)
	}
	if err := db.DeletePaths([]string{path}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.db.QueryRow("SELECT count(*) FROM media_text").Scan(&count); err != nil || count != 0 {
		t.Fatal("stale transcript")
	}
}

// Run with a dedicated fixture folder on a NAS with local models installed.
func TestDeviceMedia(t *testing.T) {
	root := os.Getenv("PAGENT_MEDIA_FIXTURES")
	if root == "" {
		t.Skip("requires NAS media models and fixtures")
	}
	tmp := t.TempDir()
	lib := filepath.Join(tmp, "library.json")
	saveRoots(t, lib, root)
	cfg := filepath.Join(tmp, "embed.json")
	if err := os.WriteFile(cfg, []byte(`{"base_url":"http://127.0.0.1:18261/v1","model":"bge-small-zh-v1.5"}`), 0600); err != nil {
		t.Fatal(err)
	}
	ix := New(filepath.Join(tmp, "index.db"), cfg, lib, nil)
	for _, media := range []bool{false, true, true} {
		if err := ix.start(context.Background(), ix.Roots(), false, MediaOptions{Enabled: media}); err != nil {
			t.Fatal(err)
		}
		progress := ix.Status().Progress
		t.Logf("media=%v processed=%d skipped=%d elapsed=%ds", media, progress.MediaDone, progress.Skipped, progress.Elapsed)
		if progress.Failed > 0 || progress.Total != 4 {
			t.Fatalf("%+v", progress)
		}
		if !media {
			continue
		}
		for name, needle := range map[string]string{"test.png": "TOS-7788", "zh.wav": "早上", "test.mp4": "TOS-7788", "dog.jpg": "萨摩耶"} {
			path := filepath.Join(root, name)
			text, err := ix.MediaText(path)
			if err != nil || !strings.Contains(text, needle) || name == "test.mp4" && !strings.Contains(text, "语音") {
				t.Fatalf("%s %s %v", name, text, err)
			}
			hits, err := ix.Query(context.Background(), needle, 10)
			found := false
			for _, h := range hits {
				if h.Path == path && h.Match == "keyword" {
					found = true
				}
			}
			if err != nil || !found {
				t.Fatalf("%s retrieval failed: %v", name, err)
			}
		}
	}
	if ix.Status().Progress.Skipped != 4 {
		t.Fatal("unchanged media should be skipped")
	}
}

func TestWorkerStream(t *testing.T) {
	var steps []MediaStep
	update := func(s MediaStep) { steps = append(steps, s) }
	got, err := readMedia(strings.NewReader(`{"stage":"video","done":0,"total":2}
{"stage":"speech","done":1,"total":1}
["a","b"]`), update)
	if err != nil || got != "a\nb" || len(steps) != 2 || steps[1].Done != 1 {
		t.Fatal(got, steps, err)
	}
	if _, err = readMedia(strings.NewReader("{}"), update); err == nil {
		t.Fatal("accepted truncated stream")
	}
}
