package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/nasfs"
)

// The pi child (and any sessionless caller behind the bridge) has no OS
// read on TOS-managed shares: the list must fall back to the delegated
// file-manager API as the owner's captured session, authorized by library
// membership (the same gate the indexer uses).
func TestFSListDelegatedToTOS(t *testing.T) {
	listed := ""
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/desktop/init", func(w http.ResponseWriter, r *http.Request) {
		ck, err := r.Cookie("TMSESSNAME")
		if err != nil || ck.Value != testAdminSession {
			_, _ = w.Write([]byte(`{"is_login":false,"code":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"is_login":true,"code":true,"data":{"tosuser":"qaq","user_role":0}}`))
	})
	mux.HandleFunc("/v2/fileManage/list", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") == "" {
			_, _ = w.Write([]byte(`{"code":false,"msg":"no session"}`))
			return
		}
		listed = r.URL.Query().Get("path")
		_, _ = w.Write([]byte(`{"code":true,"data":{"total":2,"data":[
			{"name":"nasa.mp4","f_type":"file","size":1234,"m_time_stamp":1700000000,"hidden":false},
			{"name":"sub","f_type":"folder","size":0,"m_time_stamp":1700000001,"hidden":false}]}}`))
	})
	tos := httptest.NewServer(mux)
	t.Cleanup(tos.Close)

	tmp := t.TempDir()
	cfg := config.Config{
		Port: 0, DataDir: tmp,
		WorkDir: filepath.Join(tmp, "workspace"),
	}
	// the browser session is what serves the read (no stored account)
	cfg.TOSBaseURL = tos.URL
	assets := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("x")}}
	srv := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), assets)
	tn := srv.TenantFor("qaq")
	libPath := tn.libraryPath

	root := t.TempDir() // fenced; "private" does not exist on local disk
	tn.nas.SetRoots([]nasfs.Root{{Path: root, Mode: "ro"}})
	if err := library.Save(libPath, library.Roots{Paths: []string{
		filepath.ToSlash(filepath.Join(root, "private")),
	}}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(srv.CloseTenants)
	ts.Client().Transport = authedTransport{inner: ts.Client().Transport, cookie: testTOSCookie()}

	target := filepath.ToSlash(filepath.Join(root, "private"))
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/fs/list",
		bytes.NewReader([]byte(`{"path":"`+target+`"}`)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Cookie", "TMSESS=delegated-session")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, raw)
	}
	if listed != target {
		t.Errorf("delegated list asked for %q, want %q", listed, target)
	}
	var entries []nasfs.Entry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatalf("decode entries: %v (%s)", err, raw)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %+v", entries)
	}
	// dirs first, then name (same order as the local listing)
	if entries[0].Name != "sub" || !entries[0].IsDir {
		t.Errorf("entries[0] = %+v", entries[0])
	}
	if entries[1].Name != "nasa.mp4" || entries[1].Size != 1234 || entries[1].ModTime != 1700000000000 {
		t.Errorf("entries[1] = %+v", entries[1])
	}

	// outside every library root: no delegation, the local error surfaces
	outside := filepath.ToSlash(filepath.Join(root, "elsewhere"))
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/fs/list",
		bytes.NewReader([]byte(`{"path":"`+outside+`"}`)))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Cookie", "TMSESS=delegated-session")
	resp2, err := ts.Client().Do(req2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	body2, _ := io.ReadAll(resp2.Body)
	if resp2.StatusCode != 400 {
		t.Fatalf("outside-library list: status = %d, want 400", resp2.StatusCode)
	}
	if !strings.Contains(string(body2), "elsewhere") {
		t.Errorf("body = %s, want the local error", body2)
	}
}
