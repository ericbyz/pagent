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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ericbyz/pagent/internal/modelcfg"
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

	// bridgeRelease unregisters this child's bridge token; set for real
	// spawns only (test sessions via newSession have no token).
	bridgeRelease func()

	stderrMu sync.Mutex
	stderr   []string

	logger *slog.Logger
}

// SpawnOptions describes one pi RPC child.
type SpawnOptions struct {
	// Owner is the TOS username the session runs for (bridge token scope).
	Owner string

	PiPath      string
	BridgePath  string
	SessionsDir string // persisted-conversation directory
	WorkDir     string // the managed directory the agent may touch
	HostURL     string // loopback host URL the bridge extension calls back to
	AgentDir    string // pi's agent dir (models.json, settings)
	Model       string // "provider/model" pin; empty lets pi pick its default
	NoSession   bool   // fire-and-forget runs: leave no session files behind
	DataDir     string // host state dir; reads ui.json for the reply language
	// Interactive is true for the chat session: policy confirmations may
	// surface in the web UI. Non-interactive runs (automations, run-now)
	// must deny confirmations instead of blocking forever (SEC-8).
	Interactive bool
	// ModelEnvs are extra child env vars, typically PAGENT_MODEL_KEY_<i>=…
	// so models.json can reference keys via $ENV instead of storing them
	// on disk (SEC-6).
	ModelEnvs []string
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
	bridgeToken, releaseToken := NewBridgeToken(o.Owner)
	cmd.Env = append(os.Environ(),
		"PI_CODING_AGENT_DIR="+o.AgentDir,
		"PAGENT_HOST_URL="+o.HostURL,
		"PAGENT_TRUST_AUTO=yes",
		"PAGENT_ROOT_DIR="+o.WorkDir,
		"PI_OFFLINE=1",                     // no update checks or catalog refresh from pi.dev
		"PAGENT_BRIDGE_TOKEN="+bridgeToken, // loopback alone is not auth (SEC-3)
	)
	if !o.Interactive {
		// confirm-gated tools must be denied outright in fire-and-forget
		// runs: nobody is around to answer the dialog (SEC-8)
		cmd.Env = append(cmd.Env, "PAGENT_INTERACTIVE=0")
	}
	cmd.Env = append(cmd.Env, o.ModelEnvs...)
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
		pending:       map[string]chan json.RawMessage{},
		subs:          map[chan []byte]struct{}{},
		Done:          make(chan struct{}),
		fin:           make(chan struct{}),
		runCancel:     cancel,
		bridgeRelease: releaseToken,
		logger:        logger,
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
		s.closeStreams()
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
	if s.pending == nil {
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
	case resp, ok := <-ch:
		if !ok {
			return nil, errors.New("session closed")
		}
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
	if s.subs == nil {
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
	s.finOnce.Do(func() {
		close(s.fin)
		if s.bridgeRelease != nil {
			s.bridgeRelease()
		}
		s.closeStreams()
		if s.runCancel != nil {
			s.runCancel()
		}
		if s.cmd != nil && s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
	})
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

// Both child exit and an explicit restart wake waiters. A nil map means
// closed under its own mutex, so a late Subscribe cannot miss shutdown.
func (s *Session) closeStreams() {
	s.pendMu.Lock()
	for _, ch := range s.pending {
		close(ch)
	}
	s.pending = nil
	s.pendMu.Unlock()

	s.subsMu.Lock()
	for ch := range s.subs {
		close(ch)
	}
	s.subs = nil
	s.subsMu.Unlock()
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
	owner        string // TOS username this manager serves (Phase C)
	piPath       string
	bridgePath   string
	sessionsDir  string
	workDir      string
	agentDir     string
	hostURL      string
	defaultModel string
	dataDir      string
	modelPath    string // chat provider config; its keys become child env vars
	// resumePath is the persisted conversation the next spawn should load
	// (set after an idle reap or when history is served from disk; P1-9).
	resumePath string
	// lastActivity drives the idle reaper; only user-driven work touches it.
	lastActivity atomic.Int64
	logger       *slog.Logger
}

func NewManager(owner, piPath, bridgePath, sessionsDir, workDir, agentDir, hostURL, defaultModel, dataDir, modelPath string, logger *slog.Logger) *Manager {
	return &Manager{
		owner:        owner,
		piPath:       piPath,
		bridgePath:   bridgePath,
		sessionsDir:  sessionsDir,
		workDir:      workDir,
		agentDir:     agentDir,
		hostURL:      hostURL,
		defaultModel: defaultModel,
		dataDir:      dataDir,
		modelPath:    modelPath,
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

// Touch records user-driven activity for the idle reaper (P1-9): prompts,
// UI answers and streamed events keep the child alive; an open-but-unused
// browser tab does not.
func (m *Manager) Touch() { m.lastActivity.Store(time.Now().UnixNano()) }

// SetResumePath points the next spawn at an existing conversation (used by
// the history endpoint when no child is running, and by the idle reaper).
// Empty clears it (explicit new chat).
func (m *Manager) SetResumePath(path string) {
	m.mu.Lock()
	m.resumePath = path
	m.mu.Unlock()
}

// StartIdleReaper closes the chat child after inactivity (P1-9): sessions
// persist as JSONL trees, so the next prompt respawns and switches back to
// the conversation it closed. PAGENT_IDLE_REAP sets the idle minutes
// (default 15; 0 disables).
func (m *Manager) StartIdleReaper(ctx context.Context) {
	mins := 15
	if v := os.Getenv("PAGENT_IDLE_REAP"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			mins = n
		}
	}
	if mins <= 0 {
		m.logger.Info("idle reap disabled (PAGENT_IDLE_REAP=0)")
		return
	}
	idle := time.Duration(mins) * time.Minute
	m.logger.Info("idle reap enabled", "minutes", mins)
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				m.reapIfIdle(idle)
			}
		}
	}()
}

func (m *Manager) reapIfIdle(idle time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session == nil {
		return
	}
	if last := time.Unix(0, m.lastActivity.Load()); !last.IsZero() && time.Since(last) < idle {
		return
	}
	// resolve the persisted file to resume; a wedged child answers
	// nothing, so bound the round trip and reap anyway
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	id := m.session.CurrentSessionID(ctx)
	cancel()
	if id != "" {
		for _, info := range ListSessions(m.sessionsDir, "") {
			if info.ID == id {
				m.resumePath = info.Path
				break
			}
		}
	}
	m.session.Close()
	m.session = nil
	m.logger.Info("idle reap: chat child closed", "will_resume", m.resumePath != "")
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

// SwitchTo loads another persisted conversation into the live child. The
// path must be a session file inside the sessions directory (SEC-5), the
// same rule RemoveSession enforces.
func (m *Manager) SwitchTo(path string) error {
	clean := filepath.Clean(path)
	if !strings.HasSuffix(clean, ".jsonl") || filepath.Dir(clean) != filepath.Clean(m.sessionsDir) {
		return errors.New("invalid session path")
	}
	s, err := m.Get()
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.resumePath = "" // an explicit user switch overrides any pending resume
	m.mu.Unlock()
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

// RenameSessionPath renames a persisted conversation. pi's set_session_name
// applies to the loaded session only; renaming any other conversation goes
// by appending a session_info entry to its file, so the user's view stays
// on the live conversation instead of jumping (P1-10).
func (m *Manager) RenameSessionPath(path, name string) error {
	cur := m.CurrentID()
	target := SessionIDFromPath(path)
	if cur != "" && target != "" && cur == target {
		return m.RenameSession(name)
	}
	return RenameSessionFile(m.sessionsDir, path, name)
}

// RemoveSession deletes a persisted conversation; if it is the live one the
// child is reset to a fresh session first.
func (m *Manager) RemoveSession(path string) error {
	m.mu.Lock()
	current := m.session
	if filepath.Clean(m.resumePath) == filepath.Clean(path) {
		m.resumePath = ""
	}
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
		// the chat child's bridge token must carry its owner: tenantFromBridge
		// rejects ownerless tokens, so without this every chat tool call dies
		// with "unknown bridge token" (automations already set Owner)
		Owner:       m.owner,
		Model:       m.defaultModel,
		DataDir:     m.dataDir,
		Interactive: true,
		ModelEnvs:   m.modelEnvs(),
	}, m.logger)
	if err != nil {
		return nil, err
	}
	// continue the conversation a reap or a history-served UI was looking
	// at, instead of silently starting a fresh one (P1-9)
	if m.resumePath != "" {
		p := m.resumePath
		m.resumePath = ""
		if _, err := os.Stat(p); err == nil {
			if err := s.SwitchTo(nil, p); err != nil {
				m.logger.Warn("resume switch failed", "path", p, "err", err)
			}
		}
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

// modelEnvs renders the stored provider API keys as child env vars so
// models.json can reference them via $ENV instead of storing plaintext
// keys on disk (SEC-6). Best effort: an unreadable config spawns with no
// keys, matching the pre-$ENV behavior.
func (m *Manager) modelEnvs() []string {
	if m.modelPath == "" {
		return nil
	}
	cfg, err := modelcfg.Load(m.modelPath)
	if err != nil {
		return nil
	}
	return modelcfg.EnvVars(cfg)
}
