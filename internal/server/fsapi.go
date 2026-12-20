package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"time"

	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/nasfs"
	"github.com/ericbyz/pagent/internal/tosbridge"
)

// libraryReader returns a TOS client for a delegated file read: the local
// fence must have accepted the path AND the selected library must contain a
// current index entry for it (file-level authorization).
func (t *Tenant) libraryReader(r *http.Request, path string, localErr error) (*tosbridge.Client, error) {
	if (!errors.Is(localErr, os.ErrPermission) && !errors.Is(localErr, os.ErrNotExist)) || t.ix == nil || !t.ix.Indexed(path) {
		return nil, localErr
	}
	return t.tosReadClient(r, localErr)
}

// libraryDirReader returns a TOS client for a delegated directory listing.
// Directories are not index entries, so the gate is directory-level: the
// path must sit inside a library root the user explicitly selected (SEC-10).
func (t *Tenant) libraryDirReader(r *http.Request, path string, localErr error) (*tosbridge.Client, error) {
	if !errors.Is(localErr, os.ErrPermission) && !errors.Is(localErr, os.ErrNotExist) {
		return nil, localErr
	}
	sel, _ := library.Load(t.libraryPath)
	clean := filepath.ToSlash(filepath.Clean(path))
	if !pathInRoots(clean, sel.Paths) {
		return nil, localErr
	}
	return t.tosReadClient(r, localErr)
}

// tosBase is the TOS web origin for this tenant (config-resolved).
func (t *Tenant) tosBase() string { return t.cfg.TOSBase() }

// tosReadClient picks the delegation credential: the requesting user's own
// TOS session when the request carries it (interactive reads), otherwise
// the owner's captured session (bridge-driven reads from the pi child,
// which runs as the chatting user — Phase C keeps no stored account).
func (t *Tenant) tosReadClient(r *http.Request, localErr error) (*tosbridge.Client, error) {
	// forward the browser's TOS cookies (minus pagent's own cookies)
	if ck := stripSessionCookie(r.Header.Get("Cookie")); ck != "" {
		return tosbridge.NewCookieClient(t.tosBase(), ck)
	}
	session, err := library.LoadSession(t.sessionPath)
	if err != nil || session.Cookie == "" || session.Base != t.tosBase() {
		return nil, localErr
	}
	return tosbridge.NewCookieClient(session.Base, session.Cookie)
}

// registerFSRoutes exposes the fenced file service to the bridge extension
// (and the library/file UI). Paths come from the agent, so every route
// resolves through the user's nasfs fence.
func (s *Server) registerFSRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/fs/list", s.tHandler((*Tenant).handleFSList))
	mux.HandleFunc("GET /api/fs/read", s.tHandler((*Tenant).handleFSRead))
	mux.HandleFunc("POST /api/fs/write", s.tHandler((*Tenant).handleFSWrite))
	mux.HandleFunc("POST /api/fs/mkdir", s.tHandler((*Tenant).handleFSMkdir))
	mux.HandleFunc("POST /api/fs/move", s.tHandler((*Tenant).handleFSMove))
	mux.HandleFunc("POST /api/fs/remove", s.tHandler((*Tenant).handleFSRemove))
	mux.HandleFunc("GET /api/fs/usage", s.tHandler((*Tenant).handleFSUsage))
	mux.HandleFunc("GET /api/fs/download", s.tHandler((*Tenant).handleFSDownload))
	mux.HandleFunc("POST /api/fs/upload", s.tHandler((*Tenant).handleFSUpload))
	mux.HandleFunc("GET /api/fs/search", s.tHandler((*Tenant).handleFSSearch))
}

// handleFSList lists a fence path, delegating to the user's TOS session for
// library directories the service account cannot open directly.
func (t *Tenant) handleFSList(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if in.Path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing path"})
		return
	}
	entries, err := t.nas.List(in.Path)
	if err != nil {
		// TOS-managed shares are not OS-readable by the service account;
		// list through the delegated file-manager API under the same
		// authorization the indexer uses (inside a selected library root)
		client, derr := t.libraryDirReader(r, in.Path, err)
		if derr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		entries, err = t.fmList(r.Context(), client, in.Path)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, entries)
}

