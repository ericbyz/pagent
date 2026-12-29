// Session-file management: pi persists each conversation as a JSONL tree
// (docs/session-format.md). The host scans the session directory, extracts
// a display title from the first user message, and switches the live child
// between sessions on demand.
package agent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// SessionInfo describes one persisted conversation.
type SessionInfo struct {
	ID      string `json:"id"`
	Path    string `json:"path"`
	Title   string `json:"title"`
	Current bool   `json:"current"`
}

// Pi persists the entire skill body in the first message. Keep instructions
// and server paths out of generated session titles.
func skillCommandTitle(text string) string {
	rest, ok := strings.CutPrefix(text, "<skill name=\"")
	if !ok {
		return text
	}
	name, rest, ok := strings.Cut(rest, "\" location=\"")
	if !ok || name == "" || strings.ContainsAny(name, " \n\"") {
		return text
	}
	_, rest, ok = strings.Cut(rest, "\">\nReferences are relative to ")
	if !ok {
		return text
	}
	_, args, ok := strings.Cut(rest, "\n</skill>")
	if !ok || (args != "" && !strings.HasPrefix(args, "\n\n")) {
		return text
	}
	return strings.TrimSpace("/skill:" + name + " " + strings.TrimSpace(args))
}

type sessionHeader struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"` // display name set via set_session_name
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

type sessionInfoLine struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

// scanMaxBytes bounds how much of a session file listing reads; long
// sessions must not slow the sidebar.
const scanMaxBytes = 512 * 1024

