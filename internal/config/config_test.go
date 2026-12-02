package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadMissingFileUsesDefaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != DefaultPort || cfg.DataDir != DefaultDataDir {
		t.Errorf("cfg = %+v, want port %d and data dir %s", cfg, DefaultPort, DefaultDataDir)
	}
}

func TestLoadReadsFileAndEnvOverrides(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"port": 19000, "data_dir": "/tmp/pagent-test"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Port != 19000 || cfg.DataDir != "/tmp/pagent-test" {
		t.Fatalf("cfg = %+v, want values from file", cfg)
	}

	t.Setenv("PAGENT_PORT", "19001")
	cfg, err = Load(path)
	if err != nil {
		t.Fatalf("Load with PAGENT_PORT: %v", err)
	}
	if cfg.Port != 19001 {
		t.Errorf("Port = %d, want 19001 from PAGENT_PORT", cfg.Port)
	}
}

func TestLoadRejectsInvalidPort(t *testing.T) {
	for _, port := range []string{"0", "70000", "abc"} {
		t.Setenv("PAGENT_PORT", port)
		if _, err := Load(""); err == nil {
			t.Errorf("Load with PAGENT_PORT=%q succeeded, want error", port)
		}
	}
}
