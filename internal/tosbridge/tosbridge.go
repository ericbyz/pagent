// Package tosbridge talks to the TOS web API. After authz Phase C there is
// no stored account and no login: the only credential is the requesting
// user's own browser session (NewCookieClient), forwarded verbatim. Acting
// as that user is the privilege model — TOS enforces their share
// permissions server-side; pagent cannot outrange them.
package tosbridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

var ErrSessionExpired = errors.New("TOS session expired")

// Client is a TOS session reusing the browser's cookies, safe for one
// request at a time (the bridge serializes tool calls anyway).
type Client struct {
	mu       sync.Mutex
	base     string
	cookies  map[string]string
	http     *http.Client
	loggedIn bool
}

// ClientAPI is the TOS surface the server consumes.
type ClientAPI interface {
	Get(path string) (json.RawMessage, error)
}

// NewCookieClient builds a client that reuses the browser's TOS session:
// cookies are host-scoped (ports don't matter), so a user who is logged
// into the TOS web UI carries the session to pagent. No re-login: an
// expired session is an error (the user must re-authenticate with TOS).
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
			if _, exists := c.cookies[kv[0]]; !exists {
				c.cookies[kv[0]] = kv[1]
			}
		}
	}
	// the session cookie name is fixed on TOS 7 (TMSESSNAME) but require
	// only "some cookies" so a platform rename fails closed, not open
	if len(c.cookies) == 0 {
		return nil, errors.New("no TOS session cookies in request")
	}
	return c, nil
}

// storeCookies captures Set-Cookie values (the rotating CSRF token).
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

// Get performs an authenticated GET of a /v2/ path. The result is the raw
// JSON body. Cookie clients never re-login: auth failure is terminal.
func (c *Client) Get(path string) (json.RawMessage, error) {
	if !strings.HasPrefix(path, "/v2/") {
		return nil, errors.New("only /v2/ paths are allowed")
	}
	return c.getContext(context.Background(), path)
}

func (c *Client) getContext(ctx context.Context, path string) (json.RawMessage, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.loggedIn {
		return nil, ErrSessionExpired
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
		return nil, ErrSessionExpired
	}
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("TOS GET " + req.URL.Path + ": HTTP " + itoa(resp.StatusCode))
	}
	var reply struct {
		Code json.RawMessage
		Msg  string
	}
	if json.Unmarshal(raw, &reply) != nil {
		return nil, errors.New("invalid TOS JSON response; check TOS address")
	}
	if string(reply.Code) == "false" {
		return nil, errors.New("TOS GET " + req.URL.Path + " refused: " + truncate(reply.Msg, 200))
	}
	return raw, nil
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

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
