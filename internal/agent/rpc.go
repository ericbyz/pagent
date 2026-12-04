// Package agent drives pi child processes over its RPC protocol
// (docs/rpc.md: one JSON object per line on stdin, responses and events
// interleaved on stdout).
//
// The host intentionally treats pi's events as opaque JSON: request/response
// correlation happens here, everything else is forwarded verbatim to the
// web UI over SSE. Only lines split on LF, never on U+2028/2029.
package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	rpcTimeout   = 30 * time.Second // bootstrap/get_state round trips
	promptQueued = "queued"
	stderrRing   = 8 // keep last N stderr lines for diagnostics
)

// Session is one pi RPC child process.
type Session struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdinMu sync.Mutex

	pendMu  sync.Mutex
	pending map[string]chan json.RawMessage
	nextID  int

	subsMu sync.Mutex
	subs   map[chan []byte]struct{}
	closed bool

	// runCtx/cancel own the child process lifetime: independent of any HTTP
	// request context (a request ctx cancels the moment the handler returns,
	// which would kill pi right after it answered).
	runCancel context.CancelFunc

	// fin is closed by Close(); the exit goroutine waits on it when there is
	// no real child process (test sessions built via newSession(nil, ...)).
	finOnce sync.Once
	fin     chan struct{}

	Done chan struct{}
	err  error

	stderrMu sync.Mutex
	stderr   []string

	logger *slog.Logger
}

// SpawnOptions describes one pi RPC child.
type SpawnOptions struct {
	PiPath      string
	BridgePath  string
	SessionsDir string // persisted-conversation directory
	WorkDir     string // the managed directory the agent may touch
	HostURL     string // loopback host URL the bridge extension calls back to
	AgentDir    string // pi's agent dir (models.json, settings)
	Model       string // "provider/model" pin; empty lets pi pick its default
	NoSession   bool   // fire-and-forget runs: leave no session files behind
	DataDir     string // host state dir; reads ui.json for the reply language
}

// ReadUILocale returns the language preference archived by the web UI:
// "auto", "zh-CN" or "en" ("" when unset/unreadable).
func ReadUILocale(dataDir string) string {
	if dataDir == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(dataDir, "ui.json"))
	if err != nil {
		return ""
	}
	var v struct {
		Locale string `json:"locale"`
	}
	if json.Unmarshal(data, &v) != nil {
		return ""
	}
	return v.Locale
}

// localeInstruction renders the system-prompt tail that pins the reply
// language; empty when the user follows the conversation language.
func localeInstruction(locale string) string {
	switch locale {
	case "zh-CN":
		return "Always respond in Simplified Chinese (简体中文), regardless of the language the user writes in."
	case "en":
		return "Always respond in English, regardless of the language the user writes in."
	}
	return ""
}

