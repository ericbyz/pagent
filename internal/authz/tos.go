package authz

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/ericbyz/pagent/internal/tosbridge"
)

// TOS cache tuning: the desktop/init round trip is a TOS API call and
// browsers send the Cookie header on every request.
const (
	tosCachePositive = 60 * time.Second
	tosCacheNegative = 15 * time.Second
	tosCacheMax      = 256
)

type tosCacheEntry struct {
	sub *Subject // nil = known-bad header (negative cache)
	at  time.Time
}

// TOSValidator resolves browser TOS cookie headers into Subjects against
// the configured TOS, caching results per cookie hash (authz Phase C).
// Base may be swapped at runtime via the Base resolver.
type TOSValidator struct {
	mu     sync.Mutex
	cache  map[string]tosCacheEntry
	access map[string]accessCacheEntry
	// Base resolves the TOS origin (e.g. http://127.0.0.1:8181). Unset or
	// empty disables TOS identity (fail-closed).
	Base func() string
}

// NewTOSValidator builds the validator.
func NewTOSValidator() *TOSValidator {
	return &TOSValidator{
		cache:  map[string]tosCacheEntry{},
		access: map[string]accessCacheEntry{},
	}
}

// ErrUnauthorized is returned when the cookie header is structurally bad or
// TOS rejects it (not logged in / TOS unreachable). Callers map it to 401.
var ErrUnauthorized = errors.New("tos session invalid")

// Identify resolves the request's TOS cookie header into a Subject:
//
//  1. channel check (guide §8.10): the header must carry BOTH TMSESSNAME and
//     X-Csrf-Token cookies; a request-level X-Csrf-Token header, when
//     present, must equal the cookie value (the /v2/proxy channel contract).
//  2. TOS validation: /v2/desktop/init as the cookie client — one round
//     trip yields is_login AND the identity (tosuser, user_role).
//
// Results are cached per cookie-header hash (positive 60s, negative 15s).
func (v *TOSValidator) Identify(cookieHeader string, csrfHeader string) (*Subject, error) {
	if strings.TrimSpace(cookieHeader) == "" {
		return nil, ErrUnauthorized
	}
	// §8.10: both platform cookies are mandatory in the passthrough header.
	cks := parseCookieHeader(cookieHeader)
	if cks["TMSESSNAME"] == "" || cks["X-Csrf-Token"] == "" {
		return nil, ErrUnauthorized
	}
	// when the client sends the CSRF header (our web UI always does), it
	// must match the cookie — the platform proxy channel contract.
	if csrfHeader != "" && csrfHeader != cks["X-Csrf-Token"] {
		return nil, ErrUnauthorized
	}

	base := ""
	if v.Base != nil {
		base = v.Base()
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return nil, ErrUnauthorized
	}
	if _, err := url.Parse(base); err != nil {
		return nil, ErrUnauthorized
	}

	sum := sha256.Sum256([]byte(cookieHeader))
	key := hex.EncodeToString(sum[:])
	now := time.Now()
	v.mu.Lock()
	if e, ok := v.cache[key]; ok {
		ttl := tosCacheNegative
		if e.sub != nil {
			ttl = tosCachePositive
		}
		if now.Sub(e.at) < ttl {
			v.mu.Unlock()
			if e.sub == nil {
				return nil, ErrUnauthorized
			}
			return e.sub, nil
		}
	}
	v.mu.Unlock()

	sub := v.identify(base, cookieHeader)

	v.mu.Lock()
	if len(v.cache) > tosCacheMax {
		v.cache = map[string]tosCacheEntry{}
	}
	if sub == nil {
		v.cache[key] = tosCacheEntry{sub: nil, at: now}
	} else {
		v.cache[key] = tosCacheEntry{sub: sub, at: now}
	}
	v.mu.Unlock()
	if sub == nil {
		return nil, ErrUnauthorized
	}
	return sub, nil
}

// identify performs the actual TOS round trip; nil on any failure
// (fail-closed: TOS unreachable is a rejection, never a fallback).
func (v *TOSValidator) identify(base, cookieHeader string) *Subject {
	c, err := tosbridge.NewCookieClient(base, cookieHeader)
	if err != nil {
		return nil
	}
	raw, err := c.Get("/v2/desktop/init")
	if err != nil {
		return nil
	}
	var envelope struct {
		Login *bool `json:"is_login"`
		Code  json.RawMessage
		Data  struct {
			TosUser  string `json:"tosuser"`
			UserRole int    `json:"user_role"`
		}
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return nil
	}
	if envelope.Login != nil && !*envelope.Login {
		return nil
	}
	if string(envelope.Code) == "false" {
		return nil
	}
	name := strings.TrimSpace(envelope.Data.TosUser)
	if name == "" {
		return nil
	}
	return &Subject{
		Name:   name,
		Role:   envelope.Data.UserRole,
		Admin:  envelope.Data.UserRole == 0,
		Cookie: cookieHeader,
	}
}

type accessCacheEntry struct {
	allow bool
	at    time.Time
}

// AppAccess reports whether the session's user is authorized for appID on
// the platform (control-panel per-user grants; admins always pass — the
// /validate semantics). Cached 60s positive / 15s negative per cookie hash.
func (v *TOSValidator) AppAccess(cookieHeader, csrfHeader, appID string) bool {
	if sub, err := v.Identify(cookieHeader, csrfHeader); err == nil && sub.Admin {
		return true
	}
	base := ""
	if v.Base != nil {
		base = v.Base()
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return false
	}
	sum := sha256.Sum256([]byte(appID + "|" + cookieHeader))
	key := hex.EncodeToString(sum[:])
	now := time.Now()
	v.mu.Lock()
	if e, ok := v.access[key]; ok {
		ttl := tosCacheNegative
		if e.allow {
			ttl = tosCachePositive
		}
		if now.Sub(e.at) < ttl {
			v.mu.Unlock()
			return e.allow
		}
	}
	v.mu.Unlock()

	allow := false
	if c, err := tosbridge.NewCookieClient(base, cookieHeader); err == nil {
		if raw, err := c.Get("/v2/app/check_access/" + appID); err == nil {
			var envelope struct {
				Code json.RawMessage
				Data *bool
			}
			if json.Unmarshal(raw, &envelope) == nil && string(envelope.Code) != "false" && envelope.Data != nil {
				allow = *envelope.Data
			}
		}
	}

	v.mu.Lock()
	if len(v.access) > tosCacheMax {
		v.access = map[string]accessCacheEntry{}
	}
	v.access[key] = accessCacheEntry{allow: allow, at: now}
	v.mu.Unlock()
	return allow
}

// parseCookieHeader splits a raw Cookie header into a name→value map
// (first occurrence wins, matching browser semantics closely enough
// for the platform's two fixed names).
func parseCookieHeader(header string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(header, ";") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && kv[0] != "" {
			if _, dup := out[kv[0]]; !dup {
				out[kv[0]] = kv[1]
			}
		}
	}
	return out
}
