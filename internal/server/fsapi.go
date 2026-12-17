package server

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/nasfs"
	"github.com/ericbyz/pagent/internal/tosbridge"
)

// Only use delegated TOS access when the local fence already accepted the
// path and the selected library contains a current index entry for it.
func (s *Server) libraryReader(r *http.Request, path string, localErr error) (*tosbridge.Client, error) {
	if (!errors.Is(localErr, os.ErrPermission) && !errors.Is(localErr, os.ErrNotExist)) || s.search == nil || !s.search.Indexed(path) {
		return nil, localErr
	}
	if ck := r.Header.Get("Cookie"); ck != "" {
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
	mux.HandleFunc("POST /api/fs/list", s.fsHandler(func(svc *nasfs.Service, dec *json.Decoder) (any, error) {
		var in struct {
			Path string `json:"path"`
		}
		if err := dec.Decode(&in); err != nil {
			return nil, err
		}
		entries, err := svc.List(in.Path)
		return entries, err
	}))
	mux.HandleFunc("GET /api/fs/read", s.fsHandlerGet(func(svc *nasfs.Service, r *http.Request) (any, error) {
		path := r.URL.Query().Get("path")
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
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "size": len(data)})
	})
	mux.HandleFunc("GET /api/fs/search", s.fsHandlerGet(func(svc *nasfs.Service, r *http.Request) (any, error) {
		q := r.URL.Query()
		hits, err := svc.Search(q.Get("path"), q.Get("query"), 50)
		return hits, err
	}))
}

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
