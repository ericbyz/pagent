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
//
// Tokens carry their OWNER (the TOS user the session runs for, authz
// Phase C): bridge calls reach tenant-scoped state through the owner, so a
// child can never read another user's data even if it tries.
var (
	tokensMu sync.RWMutex
	tokens   = map[string]string{} // token -> owner (TOS username)
)

// NewBridgeToken mints a random token owned by `owner` and registers it.
// The returned release func removes it again (idempotent); Session.Close
// calls it.
func NewBridgeToken(owner string) (token string, release func()) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand failing means the host keyring is broken; refuse to run
		// with a predictable token.
		panic("agent: crypto/rand unavailable: " + err.Error())
	}
	token = hex.EncodeToString(buf)
	tokensMu.Lock()
	tokens[token] = owner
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

// ValidBridgeToken reports whether tok is a live child's token and returns
// its owner ("" owner = legacy/ownerless, treated as valid but tenant-less).
func ValidBridgeToken(tok string) (owner string, ok bool) {
	if tok == "" {
		return "", false
	}
	tokensMu.RLock()
	defer tokensMu.RUnlock()
	owner, ok = tokens[tok]
	return owner, ok
}
