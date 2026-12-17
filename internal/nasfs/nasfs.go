// Package fs exposes controlled file operations over the NAS, enforcing a
// path fence: the managed workdir is read-write, configured shared roots
// are read-only unless marked rw, and everything else is denied.
package nasfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Root is one fenced tree.
type Root struct {
	Path string `json:"path"` // absolute directory
	Mode string `json:"mode"` // "ro" | "rw"
}

// Service answers file operations inside the fence.
type Service struct {
	mu      sync.RWMutex
	workDir string
	roots   []Root
}

// NewService builds a fence around workDir (read-write) plus extra roots.
// Paths are cleaned; the workdir always wins as "rw".
func NewService(workDir string, roots []Root) *Service {
	return &Service{workDir: workDir, roots: normalize(workDir, roots)}
}

// normalize cleans and dedups roots with the workdir first, longest prefix
// first, so /Volume1/x resolves before /Volume1. POSIX-absolute roots
// (TOS shares) are accepted regardless of the host OS.
func normalize(workDir string, roots []Root) []Root {
	cleaned := []Root{{Path: workDir, Mode: "rw"}}
	seen := map[string]bool{workDir: true}
	for _, r := range roots {
		if strings.HasPrefix(r.Path, "/") {
			r.Path = strings.TrimRight(r.Path, "/")
			if r.Path == "" {
				continue
			}
		} else {
			r.Path = filepath.Clean(r.Path)
			if !filepath.IsAbs(r.Path) {
				continue
			}
		}
		if r.Mode != "rw" {
			r.Mode = "ro"
		}
		if seen[r.Path] {
			continue
		}
		seen[r.Path] = true
		cleaned = append(cleaned, r)
	}
	sort.Slice(cleaned, func(i, j int) bool {
		a, b := cleaned[i].Path, cleaned[j].Path
		if len(a) != len(b) {
			return len(a) > len(b)
		}
		return a < b
	})
	return cleaned
}

// SetRoots atomically swaps the extra (non-workdir) fence roots. The library
// page calls it when the user picks shared folders, so agent file tools can
// read the newly selected trees without a restart.
func (s *Service) SetRoots(roots []Root) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.roots = normalize(s.workDir, roots)
}

// Roots returns a copy of the current fence roots.
func (s *Service) Roots() []Root {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Root, len(s.roots))
	copy(out, s.roots)
	return out
}

// resolve maps an absolute user path to (root, subpath). Errors when the
// path escapes every fenced root. Symlink resolution must stay inside the
// root too (SEC-5): a link inside a read-only share pointing at /etc must
// not become readable through the fence.
func (s *Service) resolve(path string) (Root, string, error) {
	p := filepath.Clean(path)
	if !filepath.IsAbs(p) {
		return Root{}, "", fmt.Errorf("path must be absolute: %s", path)
	}
	for _, r := range s.Roots() {
		if within(p, r.Path) {
			if err := s.symlinkEscape(p, r.Path); err != nil {
				return Root{}, "", err
			}
			return r, p, nil
		}
	}
	return Root{}, "", fmt.Errorf("path outside managed roots: %s", p)
}

// symlinkEscape verifies that p's symlink resolution stays within root.
// Components that do not exist yet (writes, mkdir) cannot hide a link, so
// comparing the deepest existing real ancestors of both sides is exact.
func (s *Service) symlinkEscape(p, root string) error {
	realP, err := deepestExistingReal(p)
	if err != nil {
		return err
	}
	realRoot, err := deepestExistingReal(root)
	if err != nil {
		realRoot = root // root itself gone: the actual op will fail anyway
	}
	if realP == realRoot || realP == root || within(realP, realRoot) || within(realP, root) {
		return nil
	}
	return fmt.Errorf("path resolves outside the managed root via symlink: %s", p)
}

// deepestExistingReal resolves symlinks and returns the real path of the
// deepest ancestor of p that exists (p itself when it exists).
func deepestExistingReal(p string) (string, error) {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real, nil
	}
	dir := filepath.Dir(filepath.Clean(p))
	for {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return real, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("path not accessible: %s", p)
		}
		dir = parent
	}
}

func within(p, base string) bool {
	if p == base {
		return true
	}
	return strings.HasPrefix(p, base+string(os.PathSeparator))
}

