package agent

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
)

// Bridge tokens authenticate the pi children's loopback HTTP calls to the
// host (SEC-3 in docs/review-2026-12-17.md): a request with only a loopback
// source address is not enough. Every spawned session mints a fresh token,
// delivered to the child through its environment; the token dies with the
// session. The registry is process-global because automation sessions are
// spawned outside the Manager.
var (
	tokensMu sync.RWMutex
	tokens   = map[string]struct{}{}
)

// NewBridgeToken mints a random token and registers it. The returned release
// func removes it again (idempotent); Session.Close calls it.
func NewBridgeToken() (token string, release func()) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand failing means the host keyring is broken; refuse to run
		// with a predictable token.
		panic("agent: crypto/rand unavailable: " + err.Error())
	}
	token = hex.EncodeToString(buf)
	tokensMu.Lock()
	tokens[token] = struct{}{}
	tokensMu.Unlock()
	var once sync.Once
	return token, func() {
		once.Do(func() {
			tokensMu.Lock()
			delete(tokens, token)
			tokensMu.Unlock()
		})
	}
}

// ValidBridgeToken reports whether tok is a live child's token.
func ValidBridgeToken(tok string) bool {
	if tok == "" {
		return false
	}
	tokensMu.RLock()
	defer tokensMu.RUnlock()
	_, ok := tokens[tok]
	return ok
}
