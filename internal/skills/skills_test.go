package skills

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

func writeZip(t *testing.T, path string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := zip.NewWriter(f)
	for name, content := range files {
		fh, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fh.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestInstallAndListAndRemove(t *testing.T) {
	builtin := t.TempDir()
	installed := t.TempDir()
	zip1 := filepath.Join(t.TempDir(), "demo.zip")
	writeZip(t, zip1, map[string]string{
		"SKILL.md":       "---\nname: demo-skill\ndescription: Demo\n---\n# demo",
		"scripts/run.sh": "echo hi",
	})
	info, err := Install(zip1, installed)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if info.Name != "demo-skill" || info.Builtin {
		t.Fatalf("info = %+v", info)
	}
	if _, err := os.Stat(filepath.Join(installed, "demo-skill", "scripts", "run.sh")); err != nil {
		t.Fatalf("nested file missing: %v", err)
	}

	// install over an existing name replaces it
	zip2 := filepath.Join(t.TempDir(), "demo2.zip")
	writeZip(t, zip2, map[string]string{
		"SKILL.md": "---\nname: demo-skill\ndescription: v2\n---\n# demo2",
	})
	info2, err := Install(zip2, installed)
	if err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if info2.Description != "v2" {
		t.Fatalf("reinstall desc = %q", info2.Description)
	}

	// builtin collides: installed layer wins
	os.MkdirAll(filepath.Join(builtin, "demo-skill"), 0o755)
	os.WriteFile(filepath.Join(builtin, "demo-skill", "SKILL.md"),
		[]byte("---\nname: demo-skill\ndescription: builtin\n---\nx"), 0o644)
	list := List(builtin, installed)
	if len(list) != 1 || list[0].Builtin || list[0].Description != "v2" {
		t.Fatalf("list = %+v", list)
	}

	if err := Remove(installed, "demo-skill"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if list = List(builtin, installed); len(list) != 1 || !list[0].Builtin {
		t.Fatalf("after remove: %+v", list)
	}
}

func TestInstallRejectsBadZip(t *testing.T) {
	installed := t.TempDir()
	// no SKILL.md
	bad := filepath.Join(t.TempDir(), "bad.zip")
	writeZip(t, bad, map[string]string{"x.txt": "x"})
	if _, err := Install(bad, installed); err == nil {
		t.Fatal("zip without SKILL.md accepted")
	}
	// traversal entry
	evil := filepath.Join(t.TempDir(), "evil.zip")
	f, _ := os.Create(evil)
	w := zip.NewWriter(f)
	fh, _ := w.Create("../evil.txt")
	fh.Write([]byte("x"))
	w.Close()
	f.Close()
	if _, err := Install(evil, installed); err == nil {
		t.Fatal("traversal zip accepted")
	}
	entries, _ := os.ReadDir(installed)
	for _, e := range entries {
		if e.Name() == "evil.txt" {
			t.Fatal("traversal file written outside")
		}
	}
}

func TestRemoveRejectsUnknown(t *testing.T) {
	if err := Remove(t.TempDir(), "nope"); err == nil {
		t.Fatal("unknown skill removal succeeded")
	}
	if err := Remove(t.TempDir(), "../escape"); err == nil {
		t.Fatal("path traversal name accepted")
	}
}
