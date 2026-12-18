package authz

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ericbyz/pagent/internal/tosbridge"
)

// TOS cache tuning: the login/state round trip is a TOS API call and
// browsers send the Cookie header on every request.
const (
	tosCachePositive = 60 * time.Second
	tosCacheNegative = 15 * time.Second
	tosCacheMax      = 256
)

type tosCacheEntry struct {
	ok bool
	at time.Time
}

// TOSValidator validates browser TOS cookie headers against the
// configured TOS, caching results per cookie hash. Base may be swapped
// at runtime (the stored TOS config can change via Settings).
type TOSValidator struct {
	mu    sync.Mutex
	cache map[string]tosCacheEntry
	// Base resolves the TOS origin (e.g. https://nas:8443). Unset or
	// empty disables TOS passthrough.
	Base func() string
}

// NewTOSValidator builds the validator.
func NewTOSValidator() *TOSValidator {
	return &TOSValidator{cache: map[string]tosCacheEntry{}}
}

// Valid reports whether the request's TOS cookie header is a logged-in
// session on the configured TOS.
func (v *TOSValidator) Valid(cookieHeader string) bool {
	if strings.TrimSpace(cookieHeader) == "" {
		return false
	}
	base := ""
	if v.Base != nil {
		base = v.Base()
	}
	if strings.TrimSpace(base) == "" {
		return false
	}
	if _, err := url.Parse(base); err != nil {
		return false
	}
	sum := sha256.Sum256([]byte(cookieHeader))
	key := hex.EncodeToString(sum[:])
	now := time.Now()
	v.mu.Lock()
	if e, ok := v.cache[key]; ok {
		ttl := tosCacheNegative
		if e.ok {
			ttl = tosCachePositive
		}
		if now.Sub(e.at) < ttl {
			v.mu.Unlock()
			return e.ok
		}
	}
	v.mu.Unlock()

	ok := false
	if c, err := tosbridge.NewCookieClient(base, cookieHeader); err == nil {
		// /v2/login/state is on the read allowlist; any auth failure makes
		// getContext return an error for cookie clients.
		_, err := c.Get("/v2/login/state")
		ok = err == nil
	}

	v.mu.Lock()
	if len(v.cache) > tosCacheMax {
		v.cache = map[string]tosCacheEntry{}
	}
	v.cache[key] = tosCacheEntry{ok: ok, at: now}
	v.mu.Unlock()
	return ok
}
