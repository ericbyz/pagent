// Package authz is the independent permission layer (review §16 /
// architecture.md「权限层目标形态」): identity resolution, session and
// TOS validation, CSRF, bridge scope and the login limiter live here;
// the server package keeps only thin HTTP transport (middleware, cookie
// writing, handlers). Later phases pull the tool policy and the file
// fence behind the same Decision interface and add the TOS user adapter.
package authz

// Authentication principals (SEC-1/2/3 in docs/review-2026-12-17.md):
// the API is LAN-reachable (open_path), so loopback alone proves
// nothing. Three principals are accepted:
//
//   - bridge: a live pi child presenting its per-spawn token
//     (X-Pagent-Token, registered in internal/agent). Scoped to the
//     endpoints the bridge actually calls.
//   - user via local admin session: a pagent_session cookie issued after
//     POST /api/auth/login against the hashed admin password (optional,
//     stored in DataDir/admin.json).
//   - user via TOS passthrough: the browser's TOS cookies are host-scoped,
//     so a user logged into the TOS web UI carries a valid session here.
//     Validated against TOS /v2/login/state with a short-lived cache.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"os"
	"time"
)

const (
	// PBKDF2Iterations is the OWASP 2023 recommendation for
	// PBKDF2-HMAC-SHA256.
	PBKDF2Iterations = 210000
	// SessionTTL is the local admin session lifetime.
	SessionTTL = 7 * 24 * time.Hour
)

// pbkdf2Key (stdlib-only; avoids a new dependency for one call site).
func pbkdf2Key(password, salt []byte, iterations, keyLen int) []byte {
	prf := hmac.New(sha256.New, password)
	hashLen := prf.Size()
	numBlocks := (keyLen + hashLen - 1) / hashLen
	var dk [sha256.Size]byte // keyLen is fixed at 32, one block
	if numBlocks != 1 {
		panic("authz: unsupported key length")
	}
	prf.Reset()
	prf.Write(salt)
	prf.Write([]byte{0, 0, 0, 1})
	u := prf.Sum(nil)
	copy(dk[:], u)
	for i := 1; i < iterations; i++ {
		prf.Reset()
		prf.Write(u)
		u = prf.Sum(nil)
		for j := range dk {
			dk[j] ^= u[j]
		}
	}
	return dk[:]
}

// adminState is the on-disk password record (DataDir/admin.json).
type adminState struct {
	Salt       string `json:"salt"`
	Hash       string `json:"hash"`
	Iterations int    `json:"iterations"`
}

// LocalAdmin manages the optional local administrator password and its
// file. The JSON shape matches earlier binaries: upgrades keep working.
type LocalAdmin struct {
	path string
}

// OpenLocalAdmin attaches the password store at path.
func OpenLocalAdmin(path string) *LocalAdmin { return &LocalAdmin{path: path} }

func (a *LocalAdmin) load() adminState {
	data, err := os.ReadFile(a.path)
	if err != nil {
		return adminState{}
	}
	var st adminState
	if json.Unmarshal(data, &st) != nil || st.Hash == "" {
		return adminState{}
	}
	return st
}

// PasswordSet reports whether a password is configured.
func (a *LocalAdmin) PasswordSet() bool { return a.load().Hash != "" }

// Verify checks a password in constant time.
func (a *LocalAdmin) Verify(password string) bool {
	st := a.load()
	if st.Hash == "" {
		return false
	}
	salt, err1 := hex.DecodeString(st.Salt)
	want, err2 := hex.DecodeString(st.Hash)
	if err1 != nil || err2 != nil {
		return false
	}
	iter := st.Iterations
	if iter < 1 {
		iter = PBKDF2Iterations
	}
	got := pbkdf2Key([]byte(password), salt, iter, sha256.Size)
	return subtle.ConstantTimeCompare(got, want) == 1
}

// SetPassword writes a new password hash atomically (0600).
func (a *LocalAdmin) SetPassword(password string) error {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	st := adminState{
		Salt:       hex.EncodeToString(salt),
		Hash:       hex.EncodeToString(pbkdf2Key([]byte(password), salt, PBKDF2Iterations, sha256.Size)),
		Iterations: PBKDF2Iterations,
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := a.path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, a.path)
}

// Service aggregates the authz building blocks behind one handle. The
// server (transport) holds this; later phases attach policy and fence
// decision backends here too.
type Service struct {
	Admin    *LocalAdmin
	Sessions *Sessions
	TOS      *TOSValidator
	Limiter  *LoginLimiter
}

// NewService builds the stack for one DataDir. The TOS origin resolver
// is wired by the caller (it reads the runtime TOS configuration).
func NewService(adminPath string) *Service {
	return &Service{
		Admin:    OpenLocalAdmin(adminPath),
		Sessions: NewSessions(SessionTTL),
		TOS:      NewTOSValidator(),
		Limiter:  NewLoginLimiter(),
	}
}
