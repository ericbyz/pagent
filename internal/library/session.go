package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
)

// Session is the delegated TOS login: the browser's TOS cookies, captured
// when the user opens the library page (they are logged into the TOS web UI
// on the same host, and cookies are host-scoped across ports). Background
// scans reuse this session to walk TOS-managed volumes AS the user instead
// of needing filesystem grants for the service account. 0600: it is a
// credential.
type Session struct {
	Cookie string `json:"cookie"`
	Base   string `json:"base"` // TOS web API base URL
}

// LoadSession reads the delegated session; a missing file means none yet.
func LoadSession(path string) (Session, error) {
	var s Session
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("read %s: %w", path, err)
	}
	err = json.Unmarshal(data, &s)
	return s, err
}

// SaveSession stores the delegated TOS session atomically.
func SaveSession(path string, s Session) error {
	if s.Cookie == "" {
		return os.Remove(path) // empty capture clears the delegation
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
