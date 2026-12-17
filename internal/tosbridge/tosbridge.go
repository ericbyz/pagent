// Package tosbridge talks to the TOS web API (login with RSA-encrypted
// password, then authenticated GET calls). Port of the verified flow in the
// workspace's tnas_api.py: prime cookies -> fetch X-Rsa-Token -> encrypt
// password -> login -> request with rotating CSRF token.
package tosbridge

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// Config is the stored TOS connection (part of the host state file).
type Config struct {
	Enabled  bool   `json:"enabled"`
	BaseURL  string `json:"base_url"` // default http://127.0.0.1:8181
	Username string `json:"username"`
	Password string `json:"password"`
}

// Valid reports whether the bridge can attempt a login.
func (c Config) Valid() bool {
	return c.Enabled && c.BaseURL != "" && c.Username != "" && c.Password != ""
}

// SaveConfig writes the TOS connection state atomically (0600: it holds a
// password) under DataDir.
func SaveConfig(path string, c Config) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadConfig reads the TOS connection state; missing file = disabled.
func LoadConfig(path string) (Config, error) {
	var c Config
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(data, &c)
	return c, err
}

// ---- stored-secret sealing (SEC-6: the TOS password is not kept as
// plaintext on disk; the key lives in DataDir/.hostkey, which the fence
// never exposes to the agent) ----

// SecretPrefix marks a sealed value. Unprefixed values are legacy
// plaintext and still load; the next save re-seals them.
const SecretPrefix = "enc:v1:"

// SealSecret encrypts plaintext with AES-256-GCM under key.
func SealSecret(key, plaintext []byte) (string, error) {
	if len(key) != 32 {
		return "", errors.New("seal key must be 32 bytes")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, plaintext, nil)
	return SecretPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// OpenSecret reverses SealSecret; legacy plaintext passes through.
func OpenSecret(key []byte, sealed string) ([]byte, error) {
	if !strings.HasPrefix(sealed, SecretPrefix) {
		return []byte(sealed), nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, SecretPrefix))
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(raw) < gcm.NonceSize() {
		return nil, errors.New("sealed secret too short")
	}
	return gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
}

// Client is a logged-in TOS session, safe for one request at a time (the
// bridge serializes tool calls anyway).
type Client struct {
	mu       sync.Mutex
	base     string
	user     string
	pwd      string
	cookies  map[string]string
	http     *http.Client
	loggedIn bool
}

// ClientAPI is the TOS surface the server consumes; the password client and
// the browser-session (cookie passthrough) client both satisfy it.
type ClientAPI interface {
	Get(path string) (json.RawMessage, error)
}

// NewClient builds an unauthenticated client. Cookies are managed manually:
// net/http/cookiejar refuses to store cookies for IP hosts, and TOS is
// typically reached at http://127.0.0.1:8181 on the NAS itself.
func NewClient(base, user, pwd string) (*Client, error) {
	base = strings.TrimRight(base, "/")
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid TOS base URL")
	}
	return &Client{
		base:    base,
		user:    user,
		pwd:     pwd,
		cookies: map[string]string{},
		http:    &http.Client{Timeout: 20 * time.Second},
	}, nil
}

// NewCookieClient builds a client that reuses the browser's TOS session:
// cookies are host-scoped (ports don't matter), so a user who is logged into
// the TOS web UI carries the session to pagent too. Acting as that user —
// instead of a stored account — is the correct privilege model for reading
// their shared folders. No re-login: an expired session is an error.
func NewCookieClient(base, cookieHeader string) (*Client, error) {
	base = strings.TrimRight(base, "/")
	c := &Client{
		base:     base,
		cookies:  map[string]string{},
		http:     &http.Client{Timeout: 20 * time.Second},
		loggedIn: true, // the browser session IS the login
	}
	for _, part := range strings.Split(cookieHeader, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && kv[0] != "" && kv[1] != "" {
			c.cookies[kv[0]] = kv[1]
		}
	}
	// the rotating session cookie name makes a fixed check impossible; just
	// require that the browser actually sent some cookies
	if len(c.cookies) == 0 {
		return nil, errors.New("no TOS session cookies in request")
	}
	return c, nil
}

// storeCookies captures Set-Cookie values (csrf token, session id).
func (c *Client) storeCookies(resp *http.Response) {
	for _, ck := range resp.Cookies() {
		if ck.Value != "" {
			c.cookies[ck.Name] = ck.Value
		}
	}
}

func (c *Client) csrf() string { return c.cookies["X-Csrf-Token"] }

func (c *Client) url(path string) string { return c.base + path }

