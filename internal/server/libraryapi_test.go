package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/nasfs"
	"github.com/ericbyz/pagent/internal/search"
)

// fakeTOS (shared definition) lives in server_test.go; this file's fixtures
// reuse it via testTOSCookie().
func newLibraryServer(t *testing.T, tosURL string) (*httptest.Server, string, *nasfs.Service, *Server) {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Config{
		Port:    0,
		DataDir: tmp,
		WorkDir: filepath.Join(tmp, "workspace"),
		FSRoots: []config.FSRoot{{Path: "/home", Mode: "ro"}},
	}
	if tosURL != "" {
		cfg.TOSBaseURL = tosURL
	}
	assets := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<html>pagent</html>")}}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(cfg, logger, assets)
	tn := srv.TenantFor("qaq")
	nas := tn.nas
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(srv.CloseTenants)
	// authenticated client, same contract as the real browser
	ts.Client().Transport = authedTransport{inner: ts.Client().Transport, cookie: testTOSCookie()}
	return ts, tmp, nas, srv
}

func nasfsToRoots(in []config.FSRoot) []nasfs.Root {
	out := make([]nasfs.Root, 0, len(in))
	for _, r := range in {
		out = append(out, nasfs.Root{Path: r.Path, Mode: r.Mode})
	}
	return out
}

func TestLibraryRootsTOSUnavailable(t *testing.T) {
	// a caller whose TOS session cannot be validated gets 503 from the
	// auth middleware itself (Phase C: no stored-account fallback; TOS
	// unreachable is fail-closed, never "empty list")
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	ts, _, _, _ := newLibraryServer(t, deadURL)
	resp, err := ts.Client().Get(ts.URL + "/api/library/roots")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("unvalidatable session: status = %d, want 503", resp.StatusCode)
	}
}