// scanSession reads one JSONL file: header id, first user text as fallback
// title, and any session_info rename line (pi appends it at the end, it
// does not rewrite the header).
func scanSession(path string) (SessionInfo, bool) {
	f, err := os.Open(path)
	if err != nil {
		return SessionInfo{}, false
	}
	defer f.Close()

	sc := bufio.NewScanner(io.LimitReader(f, scanMaxBytes))
	sc.Buffer(make([]byte, 32*1024), 256*1024)
	info := SessionInfo{Path: path}
	gotHeader := false
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		if !gotHeader {
			var h sessionHeader
			if err := json.Unmarshal(line, &h); err != nil || h.Type != "session" {
				return SessionInfo{}, false // not a session file
			}
			info.ID = h.ID
			info.Title = strings.TrimSpace(h.Name) // header name (newer pi)
			gotHeader = true
			continue
		}
		// rename marker: keep the last non-empty name seen
		var si sessionInfoLine
		if json.Unmarshal(line, &si) == nil && si.Type == "session_info" && strings.TrimSpace(si.Name) != "" {
			info.Title = strings.TrimSpace(si.Name)
			continue
		}
		if info.Title != "" {
			continue // renamed already; no need to mine the first prompt
		}
		var m sessionMessage
		if err := json.Unmarshal(line, &m); err != nil {
			continue
		}
		if m.Type == "message" && m.Message.Role == "user" {
			for _, c := range m.Message.Content {
				if c.Type == "text" && strings.TrimSpace(c.Text) != "" {
					t := skillCommandTitle(strings.TrimSpace(c.Text))
					if runes := []rune(t); len(runes) > 60 {
						t = string(runes[:60]) + "…" // by rune: byte cuts split CJK
					}
					info.Title = t
					break
				}
			}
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

// SessionIDFromPath reads just the session header line and returns the id
// ("" when the file is not a pi session).
func SessionIDFromPath(path string) string {
	info, ok := scanSession(path)
	if !ok {
		return ""
	}
	return info.ID
}

// ---- parsed-file cache: the sidebar must not rescan every JSONL on every
// call (P1-10); identity is size+mtime, so writes invalidate naturally ----

type scanCacheEntry struct {
	size, mtime int64
	info        SessionInfo
}

var (
	scanCacheMu sync.Mutex
	scanCache   = map[string]scanCacheEntry{}
)

func cachedSessionInfo(path string) (SessionInfo, bool) {
	st, err := os.Stat(path)
	if err != nil || !st.Mode().IsRegular() {
		scanCacheMu.Lock()
		delete(scanCache, path)
		scanCacheMu.Unlock()
		return SessionInfo{}, false
	}
	size, mtime := st.Size(), st.ModTime().UnixNano()
	scanCacheMu.Lock()
	e, ok := scanCache[path]
	scanCacheMu.Unlock()
	if ok && e.size == size && e.mtime == mtime {
		return e.info, true
	}
	info, ok2 := scanSession(path)
	if !ok2 {
		return SessionInfo{}, false
	}
	scanCacheMu.Lock()
	scanCache[path] = scanCacheEntry{size, mtime, info}
	scanCacheMu.Unlock()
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
		info, ok := cachedSessionInfo(path)
		if !ok {
			continue
		}
		if st, err := e.Info(); err == nil {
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

// LatestSessionPath returns the most recently modified session file in dir
// ("" when none) — the conversation a fresh UI would be looking at.
func LatestSessionPath(dir string) string {
	sessions := ListSessions(dir, "")
	if len(sessions) == 0 {
		return ""
	}
	return sessions[0].Path
}

// validSessionPath is the shared rule for session-path parameters: a
// .jsonl file directly inside the sessions directory (SEC-5).
func validSessionPath(dir, path string) error {
	clean := filepath.Clean(path)
	if !strings.HasSuffix(clean, ".jsonl") || filepath.Dir(clean) != filepath.Clean(dir) {
		return errors.New("invalid session path")
	}
	return nil
}

// RenameSessionFile renames a persisted conversation without loading it
// (P1-10): pi stores the display name as a session_info entry in the JSONL
// (docs/session-format.md), so appending one lands exactly like an
// interactive rename — and the live child stays on its conversation.
// The entry must chain to the file's current leaf: pi treats a null
// parentId as a new root and would show the renamed conversation as empty.
func RenameSessionFile(dir, path, name string) error {
	if err := validSessionPath(dir, path); err != nil {
		return err
	}
	info, ok := cachedSessionInfo(path)
	if !ok || info.ID == "" {
		return errors.New("not a session file")
	}
	parent := lastEntryID(path)
	if parent == "" {
		return errors.New("session has no entries to chain the rename to")
	}
	var rnd [4]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return err
	}
	entry, err := json.Marshal(map[string]any{
		"type":      "session_info",
		"id":        hex.EncodeToString(rnd[:]),
		"parentId":  parent,
		"timestamp": time.Now().UTC().Format("2006-01-02T15:04:05.000Z"),
		"name":      name,
	})
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open session: %w", err)
	}
	defer f.Close()
	_, err = f.Write(append(entry, '\n'))
	return err
}

// lastEntryID returns the id of the final tree entry in the file ("" when
// none). The session header's id is skipped: it names the conversation, not
// a tree node.
func lastEntryID(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, 64<<20))
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	last := ""
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var probe struct {
			ID   string `json:"id"`
			Type string `json:"type"`
		}
		if json.Unmarshal(line, &probe) != nil || probe.Type == "session" || probe.ID == "" {
			continue
		}
		last = probe.ID
	}
	return last
}

// SessionMessage is one displayable message projected out of a session
// file, matching the shape of pi's RPC get_messages data, including
// the fields needed to match tool results.
type SessionMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCallID string          `json:"toolCallId,omitempty"`
	ToolName   string          `json:"toolName,omitempty"`
	IsError    bool            `json:"isError,omitempty"`
}

// ReadSessionMessages returns the messages of a session file in stored
// order, projected the same way the web client consumes RPC history.
func ReadSessionMessages(path string, maxMessages int) ([]SessionMessage, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(io.LimitReader(f, 64<<20))
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	var out []SessionMessage
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var probe struct {
			Type    string         `json:"type"`
			Message SessionMessage `json:"message"`
		}
		if json.Unmarshal(line, &probe) != nil || probe.Type != "message" {
			continue
		}
		out = append(out, probe.Message)
		if maxMessages > 0 && len(out) >= maxMessages {
			break
		}
	}
	return out, sc.Err()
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
