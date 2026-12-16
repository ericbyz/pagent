package server

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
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

// captureSession stores the browser's TOS session cookies so background
// scans can walk TOS-managed volumes as the logged-in user. Only persisted
// after a verified-working passthrough (the shares listed fine).
func (s *Server) captureSession(r *http.Request) {
	ck := r.Header.Get("Cookie")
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

// tosClientForRequest prefers the browser's own TOS session (cookie
// passthrough — cookies are host-scoped, so a user logged into the TOS web
// UI carries their session to pagent) and falls back to the stored account.
func (s *Server) tosClientForRequest(r *http.Request) (tosbridge.ClientAPI, bool) {
	if ck := r.Header.Get("Cookie"); ck != "" {
		if c, err := tosbridge.NewCookieClient(s.tosBaseURL(), ck); err == nil {
			return c, true
		}
	}
	cfg := s.loadTOS()
	if !cfg.Valid() {
		return nil, false
	}
	return s.tosClientFor(cfg), true
}

// handleLibraryGetRoots lists the TOS shared folders with the current
// selection flags, acting as the logged-in user when possible.
func (s *Server) handleLibraryGetRoots(w http.ResponseWriter, r *http.Request) {
	client, ok := s.tosClientForRequest(r)
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"configured": false,
			"shares":     []tosShare{},
			"error":      "tos-bridge-unconfigured",
		})
		return
	}
	shares, err := fetchTosShares(client)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	// verified-working TOS session: delegate it to background scans
	s.captureSession(r)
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
	writeJSON(w, http.StatusOK, map[string]any{"configured": true, "shares": shares})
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
// picked trees become readable read-only) and reindexes in the background.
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
	if err := library.Save(s.libraryPath, library.Roots{Paths: clean}); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.syncFence(clean)
	started := false
	if s.search != nil {
		started = s.search.Reindex()
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "reindexing": started})
}

// syncFence rebuilds the agent file fence: config roots + the library
// selection (read-only), so pagent_fs_read/download can serve library files.
func (s *Server) syncFence(libPaths []string) {
	if s.nas == nil {
		return
	}
	roots := make([]nasfs.Root, 0, len(s.cfg.FSRoots)+len(libPaths))
	for _, r := range s.cfg.FSRoots {
		roots = append(roots, nasfs.Root{Path: r.Path, Mode: r.Mode})
	}
	for _, p := range libPaths {
		roots = append(roots, nasfs.Root{Path: p, Mode: "ro"})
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
	files, err := s.search.ListFiles(kind, q.Get("q"), limit, offset)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	total, err := s.search.CountFiles(kind, q.Get("q"))
	if err != nil {
		total = len(files)
	}
	counts, err := s.search.CountByKind()
	if err != nil {
		counts = map[string]int{}
	}
	// surface a scan problem without failing the listing
	status := s.search.Status()
	resp := map[string]any{"files": files, "counts": counts, "total": total, "roots": status.Roots}
	if status.LastErr != "" {
		resp["last_error"] = status.LastErr
	}
	writeJSON(w, http.StatusOK, resp)
}