// Spawn starts a pi RPC child. The child outlives the calling context; use
// Close to stop it.
func Spawn(o SpawnOptions, logger *slog.Logger) (*Session, error) {
	if logger == nil {
		logger = slog.Default()
	}
	if _, err := os.Stat(o.PiPath); err != nil {
		return nil, fmt.Errorf("pi binary: %w", err)
	}
	if err := os.MkdirAll(o.WorkDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(o.AgentDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(o.SessionsDir, 0o755); err != nil {
		return nil, err
	}

	runCtx, cancel := context.WithCancel(context.Background())
	args := []string{
		"--mode", "rpc",
		"-e", o.BridgePath,
	}
	if o.NoSession {
		// scheduled prompts otherwise drop one JSONL per run into the
		// sessions directory, flooding the sidebar with ghost chats
		args = append(args, "--no-session")
	} else {
		args = append(args, "--session-dir", o.SessionsDir)
	}
	if o.Model != "" {
		args = append(args, "--model", o.Model)
	}
	cmd := exec.CommandContext(runCtx, o.PiPath, args...)
	cmd.Dir = o.WorkDir
	cmd.Env = append(os.Environ(),
		"PI_CODING_AGENT_DIR="+o.AgentDir,
		"PAGENT_HOST_URL="+o.HostURL,
		"PAGENT_TRUST_AUTO=yes",
		"PAGENT_ROOT_DIR="+o.WorkDir,
		"PI_OFFLINE=1", // no update checks or catalog refresh from pi.dev
	)
	if instr := localeInstruction(ReadUILocale(o.DataDir)); instr != "" {
		cmd.Env = append(cmd.Env, "PAGENT_LOCALE_INSTRUCTION="+instr)
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return nil, err
	}

	s := &Session{
		pending:   map[string]chan json.RawMessage{},
		subs:      map[chan []byte]struct{}{},
		Done:      make(chan struct{}),
		fin:       make(chan struct{}),
		runCancel: cancel,
		logger:    logger,
	}
	s.cmd, s.stdin = cmd, stdin

	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("start pi: %w", err)
	}
	s.startReaderGoroutines(stdout, stderr)
	if err := s.bootstrap(); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// newSession wires the pump goroutines for an already-started child. Split
// from Spawn so tests can drive the protocol over io.Pipe without exec.
func newSession(cmd *exec.Cmd, stdin io.WriteCloser, stdout, stderr io.Reader, logger *slog.Logger) *Session {
	s := &Session{
		pending: map[string]chan json.RawMessage{},
		subs:    map[chan []byte]struct{}{},
		Done:    make(chan struct{}),
		fin:     make(chan struct{}),
		logger:  logger,
	}
	s.cmd, s.stdin = cmd, stdin
	s.startReaderGoroutines(stdout, stderr)
	return s
}

func (s *Session) startReaderGoroutines(stdout, stderr io.Reader) {
	go s.readEvents(stdout)
	go s.collectStderr(stderr)
	go func() {
		var err error
		if s.cmd != nil {
			err = s.cmd.Wait()
		} else {
			// no real child (test session): exit when Close releases fin
			<-s.fin
		}
		s.stderrMu.Lock()
		s.err = err
		s.stderrMu.Unlock()
		s.closeSubs()
		close(s.Done)
		s.logger.Info("pi session exited", "err", err)
	}()
}

func (s *Session) bootstrap() error {
	// Make sure the child answers before handing it out.
	ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
	defer cancel()
	if _, err := s.Request(ctx, "get_state", nil); err != nil {
		return fmt.Errorf("pi rpc bootstrap: %w (stderr: %s)", err, s.StderrTail())
	}
	return nil
}

// Request sends one RPC command and waits for its response.
func (s *Session) Request(ctx context.Context, command string, payload map[string]any) (json.RawMessage, error) {
	s.pendMu.Lock()
	if s.closed {
		s.pendMu.Unlock()
		return nil, errors.New("session closed")
	}
	s.nextID++
	id := fmt.Sprintf("host-%d", s.nextID)
	ch := make(chan json.RawMessage, 1)
	s.pending[id] = ch
	s.pendMu.Unlock()

	msg := map[string]any{"id": id, "type": command}
	for k, v := range payload {
		msg[k] = v
	}
	if err := s.writeLine(msg); err != nil {
		s.dropPending(id)
		return nil, fmt.Errorf("send %s: %w", command, err)
	}

	if ctx == nil {
		ctx = context.Background()
	}
	select {
	case resp := <-ch:
		return resp, nil
	case <-ctx.Done():
		s.dropPending(id)
		return nil, ctx.Err()
	case <-time.After(rpcTimeout):
		s.dropPending(id)
		return nil, fmt.Errorf("%s timed out after %s", command, rpcTimeout)
	}
}

// Prompt queues a user message. Returns once pi accepts it; the answer
// streams through Subscribe().
func (s *Session) Prompt(ctx context.Context, message string) error {
	_, err := s.Request(ctx, "prompt", map[string]any{
		"message":           message,
		"streamingBehavior": promptQueued,
	})
	return err
}

// PromptAndWait sends a message and blocks until the turn settles, returning
// the streamed assistant text. Used by fire-and-forget callers (automations,
// run-now) that cannot watch the SSE stream themselves.
func (s *Session) PromptAndWait(ctx context.Context, message string, maxWait time.Duration) (string, error) {
	events, unsub := s.Subscribe()
	defer unsub()

	if err := s.Prompt(ctx, message); err != nil {
		return "", err
	}

	var text strings.Builder
	deadline := time.After(maxWait)
	for {
		select {
		case <-ctx.Done():
			return text.String(), ctx.Err()
		case <-deadline:
			return text.String(), nil // return partial content on timeout
		case raw, ok := <-events:
			if !ok {
				return text.String(), errors.New("session closed while waiting")
			}
			// pi's native message_update events carry assistantMessageEvent
			// as a TOP-LEVEL field (the SSE bridge forwards them verbatim)
			var ev struct {
				Type                  string `json:"type"`
				AssistantMessageEvent struct {
					Type  string `json:"type"`
					Delta string `json:"delta"`
				} `json:"assistantMessageEvent"`
			}
			if json.Unmarshal(raw, &ev) != nil {
				continue
			}
			if ev.Type == "message_update" && ev.AssistantMessageEvent.Type == "text_delta" {
				text.WriteString(ev.AssistantMessageEvent.Delta)
			}
			if ev.Type == "agent_settled" {
				return text.String(), nil
			}
		}
	}
}

// SendRaw writes one JSON line without creating a pending entry. Used for
// protocols pi does not answer, like extension_ui_response.
func (s *Session) SendRaw(msg map[string]any) error {
	return s.writeLine(msg)
}

// Abort cancels the running turn.
func (s *Session) Abort(ctx context.Context) error {
	_, err := s.Request(ctx, "abort", nil)
	return err
}

// History returns the session transcript (get_messages response data).
func (s *Session) History(ctx context.Context) (json.RawMessage, error) {
	return s.Request(ctx, "get_messages", nil)
}

// NewSession clears the conversation (new_session command).
func (s *Session) NewSession(ctx context.Context) error {
	_, err := s.Request(ctx, "new_session", nil)
	return err
}

// Subscribe returns a channel receiving pi events (raw JSON lines) until
// the session closes; the returned func unsubscribes.
func (s *Session) Subscribe() (<-chan []byte, func()) {
	ch := make(chan []byte, 256)
	s.subsMu.Lock()
	defer s.subsMu.Unlock()
	if s.closed {
		close(ch)
		return ch, func() {}
	}
	s.subs[ch] = struct{}{}
	return ch, func() {
		s.subsMu.Lock()
		defer s.subsMu.Unlock()
		if _, ok := s.subs[ch]; ok {
			delete(s.subs, ch)
			close(ch)
		}
	}
}

// StderrTail returns the last stderr lines, for error context.
func (s *Session) StderrTail() string {
	s.stderrMu.Lock()
	defer s.stderrMu.Unlock()
	return "… " + joinLines(s.stderr)
}

// Close terminates the child.
func (s *Session) Close() {
	s.finOnce.Do(func() { close(s.fin) })
	s.pendMu.Lock()
	if s.closed {
		s.pendMu.Unlock()
		return
	}
	s.closed = true
	for id, ch := range s.pending {
		close(ch)
		delete(s.pending, id)
	}
	s.pendMu.Unlock()
	s.closeSubs()
	if s.runCancel != nil {
		s.runCancel()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
}

// ---- internals ---------------------------------------------------------

func (s *Session) writeLine(msg map[string]any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	s.stdinMu.Lock()
	defer s.stdinMu.Unlock()
	if _, err := s.stdin.Write(append(data, '\n')); err != nil {
		return err
	}
	return nil
}

func (s *Session) dropPending(id string) {
	s.pendMu.Lock()
	if ch, ok := s.pending[id]; ok {
		delete(s.pending, id)
		close(ch)
	}
	s.pendMu.Unlock()
}

func (s *Session) readEvents(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var probe struct {
			ID   string          `json:"id"`
			Type string          `json:"type"`
			Raw  json.RawMessage `json:"-"`
		}
		if err := json.Unmarshal(line, &probe); err != nil {
			s.logger.Warn("pi rpc: unparsable line", "len", len(line))
			continue
		}
		if probe.Type == "response" && probe.ID != "" {
			s.pendMu.Lock()
			if ch, ok := s.pending[probe.ID]; ok {
				delete(s.pending, probe.ID)
				ch <- json.RawMessage(line)
			}
			s.pendMu.Unlock()
			continue
		}
		// events (no id) go to subscribers
		s.subsMu.Lock()
		for ch := range s.subs {
			select {
			case ch <- append([]byte(nil), line...):
			default: // slow subscriber: drop the frame, SSE stays usable
			}
		}
		s.subsMu.Unlock()
	}
}

func (s *Session) collectStderr(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 16*1024), 1024*1024)
	for sc.Scan() {
		s.stderrMu.Lock()
		s.stderr = append(s.stderr, sc.Text())
		if len(s.stderr) > stderrRing {
			s.stderr = s.stderr[len(s.stderr)-stderrRing:]
		}
		s.stderrMu.Unlock()
	}
}

