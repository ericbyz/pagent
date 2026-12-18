package authz

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// Sessions is the memory-only local admin session store: a host restart
// logs browsers out. Tokens are 32 random bytes, hex-encoded.
type Sessions struct {
	mu      sync.Mutex
	entries map[string]time.Time
	ttl     time.Duration
}

// NewSessions builds the store with the given session lifetime.
func NewSessions(ttl time.Duration) *Sessions {
	return &Sessions{entries: map[string]time.Time{}, ttl: ttl}
}

// New issues a token and returns its expiry.
func (s *Sessions) New() (token string, expiry time.Time) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic("authz: crypto/rand unavailable: " + err.Error())
	}
	token = hex.EncodeToString(buf)
	expiry = time.Now().Add(s.ttl)
	s.mu.Lock()
	now := time.Now()
	for k, exp := range s.entries {
		if now.After(exp) {
			delete(s.entries, k)
		}
	}
	s.entries[token] = expiry
	s.mu.Unlock()
	return token, expiry
}

// Valid reports whether the token is live.
func (s *Sessions) Valid(token string) bool {
	if token == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.entries[token]
	return ok && time.Now().Before(exp)
}

// Drop invalidates one token (logout).
func (s *Sessions) Drop(token string) {
	s.mu.Lock()
	delete(s.entries, token)
	s.mu.Unlock()
}
