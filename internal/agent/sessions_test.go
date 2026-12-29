package agent

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeSessionFile(t *testing.T, dir, id, name, firstUser string) string {
	t.Helper()
	lines := []map[string]any{{
		"type": "session",
		"id":   id,
	}, {
		"type":     "message",
		"id":       "ent0001",
		"parentId": nil,
		"message": map[string]any{
			"role": "user",
			"content": []map[string]string{
				{"type": "text", "text": firstUser},
			},
		},
	}, {
		"type":     "message",
		"id":       "ent0002",
		"parentId": "ent0001",
		"message": map[string]any{
			"role": "assistant",
			"content": []map[string]string{
				{"type": "text", "text": "ok"},
			},
		},
	}}
	path := filepath.Join(dir, id+".jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	enc := json.NewEncoder(f)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	if name != "" {
		if err := RenameSessionFile(dir, path, name); err != nil {
			t.Fatalf("RenameSessionFile: %v", err)
		}
	}
	return path
}

func TestRenameSessionFile(t *testing.T) {
	dir := t.TempDir()
	path := writeSessionFile(t, dir, "sess-1", "", "hello")

	// rename lands as a session_info entry and the scan sees the new title
	if err := RenameSessionFile(dir, path, "项目备份讨论"); err != nil {
		t.Fatal(err)
	}
	info, ok := scanSession(path)
	if !ok {
		t.Fatal("session unreadable after rename")
	}
	if info.Title != "项目备份讨论" {
		t.Fatalf("title = %q, want renamed title", info.Title)
	}

	// path validation: only .jsonl files inside dir
	if err := RenameSessionFile(dir, filepath.Join(dir, "no.jsonl"), "x"); err == nil {
		t.Fatal("missing file accepted")
	}
	if err := RenameSessionFile(dir, "../escape.jsonl", "x"); err == nil {
		t.Fatal("path outside sessions dir accepted")
	}
}

func TestListSessionsCacheSeesRename(t *testing.T) {
	dir := t.TempDir()
	path := writeSessionFile(t, dir, "sess-2", "", "first prompt")

	if got := ListSessions(dir, ""); len(got) != 1 || got[0].Title != "first prompt" {
		t.Fatalf("initial list = %+v", got)
	}
	// rename bumps mtime; the cache must serve the new title
	time.Sleep(10 * time.Millisecond)
	if err := RenameSessionFile(dir, path, "renamed"); err != nil {
		t.Fatal(err)
	}
	got := ListSessions(dir, "")
	if len(got) != 1 || got[0].Title != "renamed" {
		t.Fatalf("cached list after rename = %+v", got)
	}
	if LatestSessionPath(dir) != path {
		t.Fatalf("LatestSessionPath = %q", LatestSessionPath(dir))
	}
}

func TestReadSessionMessagesProjection(t *testing.T) {
	dir := t.TempDir()
	path := writeSessionFile(t, dir, "sess-3", "", "问题")

	msgs, err := ReadSessionMessages(path, 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("messages = %d, want 2", len(msgs))
	}
	if msgs[0].Role != "user" || msgs[1].Role != "assistant" {
		t.Fatalf("roles = %q %q", msgs[0].Role, msgs[1].Role)
	}
	var content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(msgs[0].Content, &content); err != nil {
		t.Fatal(err)
	}
	if len(content) != 1 || content[0].Text != "问题" {
		t.Fatalf("content = %+v", content)
	}
}

func TestReapIfIdle(t *testing.T) {
	dir := t.TempDir()
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	m := NewManager("", "", "", dir, "", "", "", "", dir, "", logger)

	// The fake child answers get_state, then exits asynchronously on Close.
	s, _ := newTestSession(t)
	m.SetSession(s)
	m.mu.Lock()
	m.lastActivity.Store(time.Now().Add(-time.Hour).UnixNano())
	m.mu.Unlock()

	m.reapIfIdle(15 * time.Minute)

	select {
	case <-s.Done:
		if m.Peek() != nil {
			t.Fatal("session not cleared from manager")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("idle session was not reaped")
	}
	if m.resumePath != "" {
		t.Fatalf("resumePath = %q, want empty (session had no persisted id)", m.resumePath)
	}

	// fresh activity keeps a live child alive
	live, _ := newTestSession(t)
	m.SetSession(live)
	m.Touch()
	m.reapIfIdle(15 * time.Minute)
	if m.Peek() != live {
		t.Fatal("active session was reaped")
	}
	m.mu.Lock()
	if m.resumePath != "" {
		t.Fatalf("resumePath set on active session: %q", m.resumePath)
	}
	m.mu.Unlock()
	live.Close()
}

func TestReadSessionToolResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tools.jsonl")
	lines := `{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"read","arguments":{"path":"a"}}]}}
{"type":"message","message":{"role":"toolResult","toolCallId":"c1","toolName":"read","isError":true,"content":[{"type":"text","text":"denied"}],"details":{"internal":true}}}`
	if err := os.WriteFile(path, []byte(lines), 0600); err != nil {
		t.Fatal(err)
	}
	msgs, err := ReadSessionMessages(path, 500)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("messages=%v err=%v", msgs, err)
	}
	got, err := json.Marshal(msgs)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`"arguments":{"path":"a"}`, `"toolCallId":"c1"`, `"toolName":"read"`, `"isError":true`, `"text":"denied"`} {
		if !strings.Contains(string(got), part) {
			t.Errorf("missing %s in %s", part, got)
		}
	}
	if strings.Contains(string(got), "details") {
		t.Error("unexpected internal tool details")
	}
}

func TestSkillCommandTitle(t *testing.T) {
	block := "<skill name=\"meeting-minutes\" location=\"/path/SKILL.md\">\nReferences are relative to /path.\n\nExample instructions\n</skill>"
	for text, want := range map[string]string{
		block:              "/skill:meeting-minutes",
		block + "\n\n整理纪要": "/skill:meeting-minutes 整理纪要",
		"ordinary input":   "ordinary input",
	} {
		path := writeSessionFile(t, t.TempDir(), "test", "", text)
		if got, ok := scanSession(path); !ok || got.Title != want {
			t.Errorf("session title %q, want %q", got.Title, want)
		}
	}
}
