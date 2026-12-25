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

// Session rejection and TOS outages must lead to different recovery actions.
var ErrUnavailable = errors.New("TOS validation unavailable")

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
	if u, err := url.Parse(base); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return nil, ErrUnavailable
	}

	sum := sha256.Sum256([]byte(base + "|" + cookieHeader))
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

	sub, err := v.identify(base, cookieHeader)
	if err != nil && !errors.Is(err, ErrUnauthorized) {
		return nil, err // never cache a temporary outage as a logged-out session
	}

	v.mu.Lock()
	if len(v.cache) > tosCacheMax {
		v.cache = map[string]tosCacheEntry{}
	}
	v.cache[key] = tosCacheEntry{sub: sub, at: now}
	v.mu.Unlock()
	if sub == nil {
		return nil, ErrUnauthorized
	}
	return sub, nil
}

func sessionError(err error) error {
	if errors.Is(err, tosbridge.ErrSessionExpired) {
		return ErrUnauthorized
	}
	return ErrUnavailable
}

func (v *TOSValidator) identify(base, cookieHeader string) (*Subject, error) {
	c, err := tosbridge.NewCookieClient(base, cookieHeader)
	if err != nil {
		return nil, ErrUnauthorized
	}
	raw, err := c.Get("/v2/desktop/init")
	if err != nil {
		return nil, sessionError(err)
	}
	var envelope struct {
		Login *bool `json:"is_login"`
		Data  struct {
			TosUser  string `json:"tosuser"`
			UserRole *int   `json:"user_role"`
			Role     string `json:"role"`
		}
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return nil, ErrUnavailable
	}
	name := strings.TrimSpace(envelope.Data.TosUser)
	if name == "" || (envelope.Login != nil && !*envelope.Login) {
		return nil, ErrUnauthorized
	}
	// Older TOS uses numeric 0, newer TOS also exposes the root group.
	// Missing numeric fields must never confer administrator rights.
	role := -1
	if envelope.Data.UserRole != nil {
		role = *envelope.Data.UserRole
	}
	admin := role == 0 || strings.EqualFold(strings.TrimSpace(envelope.Data.Role), "root")
	return &Subject{Name: name, Role: role, Admin: admin, Cookie: cookieHeader}, nil
}

type accessCacheEntry struct {
	allow bool
	at    time.Time
}

// Authorize checks application access only after validating the session.
// An authenticated user without a grant is distinct from a failed check.
func (v *TOSValidator) Authorize(cookieHeader, csrfHeader, appID string) (*Subject, bool, error) {
	sub, err := v.Identify(cookieHeader, csrfHeader)
	if err != nil {
		return nil, false, err
	}
	if sub.Admin {
		return sub, true, nil
	}
	allowed, err := v.appAccess(cookieHeader, appID)
	return sub, allowed, err
}

func (v *TOSValidator) appAccess(cookieHeader, appID string) (bool, error) {
	base := ""
	if v.Base != nil {
		base = v.Base()
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return false, ErrUnavailable
	}
	sum := sha256.Sum256([]byte(base + "|" + appID + "|" + cookieHeader))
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
			return e.allow, nil
		}
	}
	v.mu.Unlock()

	c, err := tosbridge.NewCookieClient(base, cookieHeader)
	if err != nil {
		return false, ErrUnauthorized
	}
	raw, err := c.Get("/v2/app/check_access/" + appID)
	if err != nil {
		return false, sessionError(err)
	}
	var envelope struct{ Data *bool }
	if json.Unmarshal(raw, &envelope) != nil || envelope.Data == nil {
		return false, ErrUnavailable
	}
	allow := *envelope.Data

	v.mu.Lock()
	if len(v.access) > tosCacheMax {
		v.access = map[string]accessCacheEntry{}
	}
	v.access[key] = accessCacheEntry{allow: allow, at: now}
	v.mu.Unlock()
	return allow, nil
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
