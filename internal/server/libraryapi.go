package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/nasfs"
	"github.com/ericbyz/pagent/internal/search"
	"github.com/ericbyz/pagent/internal/tosbridge"
)

// SetLibraryPath points the server at the library roots state file
// (data/library.json). Called by cmd/pagent before Run.
func (s *Server) SetLibraryPath(path string) { s.libraryPath = path }

// SetSessionPath points the server at the delegated TOS session file
// (data/tos.session.json). Called by cmd/pagent before Run.
func (s *Server) SetSessionPath(path string) { s.sessionPath = path }

// stripSessionCookie removes pagent's own session cookie from a Cookie
// header: only TOS's own cookies belong in delegated captures and forwards.
func stripSessionCookie(header string) string {
	if header == "" {
		return ""
	}
	var keep []string
	for _, part := range strings.Split(header, ";") {
		name := strings.TrimSpace(strings.SplitN(part, "=", 2)[0])
		if name == sessionCookie || name == "" {
			continue
		}
		keep = append(keep, strings.TrimSpace(part))
	}
	return strings.Join(keep, "; ")
}

// captureSession stores the browser's TOS session cookies so background
// scans can walk TOS-managed volumes as the logged-in user. Only persisted
// after a verified-working passthrough (the shares listed fine).
func (s *Server) captureSession(r *http.Request) {
	ck := stripSessionCookie(r.Header.Get("Cookie"))
	if ck == "" {
		return
	}
	if err := library.SaveSession(s.sessionPath, library.Session{
		Cookie: ck, Base: s.tosBaseURL(),
	}); err != nil {
		log.Printf("library: session capture failed: %v", err)
	}
}

// absPath reports whether p is an absolute path on any platform we run on:
// POSIX (/Volume1/x) or a Windows drive letter (C:/x).
func absPath(p string) bool {
	if p == "" || p == "/" {
		return false
	}
	if strings.HasPrefix(p, "/") {
		return true
	}
	if len(p) >= 2 && p[1] == ':' && ((p[0] >= 'A' && p[0] <= 'Z') || (p[0] >= 'a' && p[0] <= 'z')) {
		return true
	}
	return false
}

// registerLibraryRoutes wires the AI library page: shared-folder picker,
// manifest browsing and search status live here.
func (s *Server) registerLibraryRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/library", s.handleLibraryList)
	mux.HandleFunc("GET /api/library/roots", s.handleLibraryGetRoots)
	mux.HandleFunc("PUT /api/library/roots", s.handleLibraryPutRoots)
}

// tosShare is one row of the TOS shared-folder list.
type tosShare struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	Encrypted bool   `json:"encrypted"`
	Hidden    bool   `json:"hidden"`
	Selected  bool   `json:"selected"`
}

// fetchSharesForRequest lists TOS shares, trying the browser session first
// and falling back to the stored account: a stale browser cookie (or a
// curl client with none) must not block validation and listing. The bool
// reports whether the browser session itself served the request, so the
// caller only delegates sessions that actually work.
func (s *Server) fetchSharesForRequest(r *http.Request) ([]tosShare, bool, error) {
	if ck := stripSessionCookie(r.Header.Get("Cookie")); ck != "" {
		if c, err := tosbridge.NewCookieClient(s.tosBaseURL(), ck); err == nil {
			shares, err := fetchTosShares(c)
			if err == nil {
				return shares, true, nil
			}
		}
	}
	cfg := s.loadTOS()
	if !cfg.Valid() {
		return nil, false, errors.New("TOS bridge unconfigured")
	}
	c := s.tosClientFor(cfg)
	if c == nil {
		return nil, false, errors.New("TOS client unavailable")
	}
	shares, err := fetchTosShares(c)
	return shares, false, err
}

// handleLibraryGetRoots lists the TOS shared folders with the current
// selection flags, acting as the logged-in user when possible. Supports
// name/path filtering (q) and pagination (limit/offset): NASes with many
// shares must not dump hundreds of rows in one reply. Omitting limit keeps
// the full list (legacy callers).
func (s *Server) handleLibraryGetRoots(w http.ResponseWriter, r *http.Request) {
	shares, viaCookie, err := s.fetchSharesForRequest(r)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	// verified-working browser TOS session: delegate it to background scans
	if viaCookie {
		s.captureSession(r)
	}
	sel, err := library.Load(s.libraryPath)
	if err != nil {
		sel = library.Roots{}
	}
	selected := map[string]bool{}
	for _, p := range sel.Paths {
		selected[p] = true
	}
	for i := range shares {
		shares[i].Selected = selected[shares[i].Path]
	}
	if needle := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q"))); needle != "" {
		kept := shares[:0]
		for _, sh := range shares {
			if strings.Contains(strings.ToLower(sh.Name), needle) ||
				strings.Contains(strings.ToLower(sh.Path), needle) {
				kept = append(kept, sh)
			}
		}
		shares = kept
	}
	total := len(shares)
	offset := atoiDefault(r.URL.Query().Get("offset"), 0)
	limit := atoiDefault(r.URL.Query().Get("limit"), 0)
	if offset < 0 || offset > total {
		offset = 0
	}
	if limit > 0 {
		end := offset + limit
		if end > total {
			end = total
		}
		shares = shares[offset:end]
	}
	writeJSON(w, http.StatusOK, map[string]any{"configured": true, "shares": shares, "total": total})
}

