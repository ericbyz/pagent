package nasfs

import (
	"os"
	"path/filepath"
	"testing"
)

func setup(t *testing.T) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	share := filepath.Join(dir, "share")
	if err := os.MkdirAll(filepath.Join(share, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(share, "docs", "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	return NewService(filepath.Join(dir, "workspace"), []Root{{Path: share, Mode: "ro"}}), share
}

func TestFenceReads(t *testing.T) {
	s, share := setup(t)
	entries, err := s.List("/Volume1/whatever") // not fenced
	if err == nil {
		t.Fatalf("unfenced path allowed: %v", entries)
	}
	// the share dir itself is whatever the caller passes; use the temp share
	entries, err = s.List(share)
	if err != nil {
		t.Fatalf("List share: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "docs" || !entries[0].IsDir {
		t.Fatalf("entries = %+v", entries)
	}
	content, size, err := s.Read(share + "/docs/a.txt")
	if err != nil || content != "hello" || size != 5 {
		t.Fatalf("Read = %q %d %v", content, size, err)
	}
}

func TestFenceWritesBlockedOnReadOnlyRoot(t *testing.T) {
	s, share := setup(t)
	p := share + "/new.txt"
	if err := s.Write(p, "x", false); err == nil {
		t.Fatal("write into ro root allowed")
	}
	if err := s.Remove(share + "/docs/a.txt"); err == nil {
		t.Fatal("remove in ro root allowed")
	}
	if err := s.Move(share+"/docs/a.txt", share+"/docs/b.txt"); err == nil {
		t.Fatal("move into ro root allowed")
	}
}

func TestWriteAndRemoveInWorkdir(t *testing.T) {
	s, _ := setup(t)
	p := s.workDir + "/notes/x.txt"
	if err := s.Write(p, "one", false); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := s.Write(p, "two", false); err == nil {
		t.Fatal("overwrite without overwrite flag allowed")
	}
	if err := s.Write(p, "two", true); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if err := s.Remove(p); err != nil {
		t.Fatalf("Remove: %v", err)
	}
}

func TestRemoveNonEmptyDirRefused(t *testing.T) {
	s, share := setup(t)
	// build a populated dir inside a writable fence
	svc := NewService(s.workDir, nil)
	if err := svc.Write(svc.workDir+"/d/a.txt", "x", false); err != nil {
		t.Fatal(err)
	}
	if err := svc.Remove(svc.workDir + "/d"); err == nil {
		t.Fatal("removing non-empty dir allowed")
	}
	if err := svc.Remove(share + "/docs"); err == nil {
		t.Fatal("removing non-empty dir in ro root allowed")
	}
}

func TestMoveFence(t *testing.T) {
	s, share := setup(t)
	if err := s.Write(s.workDir+"/a.txt", "x", false); err != nil {
		t.Fatal(err)
	}
	if err := s.Move(s.workDir+"/a.txt", share+"/a.txt"); err == nil {
		t.Fatal("move into ro root allowed")
	}
	if err := s.Move(s.workDir+"/a.txt", s.workDir+"/b.txt"); err != nil {
		t.Fatalf("move inside workdir: %v", err)
	}
}