func TestLibraryRootsListAndSelect(t *testing.T) {
	folders := `{"is_login":true,"code":true,"data":[
		{"folder_name":"public","mnt_path":"/Volume1/public","hidden":0,"ecryptfs":0},
		{"folder_name":"vault","mnt_path":"/Volume1/vault","hidden":0,"ecryptfs":1}
	]}`
	tos := fakeTOS(t, folders)
	ts, tmp, nas, _ := newLibraryServer(t, tos.URL)

	// list: two shares, one flagged encrypted
	resp, err := ts.Client().Get(ts.URL + "/api/library/roots")
	if err != nil {
		t.Fatal(err)
	}
	var listing struct {
		Configured bool       `json:"configured"`
		Shares     []tosShare `json:"shares"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&listing); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if !listing.Configured || len(listing.Shares) != 2 {
		t.Fatalf("listing = %+v", listing)
	}
	if listing.Shares[0].Path != "/Volume1/public" || listing.Shares[0].Encrypted {
		t.Errorf("share[0] = %+v", listing.Shares[0])
	}
	if !listing.Shares[1].Encrypted {
		t.Errorf("share[1] should be flagged encrypted: %+v", listing.Shares[1])
	}

	// select one → saved to library.json and the fence gains it read-only
	body := `{"paths":["/Volume1/public"]}`
	put, err := http.NewRequest(http.MethodPut, ts.URL+"/api/library/roots", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	put.Header.Set("Content-Type", "application/json")
	resp2, err := ts.Client().Do(put)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != 200 {
		b, _ := io.ReadAll(resp2.Body)
		t.Fatalf("PUT status %d: %s", resp2.StatusCode, b)
	}
	data, err := os.ReadFile(filepath.Join(tmp, "users", "qaq", "library.json"))
	if err != nil || !bytes.Contains(data, []byte("/Volume1/public")) {
		t.Errorf("library.json = %s (%v)", data, err)
	}
	found := false
	for _, r := range nas.Roots() {
		if r.Path == `/Volume1\public` || r.Path == "/Volume1/public" {
			found = r.Mode == "ro"
		}
	}
	if !found {
		t.Errorf("fence missing library root: %+v", nas.Roots())
	}

	// relative paths are refused
	put2, _ := http.NewRequest(http.MethodPut, ts.URL+"/api/library/roots", strings.NewReader(`{"paths":["relative/path"]}`))
	resp3, err := ts.Client().Do(put2)
	if err != nil {
		t.Fatal(err)
	}
	defer resp3.Body.Close()
	if resp3.StatusCode != http.StatusBadRequest {
		t.Errorf("relative path status = %d, want 400", resp3.StatusCode)
	}
}

func TestLibraryCookiePassthrough(t *testing.T) {
	// a raw client carrying only TOS session cookies lists shares as that
	// user — the exact shape the platform proxy forwards (no pagent login).
	folders := `{"is_login":true,"code":true,"data":[
		{"folder_name":"public","mnt_path":"/Volume1/public","hidden":0,"ecryptfs":0}
	]}`
	tos := fakeTOS(t, folders)
	tmp := t.TempDir()
	cfg := config.Config{
		Port: 0, DataDir: tmp,
		WorkDir: filepath.Join(tmp, "workspace"),
	}
	cfg.TOSBaseURL = tos.URL
	assets := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<html>pagent</html>")}}
	srv := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), assets)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(srv.CloseTenants)

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/library/roots", nil)
	req.Header.Set("Cookie", testTOSCookie())
	req.Header.Set("X-Csrf-Token", testTOSCSRF)
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Configured bool       `json:"configured"`
		Shares     []tosShare `json:"shares"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !out.Configured || len(out.Shares) != 1 || out.Shares[0].Path != "/Volume1/public" {
		t.Errorf("cookie passthrough listing = %+v", out)
	}
}

func TestLibraryListEmpty(t *testing.T) {
	ts, _, _, _ := newLibraryServer(t, fakeTOS(t, `{"is_login":true,"code":true,"data":[]}`).URL)
	resp0, err0 := ts.Client().Get(ts.URL + "/api/library")
	if err0 != nil {
		t.Fatal(err0)
	}
	defer resp0.Body.Close()
	body0, _ := io.ReadAll(resp0.Body)
	resp, body := resp0, string(body0)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var out struct {
		Files  []map[string]any `json:"files"`
		Counts map[string]int   `json:"counts"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil && body != "{\"files\":null,\"counts\":null,\"roots\":null}\n" {
		t.Fatalf("decode %q: %v", body, err)
	}
	if len(out.Files) != 0 {
		t.Errorf("fresh install should list nothing: %+v", out.Files)
	}
}

func TestIndexedLibraryRemoteAccess(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "第一回：桃園.txt")
	content := "三國演義"
	tosMux := http.NewServeMux()
	tosMux.HandleFunc("/v2/desktop/init", func(w http.ResponseWriter, r *http.Request) {
		ck, err := r.Cookie("TMSESSNAME")
		if err != nil || ck.Value != testAdminSession {
			_, _ = w.Write([]byte(`{"is_login":false,"code":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"is_login":true,"code":true,"data":{"tosuser":"qaq","user_role":0}}`))
	})
	tosMux.HandleFunc("/v2/fileManage/fileDownload", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("paths") != path || !strings.Contains(r.Header.Get("Cookie"), "TMSESSNAME="+testAdminSession) {
			t.Error("unexpected delegated request")
			w.WriteHeader(403)
			return
		}
		io.WriteString(w, content)
	})
	tos := httptest.NewServer(tosMux)
	defer tos.Close()
	host, tmp, nas, lsrv := newLibraryServer(t, tos.URL)
	tn := lsrv.TenantFor("qaq")
	nas.SetRoots([]nasfs.Root{{Path: root, Mode: "ro"}})
	lib := tn.libraryPath
	if err := library.Save(lib, library.Roots{Paths: []string{root}}); err != nil {
		t.Fatal(err)
	}
	store, err := search.Open(filepath.Join(tmp, "users", "qaq", "search.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	pending := filepath.Join(root, "pending.txt")
	if err := store.UpsertFiles([]search.FileRow{{Path: path, Name: filepath.Base(path), Kind: "document"}, {Path: pending, Name: "pending.txt", Kind: "document"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertPath([]search.Chunk{{Path: path, Text: content, Vec: []float32{1}}}); err != nil {
		t.Fatal(err)
	}
	check := func(route string, status int, want string) {
		t.Helper()
		req, err := http.NewRequest("GET", host.URL+route, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Cookie", testTOSCookie())
		req.Header.Set("X-Csrf-Token", testTOSCSRF)
		resp, err := host.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != status || !strings.Contains(string(data), want) {
			t.Fatalf("%s: %d %s %v", route, resp.StatusCode, data, err)
		}
	}
	check("/api/library", 200, `"total":1`)
	check("/api/fs/read?path="+url.QueryEscape(path), 200, content)
	check("/api/fs/download?path="+url.QueryEscape(path), 200, content)
	check("/api/fs/read?path="+url.QueryEscape(pending), 400, "error")
	if err := library.Save(lib, library.Roots{}); err != nil {
		t.Fatal(err)
	}
	check("/api/library", 200, `"total":0`)
	check("/api/fs/read?path="+url.QueryEscape(path), 400, "error")
}

// Q-2 + share picker pagination: many shares page and filter server-side.
func TestLibraryRootsPagination(t *testing.T) {
	var rows []string
	for i := 1; i <= 7; i++ {
		rows = append(rows, fmt.Sprintf(
			`{"folder_name":"share-%02d","mnt_path":"/Volume1/share-%02d","hidden":0,"ecryptfs":0}`, i, i))
	}
	folders := `{"is_login":true,"code":true,"data":[` + strings.Join(rows, ",") + `]}`
	tos := fakeTOS(t, folders)
	ts, _, _, _ := newLibraryServer(t, tos.URL)

	get := func(qs string) (int, []tosShare, int) {
		resp, err := ts.Client().Get(ts.URL + "/api/library/roots" + qs)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out struct {
			Shares []tosShare `json:"shares"`
			Total  int        `json:"total"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, out.Shares, out.Total
	}

	// legacy call without limit: full list
	code, shares, total := get("")
	if code != 200 || total != 7 || len(shares) != 7 {
		t.Fatalf("full list: code=%d total=%d len=%d", code, total, len(shares))
	}
	// first page
	code, shares, total = get("?limit=3&offset=0")
	if code != 200 || total != 7 || len(shares) != 3 || shares[0].Name != "share-01" {
		t.Fatalf("page 1: code=%d total=%d len=%d first=%s", code, total, len(shares), shares[0].Name)
	}
	// second page
	code, shares, _ = get("?limit=3&offset=3")
	if len(shares) != 3 || shares[0].Name != "share-04" {
		t.Fatalf("page 2: len=%d first=%s", len(shares), shares[0].Name)
	}
	// last (short) page
	code, shares, _ = get("?limit=3&offset=6")
	if len(shares) != 1 || shares[0].Name != "share-07" {
		t.Fatalf("last page: len=%d first=%s", len(shares), shares[0].Name)
	}
	// out-of-range offset clamps to the start
	_, shares, _ = get("?limit=3&offset=99")
	if len(shares) != 3 || shares[0].Name != "share-01" {
		t.Fatalf("offset clamp: %+v", shares)
	}
	// name filter composes with pagination
	_, shares, total = get("?q=share-0&limit=2")
	if total != 7 || len(shares) != 2 {
		t.Fatalf("filter page: total=%d len=%d", total, len(shares))
	}
	_, shares, total = get("?q=07")
	if total != 1 || len(shares) != 1 || shares[0].Name != "share-07" {
		t.Fatalf("filter: total=%d %+v", total, shares)
	}
	// no match
	_, shares, total = get("?q=none")
	if total != 0 || len(shares) != 0 {
		t.Fatalf("no match: total=%d len=%d", total, len(shares))
	}
}