// handleFSRead serves a (range-)read, delegating to the user's TOS session
// for indexed library files the fence cannot open directly.
func (t *Tenant) handleFSRead(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	offset, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	limit, _ := strconv.ParseInt(r.URL.Query().Get("limit"), 10, 64)
	if offset != 0 || limit != 0 {
		content, size, err := t.nas.ReadRange(path, offset, limit)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"content": content, "size": size, "offset": offset})
		return
	}
	content, size, err := t.nas.Read(path)
	if err != nil {
		client, derr := t.libraryReader(r, path, err)
		if derr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": derr.Error()})
			return
		}
		data, err := client.FMReadContext(r.Context(), path, 1<<20)
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"content": string(data), "size": len(data)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"content": content, "size": size})
}

// handleFSWrite writes inside the fence (workdir).
func (t *Tenant) handleFSWrite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path      string `json:"path"`
		Content   string `json:"content"`
		Overwrite bool   `json:"overwrite"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if err := t.nas.Write(in.Path, in.Content, in.Overwrite); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleFSMkdir creates a directory inside the fence.
func (t *Tenant) handleFSMkdir(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if err := t.nas.Mkdir(in.Path); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleFSMove moves two endpoints inside the fence (both must be writable).
func (t *Tenant) handleFSMove(w http.ResponseWriter, r *http.Request) {
	var in struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if err := t.nas.Move(in.From, in.To); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleFSRemove removes inside the fence.
func (t *Tenant) handleFSRemove(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if err := t.nas.Remove(in.Path); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleFSUsage reports fence usage stats.
func (t *Tenant) handleFSUsage(w http.ResponseWriter, r *http.Request) {
	out, err := t.nas.Usage(r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleFSDownload streams a fence file or a delegated library read.
func (t *Tenant) handleFSDownload(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	f, _, err := t.nas.Download(path)
	name := filepath.Base(filepath.Clean(path))
	disposition := "attachment; filename*=UTF-8''" + url.PathEscape(name)
	if err != nil {
		client, derr := t.libraryReader(r, path, err)
		if derr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": derr.Error()})
			return
		}
		body, oerr := client.OpenFile(r.Context(), path)
		if oerr != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": oerr.Error()})
			return
		}
		defer body.Close()
		w.Header().Set("Content-Disposition", disposition)
		w.Header().Set("Content-Type", "application/octet-stream")
		if _, err := io.Copy(w, body); err != nil {
			panic(http.ErrAbortHandler)
		}
		return
	}
	defer f.Close()
	w.Header().Set("Content-Disposition", disposition)
	http.ServeContent(w, r, name, time.Unix(0, 0), f)
}

// handleFSUpload stores an uploaded file into the fence and queues media
// analysis for media uploads (answer immediately; V2 §6.2).
func (t *Tenant) handleFSUpload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(256 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expected multipart form with a file"})
		return
	}
	target := r.FormValue("path")
	if target == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing path"})
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing file field"})
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 2<<30))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if err := t.nas.WriteBytes(target, data, true); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	// answer immediately; media analysis runs as a background job (V2 §6.2)
	t.srv.maybeAnalyzeUpload(target, int64(len(data)))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "size": len(data)})
}

// handleFSSearch runs the budgeted fence search.
func (t *Tenant) handleFSSearch(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	hits, err := t.nas.Search(r.Context(), q.Get("path"), q.Get("query"), 50)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, hits)
}

// fmList pages a TOS file-manager listing into the fence entry shape, capped
// like the local listing so one call cannot walk an entire volume.
func (t *Tenant) fmList(ctx context.Context, client *tosbridge.Client, dir string) ([]nasfs.Entry, error) {
	out := []nasfs.Entry{}
	for start := 0; len(out) < fsListMaxEntries; {
		page, total, err := client.FMPage(ctx, dir, start, 200)
		if err != nil {
			return nil, err
		}
		for _, e := range page {
			if e.Hidden {
				continue
			}
			out = append(out, nasfs.Entry{
				Name:    e.Name,
				IsDir:   e.IsDir,
				Size:    e.Size,
				ModTime: e.MTime * 1000, // unix seconds → millis
			})
		}
		if len(page) == 0 || start+len(page) >= total {
			break
		}
		start += len(page)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// fsListMaxEntries bounds one delegated listing (matches the folder picker's
// page size budget).
const fsListMaxEntries = 2000
