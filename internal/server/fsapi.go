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
func (s *Server) libraryReader(r *http.Request, path string, localErr error) (*tosbridge.Client, error) {
	if (!errors.Is(localErr, os.ErrPermission) && !errors.Is(localErr, os.ErrNotExist)) || s.search == nil || !s.search.Indexed(path) {
		return nil, localErr
	}
	return s.tosReadClient(r, localErr)
}

// libraryDirReader returns a TOS client for a delegated directory listing.
// Directories are not index entries, so the gate is directory-level: the
// path must sit inside a library root the user explicitly selected (SEC-10).
func (s *Server) libraryDirReader(r *http.Request, path string, localErr error) (*tosbridge.Client, error) {
	if !errors.Is(localErr, os.ErrPermission) && !errors.Is(localErr, os.ErrNotExist) {
		return nil, localErr
	}
	sel, _ := library.Load(s.libraryPath)
	clean := filepath.ToSlash(filepath.Clean(path))
	if !pathInRoots(clean, sel.Paths) {
		return nil, localErr
	}
	return s.tosReadClient(r, localErr)
}

// tosReadClient picks the delegation credential: the browser's own TOS
// session first, then the stored account, then the captured web session.
func (s *Server) tosReadClient(r *http.Request, localErr error) (*tosbridge.Client, error) {
	// forward the browser's TOS cookies (minus pagent's own session)
	if ck := stripSessionCookie(r.Header.Get("Cookie")); ck != "" {
		return tosbridge.NewCookieClient(s.tosBaseURL(), ck)
	}
	if c := s.tosClientFor(s.loadTOS()); c != nil {
		return c, nil
	}
	session, err := library.LoadSession(s.sessionPath)
	if err != nil || session.Cookie == "" || session.Base != s.tosBaseURL() {
		return nil, localErr
	}
	return tosbridge.NewCookieClient(session.Base, session.Cookie)
}

// registerFSRoutes exposes the fenced file service to the bridge extension
// (and later, the file browser UI). Paths come from the agent, so every
// route resolves through the nasfs fence.
func (s *Server) registerFSRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/fs/list", func(w http.ResponseWriter, r *http.Request) {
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
		entries, err := s.nas.List(in.Path)
		if err != nil {
			// TOS-managed shares are not OS-readable by the service account;
			// list through the delegated file-manager API under the same
			// authorization the indexer uses (inside a selected library root)
			client, derr := s.libraryDirReader(r, in.Path, err)
			if derr != nil {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
				return
			}
			entries, err = s.fmList(r.Context(), client, in.Path)
			if err != nil {
				writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, entries)
	})
	mux.HandleFunc("GET /api/fs/read", s.fsHandlerGet(func(svc *nasfs.Service, r *http.Request) (any, error) {
		path := r.URL.Query().Get("path")
		offset, _ := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
		limit, _ := strconv.ParseInt(r.URL.Query().Get("limit"), 10, 64)
		if offset != 0 || limit != 0 {
			content, size, err := svc.ReadRange(path, offset, limit)
			if err != nil {
				return nil, err
			}
			return map[string]any{"content": content, "size": size, "offset": offset}, nil
		}
		content, size, err := svc.Read(path)
		if err != nil {
			client, err := s.libraryReader(r, path, err)
			if err != nil {
				return nil, err
			}
			data, err := client.FMReadContext(r.Context(), path, 1<<20)
			if err != nil {
				return nil, err
			}
			return map[string]any{"content": string(data), "size": len(data)}, nil
		}
		return map[string]any{"content": content, "size": size}, nil
	}))
	mux.HandleFunc("POST /api/fs/write", s.fsHandler(func(svc *nasfs.Service, dec *json.Decoder) (any, error) {
		var in struct {
			Path      string `json:"path"`
			Content   string `json:"content"`
			Overwrite bool   `json:"overwrite"`
		}
		if err := dec.Decode(&in); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, svc.Write(in.Path, in.Content, in.Overwrite)
	}))
	mux.HandleFunc("POST /api/fs/mkdir", s.fsHandler(func(svc *nasfs.Service, dec *json.Decoder) (any, error) {
		var in struct {
			Path string `json:"path"`
		}
		if err := dec.Decode(&in); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, svc.Mkdir(in.Path)
	}))
	mux.HandleFunc("POST /api/fs/move", s.fsHandler(func(svc *nasfs.Service, dec *json.Decoder) (any, error) {
		var in struct {
			From string `json:"from"`
			To   string `json:"to"`
		}
		if err := dec.Decode(&in); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, svc.Move(in.From, in.To)
	}))
	mux.HandleFunc("POST /api/fs/remove", s.fsHandler(func(svc *nasfs.Service, dec *json.Decoder) (any, error) {
		var in struct {
			Path string `json:"path"`
		}
		if err := dec.Decode(&in); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, svc.Remove(in.Path)
	}))
	mux.HandleFunc("GET /api/fs/usage", s.fsHandlerGet(func(svc *nasfs.Service, r *http.Request) (any, error) {
		return svc.Usage(r.URL.Query().Get("path"))
	}))
	mux.HandleFunc("GET /api/fs/download", func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Query().Get("path")
		f, _, err := s.nas.Download(path)
		name := filepath.Base(filepath.Clean(path))
		disposition := "attachment; filename*=UTF-8''" + url.PathEscape(name)
		if err != nil {
			client, err := s.libraryReader(r, path, err)
			if err == nil {
				var body io.ReadCloser
				body, err = client.OpenFile(r.Context(), path)
				if err == nil {
					defer body.Close()
					w.Header().Set("Content-Disposition", disposition)
					w.Header().Set("Content-Type", "application/octet-stream")
					if _, err := io.Copy(w, body); err != nil {
						panic(http.ErrAbortHandler)
					}
					return
				}
			}
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		defer f.Close()
		w.Header().Set("Content-Disposition", disposition)
		http.ServeContent(w, r, name, time.Unix(0, 0), f)
	})
	mux.HandleFunc("POST /api/fs/upload", func(w http.ResponseWriter, r *http.Request) {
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
		if err := s.nas.WriteBytes(target, data, true); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		// answer immediately; media analysis runs as a background job (V2 §6.2)
		s.maybeAnalyzeUpload(target, int64(len(data)))
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "size": len(data)})
	})
	mux.HandleFunc("GET /api/fs/search", s.fsHandlerGet(func(svc *nasfs.Service, r *http.Request) (any, error) {
		q := r.URL.Query()
		hits, err := svc.Search(r.Context(), q.Get("path"), q.Get("query"), 50)
		return hits, err
	}))
}

// fmList pages a TOS file-manager listing into the fence entry shape, capped
// like the local listing so one call cannot walk an entire volume.
func (s *Server) fmList(ctx context.Context, client *tosbridge.Client, dir string) ([]nasfs.Entry, error) {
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

// fsHandler adapts a JSON-body file operation.
func (s *Server) fsHandler(op func(*nasfs.Service, *json.Decoder) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20))
		out, err := op(s.nas, dec)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}

// fsHandlerGet adapts a query-parameter file operation.
func (s *Server) fsHandlerGet(op func(*nasfs.Service, *http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out, err := op(s.nas, r)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, out)
	}
}
