// Session-file management: pi persists each conversation as a JSONL tree
// (docs/session-format.md). The host scans the session directory, extracts
// a display title from the first user message, and switches the live child
// between sessions on demand.
package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// SessionInfo describes one persisted conversation.
type SessionInfo struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	Title   string `json:"title"`
	Current bool   `json:"current"`
}

type sessionHeader struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

type sessionMessage struct {
	Type    string `json:"type"`
	Message struct {
		Role    string `json:"role"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
}

// scanSession reads one JSONL file: header id + first user text as title.
// Only the first 64 KiB are read — long sessions must not slow listing.
func scanSession(path string) (SessionInfo, bool) {
	f, err := os.Open(path)
	if err != nil {
		return SessionInfo{}, false
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 32*1024), 64*1024)
	info := SessionInfo{Path: path}
	gotHeader := false
	for sc.Scan() && sc.Bytes()[0] == '{' {
		if !gotHeader {
			var h sessionHeader
			if err := json.Unmarshal(sc.Bytes(), &h); err != nil || h.Type != "session" {
				return SessionInfo{}, false // not a session file
			}
			info.ID = h.ID
			gotHeader = true
			continue
		}
		var m sessionMessage
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			continue
		}
		if m.Type == "message" && m.Message.Role == "user" {
			for _, c := range m.Message.Content {
				if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
					t := strings.TrimSpace(c.Text)
					if len(t) > 60 {
						t = t[:60] + "…"
					}
					info.Title = t
					break
				}
			}
			break // title found; stop reading
		}
	}
	if !gotHeader {
		return SessionInfo{}, false
	}
	if info.Title == "" {
		info.Title = "(empty conversation)"
	}
	return info, true
}

// ListSessions scans dir for *.jsonl conversations, newest first, marking
// currentID (empty = the live child has no file yet, i.e. unsaved new chat).
func ListSessions(dir, currentID string) []SessionInfo {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type dated struct {
		SessionInfo
		modTime int64
	}
	var out []dated
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		info, ok := scanSession(path)
		if !ok {
			continue
		}
		st, err := e.Info()
		if err == nil {
			info.Current = info.ID != "" && info.ID == currentID
			out = append(out, dated{info, st.ModTime().UnixNano()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].modTime > out[j].modTime })
	result := make([]SessionInfo, 0, len(out))
	for _, d := range out {
		result = append(result, d.SessionInfo)
	}
	return result
}

// CurrentSessionID asks the live child for its session id (empty when it
// has none, e.g. --no-session or a fresh unsaved conversation).
func (s *Session) CurrentSessionID(ctx context.Context) string {
	raw, err := s.Request(ctx, "get_state", nil)
	if err != nil {
		return ""
	}
	var resp struct {
		Data struct {
			SessionID string `json:"sessionId"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return ""
	}
	return resp.Data.SessionID
}

// SwitchTo loads another persisted conversation into the live child.
func (s *Session) SwitchTo(ctx context.Context, sessionPath string) error {
	if sessionPath == "" {
		return errors.New("missing session path")
	}
	if _, err := os.Stat(sessionPath); err != nil {
		return err
	}
	_, err := s.Request(ctx, "switch_session", map[string]any{"sessionPath": sessionPath})
	return err
}

// RemoveSession deletes a persisted conversation file. Paths must live in
// the session directory and carry the .jsonl suffix.
func RemoveSession(dir, path string) error {
	clean := filepath.Clean(path)
	if !strings.HasSuffix(clean, ".jsonl") || filepath.Dir(clean) != filepath.Clean(dir) {
		return errors.New("invalid session path")
	}
	return os.Remove(clean)
}
