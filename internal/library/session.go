package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"
)

// Session is the delegated TOS login: the browser's TOS cookies, captured
// when the user opens the library page (they are logged into the TOS web UI
// on the same host, and cookies are host-scoped across ports). Background
// scans reuse this session to walk TOS-managed volumes AS the user instead
// of needing filesystem grants for the service account. 0600: it is a
// credential, and a time-limited one (SEC-6): a stale capture stops working
// so logout/password changes cut it off within hours, not weeks.
type Session struct {
	Cookie     string `json:"cookie"`
	Base       string `json:"base"` // TOS web API base URL
	CapturedAt string `json:"captured_at,omitempty"`
}

// SessionTTL bounds how long a captured browser cookie keeps delegating.
const SessionTTL = 12 * time.Hour

// LoadSession reads the delegated session; a missing or expired file
// returns an empty Session.
func LoadSession(path string) (Session, error) {
	var s Session
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("read %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, err
	}
	if s.Cookie == "" {
		return Session{}, nil
	}
	if at, err := time.Parse(time.RFC3339, s.CapturedAt); err != nil || time.Since(at) > SessionTTL {
		return Session{}, nil // never captured, or stale: no delegation
	}
	return s, nil
}

// SaveSession stores the delegated TOS session atomically.
func SaveSession(path string, s Session) error {
	if s.Cookie == "" {
		return os.Remove(path) // empty capture clears the delegation
	}
	if s.CapturedAt == "" {
		s.CapturedAt = time.Now().Format(time.RFC3339)
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
