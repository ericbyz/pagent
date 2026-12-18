package server

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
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
	"github.com/ericbyz/pagent/internal/tosbridge"
)

// fakeTOS speaks just enough of the TOS web API for the bridge: the RSA
// login dance plus one whitelisted GET.
func fakeTOS(t *testing.T, folders string) *httptest.Server {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	pub := base64.StdEncoding.EncodeToString(
		pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "X-Csrf-Token", Value: "tok1"})
		w.WriteHeader(200)
	})
	mux.HandleFunc("/v2/login", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Username, Password string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Username == "" {
			w.Header().Set("X-Rsa-Token", pub)
			w.WriteHeader(200)
			return
		}
		enc, err := base64.StdEncoding.DecodeString(body.Password)
		if err != nil {
			t.Errorf("decode password: %v", err)
		}
		if plain, err := rsa.DecryptPKCS1v15(rand.Reader, key, enc); err != nil || string(plain) != "secret" {
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"code":false,"msg":"bad credentials"}`))
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "X-Csrf-Token", Value: "tok2"})
		w.WriteHeader(200)
		_, _ = w.Write([]byte(`{"is_login":false,"code":true,"data":"login successful!"}`))
	})
	mux.HandleFunc("/v2/folder/list", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(folders))
	})
	return httptest.NewServer(mux)
}

func newLibraryServer(t *testing.T, tosURL string) (*httptest.Server, string, *nasfs.Service) {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Config{
		Port:          0,
		DataDir:       tmp,
		WorkDir:       filepath.Join(tmp, "workspace"),
		FSRoots:       []config.FSRoot{{Path: "/home", Mode: "ro"}},
		TOSConfigPath: filepath.Join(tmp, "tos.cfg.json"),
	}
	if tosURL != "" {
		if err := tosbridge.SaveConfig(cfg.TOSConfigPath, tosbridge.Config{
			Enabled: true, BaseURL: tosURL, Username: "qaq", Password: "secret",
		}); err != nil {
			t.Fatal(err)
		}
	}
	assets := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<html>pagent</html>")}}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	nas := nasfs.NewService(cfg.WorkDir, nasfsToRoots(cfg.FSRoots))
	srv := New(cfg, logger, assets, nil, nas)
	libPath := filepath.Join(tmp, "library.json")
	srv.SetLibraryPath(libPath)
	srv.SetSearch(search.New(filepath.Join(tmp, "search.db"),
		filepath.Join(tmp, "embed.cfg.json"), libPath, logger))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	// authenticated client, same contract as the real browser
	tok, _ := srv.newWebSession()
	ts.Client().Transport = authedTransport{inner: ts.Client().Transport, cookie: tok}
	return ts, tmp, nas
}

func nasfsToRoots(in []config.FSRoot) []nasfs.Root {
	out := make([]nasfs.Root, 0, len(in))
	for _, r := range in {
		out = append(out, nasfs.Root{Path: r.Path, Mode: r.Mode})
	}
	return out
}

func TestLibraryRootsUnconfigured(t *testing.T) {
	ts, _, _ := newLibraryServer(t, "")
	resp, err := ts.Client().Get(ts.URL + "/api/library/roots")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Configured bool             `json:"configured"`
		Shares     []map[string]any `json:"shares"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Configured || len(out.Shares) != 0 {
		t.Errorf("unconfigured bridge must answer empty: %+v", out)
	}
}

func TestLibraryRootsListAndSelect(t *testing.T) {
	folders := `{"is_login":true,"code":true,"data":[
		{"folder_name":"public","mnt_path":"/Volume1/public","hidden":0,"ecryptfs":0},
		{"folder_name":"vault","mnt_path":"/Volume1/vault","hidden":0,"ecryptfs":1}
	]}`
	tos := fakeTOS(t, folders)
	ts, tmp, nas := newLibraryServer(t, tos.URL)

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
	data, err := os.ReadFile(filepath.Join(tmp, "library.json"))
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
	// TOS accepts the request only with a valid session cookie — the shape
	// the browser's passthrough session produces (no password login).
	folders := `{"is_login":true,"code":true,"data":[
		{"folder_name":"public","mnt_path":"/Volume1/public","hidden":0,"ecryptfs":0}
	]}`
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	pub := base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "X-Csrf-Token", Value: "tok1"})
		w.WriteHeader(200)
	})
	mux.HandleFunc("/v2/login", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Rsa-Token", pub)
		w.WriteHeader(200)
	})
	mux.HandleFunc("/v2/login/state", func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(`{"code":true,"data":{"is_login":true}}`))
	})
	mux.HandleFunc("/v2/folder/list", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") == "" {
			w.Write([]byte(`{"is_login":false,"code":false}`))
			return
		}
		w.Write([]byte(folders))
	})
	tosSrv := httptest.NewServer(mux)
	t.Cleanup(tosSrv.Close)

	tmp := t.TempDir()
	cfg := config.Config{
		Port: 0, DataDir: tmp,
		WorkDir:       filepath.Join(tmp, "workspace"),
		TOSConfigPath: filepath.Join(tmp, "tos.cfg.json"),
	}
	// bridge disabled (no stored credentials) but base_url recorded: the
	// passthrough client still needs to know where TOS lives
	if err := tosbridge.SaveConfig(cfg.TOSConfigPath, tosbridge.Config{
		Enabled: false, BaseURL: tosSrv.URL,
	}); err != nil {
		t.Fatal(err)
	}
	assets := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<html>pagent</html>")}}
	srv := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), assets, nil, nil)
	srv.SetLibraryPath(filepath.Join(tmp, "library.json"))
	srv.SetSessionPath(filepath.Join(tmp, "tos.session.json"))
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/library/roots", nil)
	req.Header.Set("Cookie", "TMSESSNAME=abc123; X-Csrf-Token=tok1")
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
	ts, _, _ := newLibraryServer(t, "")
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
	tos := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/fileManage/fileDownload" || r.URL.Query().Get("paths") != path || r.Header.Get("Cookie") != "sid=test" {
			t.Error("unexpected delegated request")
			w.WriteHeader(403)
			return
		}
		io.WriteString(w, content)
	}))
	defer tos.Close()
	host, tmp, nas := newLibraryServer(t, tos.URL)
	nas.SetRoots([]nasfs.Root{{Path: root, Mode: "ro"}})
	lib := filepath.Join(tmp, "library.json")
	if err := library.Save(lib, library.Roots{Paths: []string{root}}); err != nil {
		t.Fatal(err)
	}
	store, err := search.Open(filepath.Join(tmp, "search.db"))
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
		req.Header.Set("Cookie", "sid=test")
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
	ts, _, nas := newLibraryServer(t, tos.URL)
	_ = nas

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