// fetchTosShares calls the TOS folder list and maps it to library shares.
func fetchTosShares(client tosbridge.ClientAPI) ([]tosShare, error) {
	raw, err := client.Get("/v2/folder/list")
	if err != nil {
		return nil, err
	}
	var envelope struct {
		Code bool   `json:"code"`
		Msg  string `json:"msg"`
		Data []struct {
			Name     string `json:"folder_name"`
			MntPath  string `json:"mnt_path"`
			Hidden   int    `json:"hidden"`
			Ecryptfs int    `json:"ecryptfs"`
			Type     string `json:"type"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("unexpected TOS reply: %w", err)
	}
	if !envelope.Code {
		return nil, fmt.Errorf("TOS refused folder/list: %s", envelope.Msg)
	}
	shares := make([]tosShare, 0, len(envelope.Data))
	for _, f := range envelope.Data {
		if f.MntPath == "" {
			continue
		}
		shares = append(shares, tosShare{
			Name:      f.Name,
			Path:      f.MntPath,
			Encrypted: f.Ecryptfs != 0,
			Hidden:    f.Hidden != 0,
		})
	}
	return shares, nil
}

// handleLibraryPutRoots saves the selection, syncs the agent fence (the
// picked trees become readable read-only). Indexing is always manual.
func (s *Server) handleLibraryPutRoots(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Paths []string `json:"paths"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	clean := make([]string, 0, len(in.Paths))
	seen := map[string]bool{}
	for _, p := range in.Paths {
		// TOS roots are POSIX-absolute (/Volume1/...). Drive-letter paths are
		// also accepted so a Windows dev build can index a local tree.
		p = filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(p))))
		if !absPath(p) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "library roots must be absolute paths: " + p})
			return
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		clean = append(clean, p)
	}
	// SEC-11: the fence must only grow along TOS-managed shares, never
	// toward system trees or pagent's own state directory.
	if err := s.validateLibraryRoots(r, clean); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := library.Save(s.libraryPath, library.Roots{Paths: clean}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.syncFence(clean)
	if s.search != nil {
		s.search.Stop()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reindexing": false})
}

// validateLibraryRoots checks that every selected path is a TOS-managed
// shared folder (SEC-11). Set PAGENT_ALLOW_ANY_LIBRARY_ROOT=1 to bypass for
// development on a machine with no TOS appliance.
func (s *Server) validateLibraryRoots(r *http.Request, paths []string) error {
	if os.Getenv("PAGENT_ALLOW_ANY_LIBRARY_ROOT") == "1" {
		return nil
	}
	dataDir := filepath.ToSlash(filepath.Clean(s.cfg.DataDir)) + "/"
	for _, p := range paths {
		if p == "/" || strings.HasPrefix(p, dataDir) ||
			strings.HasPrefix(p, "/etc/") || strings.HasPrefix(p, "/usr/") ||
			strings.HasPrefix(p, "/var/") || strings.HasPrefix(p, "/boot/") ||
			strings.HasPrefix(p, "/proc/") || strings.HasPrefix(p, "/sys/") {
			return fmt.Errorf("拒绝加入资料库（系统或应用目录）: %s", p)
		}
	}
	shares, _, err := s.fetchSharesForRequest(r)
	if err != nil {
		return fmt.Errorf("无法校验共享目录（获取 TOS 共享列表失败）: %w", err)
	}
	allowed := map[string]bool{}
	for _, sh := range shares {
		allowed[filepath.ToSlash(filepath.Clean(sh.Path))] = true
	}
	for _, p := range paths {
		if !allowed[p] {
			return fmt.Errorf("目录不在 TOS 共享列表中: %s", p)
		}
	}
	return nil
}

// syncFence rebuilds the agent file fence: config roots + the library
// selection + the skill directories (read-only), so pagent_fs_read and the
// on-demand skill loading can reach them (SEC-4: built-in tools are off,
// the fence is the only file access the agent has).
func (s *Server) syncFence(libPaths []string) {
	if s.nas == nil {
		return
	}
	roots := make([]nasfs.Root, 0, len(s.cfg.FSRoots)+len(libPaths)+2)
	for _, r := range s.cfg.FSRoots {
		roots = append(roots, nasfs.Root{Path: r.Path, Mode: r.Mode})
	}
	for _, p := range libPaths {
		roots = append(roots, nasfs.Root{Path: p, Mode: "ro"})
	}
	if s.cfg.BuiltinSkillsDir != "" {
		roots = append(roots, nasfs.Root{Path: s.cfg.BuiltinSkillsDir, Mode: "ro"})
	}
	if s.cfg.InstalledSkillsDir != "" {
		roots = append(roots, nasfs.Root{Path: s.cfg.InstalledSkillsDir, Mode: "ro"})
	}
	s.nas.SetRoots(roots)
}

// handleLibraryList answers the library browser: kind filter, name
// substring, newest first, plus per-kind counts for the filter badges.
func (s *Server) handleLibraryList(w http.ResponseWriter, r *http.Request) {
	if s.search == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "search not available"})
		return
	}
	q := r.URL.Query()
	kind := q.Get("kind")
	switch kind {
	case "", search.KindDocument, search.KindAudio, search.KindVideo, search.KindImage, search.KindOther:
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown kind"})
		return
	}
	limit := 200
	if v := q.Get("limit"); v != "" {
		if n := atoiDefault(v, 200); n > 0 && n <= 1000 {
			limit = n
		}
	}
	offset := 0
	if v := q.Get("offset"); v != "" {
		if n := atoiDefault(v, 0); n >= 0 {
			offset = n
		}
	}
	files, counts, total, err := s.search.Browse(q.Get("root"), kind, q.Get("q"), limit, offset)
	if err != nil {
		code := http.StatusInternalServerError
		if err == search.ErrLibraryRoot {
			code = http.StatusBadRequest
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	// surface a scan problem without failing the listing
	status := s.search.Status()
	resp := map[string]any{"files": files, "counts": counts, "total": total, "roots": status.Roots}
	if status.LastErr != "" {
		resp["last_error"] = status.LastErr
	}
	writeJSON(w, http.StatusOK, resp)
}
