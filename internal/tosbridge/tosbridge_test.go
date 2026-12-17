package tosbridge

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// fixedTestKey generates one RSA key for the fake TOS; the PEM it publishes
// must match the key used to verify the client's ciphertext round trip.
func fixedTestKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func publicPEM(t *testing.T, key *rsa.PrivateKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(
		pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func TestLoginAgainstFakeTOS(t *testing.T) {
	key := fixedTestKey(t)
	pub := publicPEM(t, key)
	sessions := map[string]bool{}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "X-Csrf-Token", Value: "tok1"})
		w.WriteHeader(200)
	})
	mux.HandleFunc("/v2/login", func(w http.ResponseWriter, r *http.Request) {
		// real TOS distinguishes the two POSTs by body: empty = issue the
		// RSA token, with username/password = perform the login
		var body struct {
			Username string
			Password string
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Username == "" {
			w.Header().Set("X-Rsa-Token", pub)
			w.WriteHeader(200)
			return
		}
		cipher, err := base64.StdEncoding.DecodeString(body.Password)
		if err != nil || body.Username != "qaq" {
			w.WriteHeader(401)
			return
		}
		plain, err := rsa.DecryptPKCS1v15(rand.Reader, key, cipher)
		if err != nil || string(plain) != "Admin123" {
			w.WriteHeader(401)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "s1"})
		sessions["s1"] = true
		_, _ = w.Write([]byte(`{"data":"login successful!"}`))
	})
	mux.HandleFunc("/v2/app/list", func(w http.ResponseWriter, r *http.Request) {
		sid := ""
		if ck, err := r.Cookie("sid"); err == nil {
			sid = ck.Value
		}
		if !sessions[sid] {
			_, _ = w.Write([]byte(`{"is_login":false}`))
			return
		}
		_, _ = w.Write([]byte(`{"data":{"install_list":{"terai":{}}}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	c, err := NewClient(srv.URL, "qaq", "Admin123")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := c.Get("/v2/app/list")
	if err != nil {
		t.Fatalf("Get with implicit login: %v", err)
	}
	if !bytes.Contains(raw, []byte("terai")) {
		t.Errorf("body = %s", raw)
	}
	if !c.loggedIn {
		t.Errorf("client should be logged in")
	}
}

func TestConfigPathRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tos.cfg.json")
	in := Config{Enabled: true, BaseURL: "http://127.0.0.1:8181", Username: "qaq", Password: "p"}
	if err := SaveConfig(path, in); err != nil {
		t.Fatalf("save: %v", err)
	}
	out, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if out != in {
		t.Errorf("round trip: %+v != %+v", out, in)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 && !isWindows() {
		t.Errorf("perm = %v, want 0600", st.Mode().Perm())
	}
}

func isWindows() bool { return os.PathSeparator == '\\' }

func TestGetRejectsTOSFailures(t *testing.T) {
	for _, reply := range []string{`{"code":false,"msg":"denied"}`, `{"is_login": false}`, "<html>login</html>"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(reply)) }))
		c, err := NewCookieClient(srv.URL, "sid=test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Get("/v2/app/list"); err == nil {
			t.Errorf("accepted %s", reply)
		}
		srv.Close()
	}
}
