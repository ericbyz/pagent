// Package library manages the user's selected shared folders for the AI
// library: which TOS shares get indexed for semantic search and exposed to
// the agent's file tools (read-only).
package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Roots is the persisted selection. Paths are absolute, as returned by the
// TOS shared-folder list (/mnt_path).
type Roots struct {
	Paths []string `json:"roots"`
}

// Load reads the selection; a missing file means "nothing selected yet".
func Load(path string) (Roots, error) {
	var r Roots
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("parse %s: %w", path, err)
	}
	return r, nil
}

// Save writes the selection atomically.
func Save(path string, r Roots) error {
	clean := make([]string, 0, len(r.Paths))
	seen := map[string]bool{}
	for _, p := range r.Paths {
		// POSIX-absolute (TOS shares); drive-letter paths pass too so a
		// Windows dev build can index a local tree
		p = filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(p))))
		abs := strings.HasPrefix(p, "/") ||
			(len(p) >= 2 && p[1] == ':' &&
				((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')))
		if !abs || seen[p] {
			continue
		}
		seen[p] = true
		clean = append(clean, p)
	}
	data, err := json.MarshalIndent(Roots{Paths: clean}, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
