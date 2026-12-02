package modelcfg

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestLoadMissingReturnsZeroConfig(t *testing.T) {
	c, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Valid() {
		t.Errorf("zero config should not be valid")
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "models.cfg.json")
	in := Config{BaseURL: "http://10.0.0.2:8000/v1", APIKey: "sk-x", Model: "qwen3-32b"}
	if err := Save(path, in); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		// NTFS/Windows does not preserve POSIX mode bits faithfully
		if runtime.GOOS != "windows" {
			t.Fatalf("perm = %v, want 0600", fi.Mode().Perm())
		}
	}
	out, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if out != in {
		t.Errorf("round trip mismatch: %+v != %+v", out, in)
	}
}

func TestWritePiModels(t *testing.T) {
	dir := t.TempDir()
	ok, err := WritePiModels(dir, "pagent", Config{})
	if err != nil || ok {
		t.Fatalf("WritePiModels with invalid config: ok=%v err=%v", ok, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "models.json")); !os.IsNotExist(err) {
		t.Errorf("stale models.json should be removed for invalid config")
	}

	ok, err = WritePiModels(dir, "pagent", Config{
		BaseURL: "http://10.0.0.2:8000/v1", APIKey: "$MY_KEY", Model: "qwen3",
	})
	if err != nil || !ok {
		t.Fatalf("WritePiModels: ok=%v err=%v", ok, err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "models.json"))
	s := string(data)
	for _, want := range []string{`"baseUrl": "http://10.0.0.2:8000/v1"`, `"apiKey": "$MY_KEY"`,
		`"id": "qwen3"`, `"api": "openai-completions"`, `"contextWindow": 128000`} {
		if !strings.Contains(s, want) {
			t.Errorf("models.json missing %s\ngot: %s", want, s)
		}
	}
}