func (s *Service) writable(p string) error {
	r, _, err := s.resolve(p)
	if err != nil {
		return err
	}
	if r.Mode != "rw" {
		return fmt.Errorf("%s is read-only (write operations are limited to %s)", r.Path, s.workDir)
	}
	return nil
}

// Entry is one directory listing row.
type Entry struct {
	Name    string `json:"name"`
	IsDir   bool   `json:"is_dir"`
	Size    int64  `json:"size"`
	ModTime int64  `json:"mtime"` // unix millis
}

const maxReadSize = 1 << 20 // 1 MiB

// List returns the entries of a fenced directory.
func (s *Service) List(path string) ([]Entry, error) {
	_, sub, err := s.resolve(path)
	if err != nil {
		return nil, err
	}
	dirEntries, err := os.ReadDir(sub)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(dirEntries))
	for _, e := range dirEntries {
		entry := Entry{Name: e.Name(), IsDir: e.IsDir()}
		if info, err := e.Info(); err == nil {
			entry.Size = info.Size()
			entry.ModTime = info.ModTime().UnixMilli()
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// ReadRange returns up to length bytes of a text file starting at offset
// (one window per call, max 1 MiB). total is the full file size so callers
// can page through large files (SEC-4: the built-in read tool is off, this
// is the agent's ranged read).
func (s *Service) ReadRange(path string, offset, length int64) (string, int64, error) {
	_, sub, err := s.resolve(path)
	if err != nil {
		return "", 0, err
	}
	info, err := os.Stat(sub)
	if err != nil {
		return "", 0, err
	}
	if info.IsDir() {
		return "", 0, fmt.Errorf("%s is a directory", path)
	}
	if offset < 0 {
		offset = 0
	}
	if offset >= info.Size() {
		return "", info.Size(), nil
	}
	if length <= 0 || length > maxReadSize {
		length = maxReadSize
	}
	if rest := info.Size() - offset; rest < length {
		length = rest
	}
	f, err := os.Open(sub)
	if err != nil {
		return "", info.Size(), err
	}
	defer f.Close()
	buf := make([]byte, length)
	if _, err := io.ReadFull(io.NewSectionReader(f, offset, length), buf); err != nil && err != io.ErrUnexpectedEOF {
		return "", info.Size(), err
	}
	return string(buf), info.Size(), nil
}

// Read returns a text file's contents (bounded).
func (s *Service) Read(path string) (string, int64, error) {
	_, sub, err := s.resolve(path)
	if err != nil {
		return "", 0, err
	}
	info, err := os.Stat(sub)
	if err != nil {
		return "", 0, err
	}
	if info.IsDir() {
		return "", 0, fmt.Errorf("%s is a directory", path)
	}
	if info.Size() > maxReadSize {
		return "", info.Size(), fmt.Errorf("file larger than 1 MiB (%d bytes); read it in ranges via bash", info.Size())
	}
	data, err := os.ReadFile(sub)
	if err != nil {
		return "", 0, err
	}
	return string(data), info.Size(), nil
}

// Write creates or overwrites a text file inside a writable root.
func (s *Service) Write(path, content string, overwrite bool) error {
	return s.WriteBytes(path, []byte(content), overwrite)
}

// WriteBytes creates or overwrites a file with raw bytes inside a writable
// root (uploads).
func (s *Service) WriteBytes(path string, data []byte, overwrite bool) error {
	if err := s.writable(path); err != nil {
		return err
	}
	sub := filepath.Clean(path)
	if _, err := os.Stat(sub); err == nil && !overwrite {
		return fmt.Errorf("%s already exists (set overwrite to replace it)", path)
	}
	if err := os.MkdirAll(filepath.Dir(sub), 0o755); err != nil {
		return err
	}
	return os.WriteFile(sub, data, 0o644)
}

// Download opens a fenced file for streaming. The caller owns closing.
func (s *Service) Download(path string) (*os.File, int64, error) {
	_, sub, err := s.resolve(path)
	if err != nil {
		return nil, 0, err
	}
	info, err := os.Stat(sub)
	if err != nil {
		return nil, 0, err
	}
	if info.IsDir() {
		return nil, 0, fmt.Errorf("%s is a directory", path)
	}
	f, err := os.Open(sub)
	if err != nil {
		return nil, 0, err
	}
	return f, info.Size(), nil
}

// Mkdir creates a directory (with parents) inside a writable root.
func (s *Service) Mkdir(path string) error {
	if err := s.writable(path); err != nil {
		return err
	}
	return os.MkdirAll(filepath.Clean(path), 0o755)
}

// Move renames or relocates a path. Both endpoints must be writable (SEC-5:
// moving out of a read-only share would delete the source) and must stay
// inside the fence.
func (s *Service) Move(from, to string) error {
	if err := s.writable(from); err != nil {
		return err
	}
	if err := s.writable(to); err != nil {
		return err
	}
	fromC, toC := filepath.Clean(from), filepath.Clean(to)
	if within(toC, fromC) {
		return fmt.Errorf("cannot move %s into itself", from)
	}
	if _, err := os.Stat(fromC); err != nil {
		return err
	}
	if _, err := os.Lstat(toC); err == nil {
		return fmt.Errorf("%s already exists", to)
	}
	return os.Rename(fromC, toC)
}

// Remove deletes one file or an empty directory. Recursive deletion of
// directories with content is refused on purpose: the agent should empty
// them file by file so every removal gets confirmed.
func (s *Service) Remove(path string) error {
	if err := s.writable(path); err != nil {
		return err
	}
	sub := filepath.Clean(path)
	if sub == filepath.Clean(s.workDir) {
		return fmt.Errorf("refusing to remove the managed workdir itself")
	}
	info, err := os.Stat(sub)
	if err != nil {
		return err
	}
	if info.IsDir() {
		children, err := os.ReadDir(sub)
		if err != nil {
			return err
		}
		if len(children) > 0 {
			return fmt.Errorf("directory not empty (%d entries); delete files individually first", len(children))
		}
		return os.Remove(sub)
	}
	return os.Remove(sub)
}

// Usage reports disk statistics for a fenced root.
type Usage struct {
	Total uint64 `json:"total"`
	Free  uint64 `json:"free"`
}

// Usage reports total/free bytes of the filesystem containing path.
func (s *Service) Usage(path string) (Usage, error) {
	_, sub, err := s.resolve(path)
	if err != nil {
		return Usage{}, err
	}
	if _, err := os.Stat(sub); err != nil {
		return Usage{}, err
	}
	return statfs(sub)
}

// SearchHit is one text match.
type SearchHit struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

// Search walks a fenced root and returns case-insensitive substring matches,
// skipping binaries, hidden dirs, node_modules and files over 1 MiB. The
// walk honours ctx and stops at a file/byte budget so one query cannot pin
// the disk (SEC-5/Q-4); results up to that point are returned. At most
// maxHits results.
func (s *Service) Search(ctx context.Context, path, query string, maxHits int) ([]SearchHit, error) {
	_, sub, err := s.resolve(path)
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(query)
	if q == "" {
		return nil, fmt.Errorf("empty query")
	}
	var hits []SearchHit
	scanned := 0
	var scannedBytes int64
	skipDir := func(name string) bool {
		return strings.HasPrefix(name, ".") || name == "node_modules" || name == "@eaDir"
	}
	err = filepath.WalkDir(sub, func(p string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			return nil // unreadable entries are skipped, not fatal
		}
		if d.IsDir() {
			if p != sub && skipDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if scanned >= searchMaxFiles || scannedBytes >= searchMaxBytes {
			return errSearchBudget
		}
		info, err := d.Info()
		if err != nil || info.Size() > maxReadSize {
			return nil
		}
		scanned++
		scannedBytes += info.Size()
		data, err := os.ReadFile(p)
		if err != nil || strings.ContainsRune(string(data[:min(len(data), 8000)]), 0) {
			return nil // binary-ish
		}
		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			if strings.Contains(strings.ToLower(line), q) {
				text := strings.TrimSpace(line)
				if len(text) > 300 {
					text = text[:300] + "…"
				}
				hits = append(hits, SearchHit{Path: p, Line: i + 1, Text: text})
				if len(hits) >= maxHits {
					return errHitLimit
				}
			}
		}
		return nil
	})
	switch {
	case errors.Is(err, errHitLimit), errors.Is(err, errSearchBudget):
		err = nil // partial results are the answer
	case ctx.Err() != nil:
		err = ctx.Err()
	default:
	}
	return hits, err
}

// errHitLimit stops the walk once enough hits were collected.
var errHitLimit = errors.New("search hit limit")

// errSearchBudget stops the walk after the file/byte budget.
var errSearchBudget = errors.New("search budget exhausted")

const (
	searchMaxFiles = 4000
	searchMaxBytes = 64 << 20
)

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