func (s *Session) closeSubs() {
	s.subsMu.Lock()
	defer s.subsMu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	for ch := range s.subs {
		close(ch)
	}
	s.subs = map[chan []byte]struct{}{}
}

func joinLines(lines []string) string {
	out := ""
	for i, l := range lines {
		if i > 0 {
			out += " | "
		}
		out += l
	}
	return out
}

// ---- manager -----------------------------------------------------------

// Manager lazily owns the single chat session and restarts it when the
// model configuration changes.
type Manager struct {
	mu           sync.Mutex
	session      *Session
	piPath       string
	bridgePath   string
	sessionsDir  string
	workDir      string
	agentDir     string
	hostURL      string
	defaultModel string
	dataDir      string
	logger       *slog.Logger
}

func NewManager(piPath, bridgePath, sessionsDir, workDir, agentDir, hostURL, defaultModel, dataDir string, logger *slog.Logger) *Manager {
	return &Manager{
		piPath:       piPath,
		bridgePath:   bridgePath,
		sessionsDir:  sessionsDir,
		workDir:      workDir,
		agentDir:     agentDir,
		hostURL:      hostURL,
		defaultModel: defaultModel,
		dataDir:      dataDir,
		logger:       logger,
	}
}

// SetDefaultModel updates the model future spawns pin with --model. Called
// when the model configuration is saved so restarts pick the new default.
func (m *Manager) SetDefaultModel(model string) {
	m.mu.Lock()
	m.defaultModel = model
	m.mu.Unlock()
}