func (c *Client) send(req *http.Request) (*http.Response, error) {
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if tok := c.csrf(); tok != "" {
		req.Header.Set("X-Csrf-Token", tok)
	}
	var pairs []string
	for name, value := range c.cookies {
		pairs = append(pairs, name+"="+value)
	}
	if len(pairs) > 0 {
		req.Header.Set("Cookie", strings.Join(pairs, "; "))
	}
	resp, err := c.http.Do(req)
	if err == nil {
		c.storeCookies(resp)
	}
	return resp, err
}

func (c *Client) do(req *http.Request) (*http.Response, []byte, error) {
	resp, err := c.send(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp, raw, err
}

// Login performs the RSA login dance and stores the session.
func (c *Client) Login() error {
	// 1. prime cookies
	if _, _, err := c.do(mustRequest("GET", c.url("/"), nil)); err != nil {
		return fmt.Errorf("prime: %w", err)
	}
	// 2. ask for the RSA public key
	req := mustRequest("POST", c.url("/v2/login"), []byte("{}"))
	req.Header.Set("Content-Type", "application/json")
	resp, _, err := c.do(req)
	if err != nil {
		return fmt.Errorf("rsa request: %w", err)
	}
	tok := resp.Header.Get("X-Rsa-Token")
	if tok == "" {
		return fmt.Errorf("no X-Rsa-Token (status %d)", resp.StatusCode)
	}
	pemBytes, err := base64.StdEncoding.DecodeString(tok)
	if err != nil {
		return fmt.Errorf("decode rsa token: %w", err)
	}
	// the token is base64(PEM) — tnas_api.py's load_pem_public_key equivalent
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return errors.New("rsa token is not PEM")
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return fmt.Errorf("parse public key: %w", err)
	}
	rsaKey, ok := key.(*rsa.PublicKey)
	if !ok {
		return errors.New("rsa token is not an RSA public key")
	}
	// 3. encrypt and log in
	enc, err := rsa.EncryptPKCS1v15(rand.Reader, rsaKey, []byte(c.pwd))
	if err != nil {
		return err
	}
	body, _ := json.Marshal(map[string]string{
		"username": c.user,
		"password": base64.StdEncoding.EncodeToString(enc),
	})
	req2 := mustRequest("POST", c.url("/v2/login"), body)
	req2.Header.Set("Content-Type", "application/json")
	resp2, raw2, err := c.do(req2)
	if err != nil {
		return err
	}
	if resp2.StatusCode != 200 {
		return fmt.Errorf("login status %d", resp2.StatusCode)
	}
	var login struct{ Code json.RawMessage }
	if json.Unmarshal(raw2, &login) != nil || string(login.Code) == "false" {
		return errors.New("TOS login rejected; check address and credentials")
	}
	c.loggedIn = true
	return nil
}

// Get performs an authenticated GET of a /v2/ path, re-logging in once when
// the session has expired (password clients only — cookie clients just fail,
// they have no credentials of their own). The result is the raw JSON body.
func (c *Client) Get(path string) (json.RawMessage, error) {
	if !strings.HasPrefix(path, "/v2/") {
		return nil, errors.New("only /v2/ paths are allowed")
	}
	return c.getContext(context.Background(), path)
}

func (c *Client) getContext(ctx context.Context, path string) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if !c.loggedIn {
			if err := c.Login(); err != nil {
				return nil, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url(path), nil)
		if err != nil {
			return nil, err
		}
		resp, raw, err := c.do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == 401 || resp.StatusCode == 403 || isAuthFailure(raw) {
			if c.pwd == "" {
				return nil, errors.New("TOS session expired")
			}
			c.loggedIn = false
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("TOS GET %s: HTTP %d", req.URL.Path, resp.StatusCode)
		}
		var reply struct {
			Code json.RawMessage
			Msg  string
		}
		if json.Unmarshal(raw, &reply) != nil {
			return nil, errors.New("invalid TOS JSON response; check TOS address")
		}
		if string(reply.Code) == "false" {
			return nil, fmt.Errorf("TOS GET %s refused: %.200s", req.URL.Path, reply.Msg)
		}
		return raw, nil
	}
	return nil, errors.New("TOS authentication failed after re-login")
}

func isAuthFailure(raw json.RawMessage) bool {
	var envelope struct {
		Login *bool `json:"is_login"`
		Code  json.RawMessage
		Msg   string
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return false
	}
	return (envelope.Login != nil && !*envelope.Login) || string(envelope.Code) == "401" ||
		string(envelope.Code) == "403" || strings.Contains(envelope.Msg, "not logged in")
}

func mustRequest(method, url string, body []byte) *http.Request {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rdr)
	if err != nil {
		panic(err) // only on programmer error (bad method/url constants)
	}
	return req
}