// ListSessions scans the session directory for persisted conversations.
func (m *Manager) ListSessions(currentID string) []SessionInfo {
	return ListSessions(m.sessionsDir, currentID)
}

// CurrentID returns the live child's session id.
func (m *Manager) CurrentID() string {
	m.mu.Lock()
	s := m.session
	m.mu.Unlock()
	if s == nil {
		return ""
	}
	return s.CurrentSessionID(nil)
}

// SwitchTo loads another persisted conversation into the live child.
func (m *Manager) SwitchTo(path string) error {
	s, err := m.Get()
	if err != nil {
		return err
	}
	return s.SwitchTo(nil, path)
}

// Clone duplicates the current conversation into a new persisted session.
func (s *Session) Clone(ctx context.Context) error {
	_, err := s.Request(ctx, "clone", nil)
	return err
}

// RenameSession sets the display name of the current session.
func (s *Session) RenameSession(ctx context.Context, name string) error {
	_, err := s.Request(ctx, "set_session_name", map[string]any{"name": name})
	return err
}

// LastAssistantText returns the final assistant reply of the session.
func (s *Session) LastAssistantText(ctx context.Context) (string, error) {
	raw, err := s.Request(ctx, "get_last_assistant_text", nil)
	if err != nil {
		return "", err
	}
	var resp struct {
		Data struct {
			Text string `json:"text"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", err
	}
	return resp.Data.Text, nil
}

// CloneSession duplicates the live conversation as a new persisted session.
func (m *Manager) CloneSession() error {
	s, err := m.Get()
	if err != nil {
		return err
	}
	return s.Clone(nil)
}

// RenameSession renames the live session.
func (m *Manager) RenameSession(name string) error {
	s, err := m.Get()
	if err != nil {
		return err
	}
	return s.RenameSession(nil, name)
}

// RenameSessionPath renames a persisted conversation. Renaming one that is
// not currently loaded switches the live child to it first, because pi's
// set_session_name applies to the loaded session.
func (m *Manager) RenameSessionPath(path, name string) error {
	cur := m.CurrentID()
	target := SessionIDFromPath(path)
	if cur == "" || target == "" || cur != target {
		if err := m.SwitchTo(path); err != nil {
			return err
		}
	}
	return m.RenameSession(name)
}

// RemoveSession deletes a persisted conversation; if it is the live one the
// child is reset to a fresh session first.
func (m *Manager) RemoveSession(path string) error {
	m.mu.Lock()
	current := m.session
	m.mu.Unlock()
	if current != nil {
		if id := current.CurrentSessionID(nil); id != "" {
			if info, ok := scanSession(path); ok && info.ID == id {
				_ = current.NewSession(nil)
			}
		}
	}
	return RemoveSession(m.sessionsDir, path)
}

// Get returns the running session, spawning one if needed. A session whose
// child has exited is replaced. The session is independent of the caller's
// context — only the bootstrap handshake is time-limited.
func (m *Manager) Get() (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session != nil {
		select {
		case <-m.session.Done:
			m.session = nil
		default:
			return m.session, nil
		}
	}
	s, err := Spawn(SpawnOptions{
		PiPath:      m.piPath,
		BridgePath:  m.bridgePath,
		SessionsDir: m.sessionsDir,
		WorkDir:     m.workDir,
		HostURL:     m.hostURL,
		AgentDir:    m.agentDir,
		Model:       m.defaultModel,
		DataDir:     m.dataDir,
	}, m.logger)
	if err != nil {
		return nil, err
	}
	m.session = s
	return s, nil
}

// Peek returns the live session without spawning one (nil when none).
func (m *Manager) Peek() *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session != nil {
		select {
		case <-m.session.Done:
			m.session = nil
		default:
		}
	}
	return m.session
}

// SetSession installs a pre-built session (test helper and config-reload).
func (m *Manager) SetSession(s *Session) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.session = s
}

// Restart kills the current session; the next Get spawns a fresh child,
// which re-reads models.json.
func (m *Manager) Restart() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session != nil {
		m.session.Close()
		m.session = nil
	}
}

// BridgeSourceName is the compiled extension file the deb ships.
var BridgeSourceName = filepath.Base("index.js")
