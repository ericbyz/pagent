package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/modelcfg"
)

// registerChatRoutes wires the model-config and chat endpoints. Chat events
// stream to the browser as SSE; pi's JSON is forwarded verbatim so the web
// side owns event semantics (text deltas, tool calls, confirmation cards).
func (s *Server) registerChatRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/models", s.handleGetModels)
	mux.HandleFunc("PUT /api/models", s.handlePutModels)
	mux.HandleFunc("GET /api/chat/models", s.handleChatModels)
	mux.HandleFunc("POST /api/chat/model", s.handleChatSetModel)
	mux.HandleFunc("GET /api/chat/sessions", s.handleChatSessions)
	mux.HandleFunc("DELETE /api/chat/sessions", s.handleChatSessionDelete)
	if s.tosPath != "" {
		s.registerTOSRoutes(mux)
	}
	mux.HandleFunc("POST /api/chat/session/switch", s.handleChatSessionSwitch)
	mux.HandleFunc("POST /api/chat/session/rename", s.handleChatSessionRename)
	mux.HandleFunc("GET /api/chat/events", s.handleChatEvents)
	mux.HandleFunc("POST /api/chat/prompt", s.handleChatPrompt)
	mux.HandleFunc("POST /api/chat/abort", s.handleChatAbort)
	mux.HandleFunc("POST /api/chat/new", s.handleChatNew)
	mux.HandleFunc("GET /api/chat/history", s.handleChatHistory)
	mux.HandleFunc("POST /api/chat/ui-response", s.handleChatUIResponse)
}

func (s *Server) handleGetModels(w http.ResponseWriter, _ *http.Request) {
	cfg, err := modelcfg.Load(s.modelPath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// never echo API keys back to the browser
	type safeProvider struct {
		Index   int    `json:"index"`
		Name    string `json:"name"`
		BaseURL string `json:"base_url"`
		API     string `json:"api"`
		Model   string `json:"model"`
		Context int    `json:"context"`
		KeySet  bool   `json:"key_set"`
	}
	providers := make([]safeProvider, 0, len(cfg.Providers))
	for i, p := range cfg.Providers {
		providers = append(providers, safeProvider{
			Index: i, Name: p.Name, BaseURL: p.BaseURL, API: p.API,
			Model: p.Model, Context: p.Context, KeySet: p.APIKey != "",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"configured": cfg.Valid(),
		"providers":  providers,
		"active":     cfg.Active,
	})
}

func (s *Server) handlePutModels(w http.ResponseWriter, r *http.Request) {
	var in modelcfg.Config
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	// empty api_key keeps the stored one (the settings form omits keys).
	// Inherit by endpoint, not by list position: adding a second model of
	// the same provider must reuse its key — a saved empty key would leave
	// the provider unusable and (before the placeholder fix) invalidate
	// the whole pi models.json. Clearing a key means removing the provider.
	old, _ := modelcfg.Load(s.modelPath)
	for i := range in.Providers {
		if in.Providers[i].APIKey != "" {
			continue
		}
		for _, prev := range old.Providers {
			if prev.SameEndpoint(in.Providers[i]) {
				in.Providers[i].APIKey = prev.APIKey
				break
			}
		}
	}
	if !in.Valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "at least one complete provider is required (base_url + model); " +
				"api must be openai-completions/openai-responses/anthropic-messages/google-generative-ai"})
		return
	}
	if err := modelcfg.Save(s.modelPath, in); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// render pi models.json and bounce the session so the new models are live
	if _, err := modelcfg.WritePiModels(s.cfg.AgentDir, in); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// respawned children must pin the new active provider, not pi's default
	s.manager.SetDefaultModel(in.DefaultModelID())
	s.clearPendingUI() // the child holding those request ids is going away
	s.manager.Restart()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restarted": true})
}

// handleChatModels lists provider/model pairs the current pi session can
// switch to (from pi itself, so it reflects what the session really offers).
// The browser asks on every SSE (re)connect; it must NOT spawn a child —
// an open-but-idle page keeps the empty list until the first prompt (P1-9).
func (s *Server) handleChatModels(w http.ResponseWriter, r *http.Request) {
	sess := s.manager.Peek()
	if sess == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	raw, err := sess.Request(r.Context(), "get_available_models", nil)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	var resp struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || len(resp.Data) == 0 {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	writeJSON(w, http.StatusOK, resp.Data)
}

// handleChatSetModel switches the live session's model.
func (s *Server) handleChatSetModel(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Model string `json:"model"` // "provider/model" as pi reports it
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if in.Model == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing model"})
		return
	}
	sess := s.requireSession(w, r)
	if sess == nil {
		return
	}
	if _, err := sess.Request(r.Context(), "set_model", map[string]any{"model": in.Model}); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// requireSession resolves the chat session or answers 503 with a hint.
func (s *Server) requireSession(w http.ResponseWriter, r *http.Request) *agent.Session {
	sess, err := s.manager.Get()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "pi session unavailable (configure a model first?): " + err.Error()})
		return nil
	}
	s.manager.Touch()
	s.ensureTap(sess)
	return sess
}

func (s *Server) handleChatPrompt(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if strings.TrimSpace(in.Message) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing message"})
		return
	}
	// Fail early with an actionable message instead of letting pi retry a
	// missing model into silent empty turns.
	if model, err := modelcfg.Load(s.modelPath); err != nil || !model.Valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "no chat model configured — open Settings and add an endpoint (base URL, API key, model ID)"})
		return
	}
	sess := s.requireSession(w, r)
	if sess == nil {
		return
	}
	if err := sess.Prompt(r.Context(), in.Message); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"queued": true})
}

func (s *Server) handleChatAbort(w http.ResponseWriter, r *http.Request) {
	if s.manager == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "chat not available"})
		return
	}
	sess := s.manager.Peek()
	if sess == nil {
		// nothing is running; the UI just wanted its streaming state cleared
		writeJSON(w, http.StatusOK, map[string]bool{"aborted": true})
		return
	}
	if sess == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := sess.Abort(ctx); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	// aborting the turn invalidates any open confirmation dialog
	s.cancelPendingUI(sess)
	writeJSON(w, http.StatusOK, map[string]bool{"aborted": true})
}

func (s *Server) handleChatNew(w http.ResponseWriter, r *http.Request) {
	sess := s.requireSession(w, r)
	if sess == nil {
		return
	}
	if err := sess.NewSession(r.Context()); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	s.cancelPendingUI(sess)
	s.manager.SetResumePath("") // an explicit new chat overrides any resume
	writeJSON(w, http.StatusOK, map[string]bool{"new_session": true})
}

// handleChatHistory returns the transcript. With a live child it asks pi
// (exact, branch-aware); without one it reads the newest persisted session
// file, so a fresh page load shows the last conversation without spawning
// pi (P1-9) — and pins it as the resume target for the next prompt.
func (s *Server) handleChatHistory(w http.ResponseWriter, r *http.Request) {
	if s.manager == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "chat not available"})
		return
	}
	if sess := s.manager.Peek(); sess != nil {
		raw, err := sess.History(r.Context())
		if err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		// raw is the RPC response line: {"id":..,"type":"response","data":{...}}
		var resp struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil || len(resp.Data) == 0 {
			writeJSON(w, http.StatusOK, json.RawMessage(`{"messages":[]}`))
			return
		}
		writeJSON(w, http.StatusOK, resp.Data)
		return
	}
	latest := agent.LatestSessionPath(s.cfg.SessionsDir)
	if latest == "" {
		writeJSON(w, http.StatusOK, json.RawMessage(`{"messages":[]}`))
		return
	}
	msgs, err := agent.ReadSessionMessages(latest, 500)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.manager.SetResumePath(latest)
	if msgs == nil {
		msgs = []agent.SessionMessage{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
}

// handleChatUIResponse answers a bridge extension_ui_request (the policy
// confirmation dialog). pi's protocol puts the request's own id at the top
// level of the response line and never replies to it, hence SendRaw.
func (s *Server) handleChatUIResponse(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID        string `json:"id"`
		Value     any    `json:"value"`
		Cancelled bool   `json:"cancelled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if in.ID == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing id"})
		return
	}
	// answering a dialog needs the child it came from; never spawn for it
	sess := s.manager.Peek()
	if sess == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "no live session"})
		return
	}
	// only requests this host actually saw (and that did not expire) may be
	// answered; stale or forged ids are rejected (SEC-8)
	s.uiMu.Lock()
	_, known := s.uiPending[in.ID]
	if known {
		delete(s.uiPending, in.ID)
	}
	s.uiMu.Unlock()
	if !known {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "confirmation request unknown, expired or already answered"})
		return
	}
	msg := map[string]any{"type": "extension_ui_response", "id": in.ID}
	if in.Cancelled {
		msg["cancelled"] = true
	} else {
		// pi's protocol: confirm dialogs read "confirmed", select/input read
		// "value" (docs/rpc-extension-ui.md); sending both covers every method
		if b, ok := in.Value.(bool); ok {
			msg["confirmed"] = b
		}
		msg["value"] = in.Value
	}
	if err := sess.SendRaw(msg); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleChatSessionDelete removes a persisted conversation.
func (s *Server) handleChatSessionDelete(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing path"})
		return
	}
	if s.manager == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "chat not available"})
		return
	}
	if err := s.manager.RemoveSession(path); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleChatSessionRename renames a persisted conversation. Renaming a
// non-current session switches the live child to it first (pi names the
// loaded session); path omitted renames the live conversation. The client
// reloads the list and the chat view.
func (s *Server) handleChatSessionRename(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing name"})
		return
	}
	if len(in.Name) > 80 {
		in.Name = in.Name[:80]
	}
	if s.manager == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "chat not available"})
		return
	}
	var err error
	if in.Path == "" {
		err = s.manager.RenameSession(in.Name)
	} else {
		err = s.manager.RenameSessionPath(in.Path, in.Name)
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleChatSessions lists persisted conversations, marking the live one.
func (s *Server) handleChatSessions(w http.ResponseWriter, _ *http.Request) {
	var out []agent.SessionInfo
	if s.manager != nil {
		out = s.manager.ListSessions(s.manager.CurrentID())
	}
	if out == nil {
		out = []agent.SessionInfo{}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleChatSessionSwitch loads another persisted conversation into the
// live pi child. The web client clears its view and reloads history.
func (s *Server) handleChatSessionSwitch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if s.manager == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "chat not available"})
		return
	}
	sess := s.manager.Peek() // same child throughout switch_session
	if err := s.manager.SwitchTo(in.Path); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if sess != nil {
		s.cancelPendingUI(sess)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- pending extension UI requests (the policy confirmation dialogs) ----
//
// pi blocks the turn until the dialog is answered, so unanswered requests
// are tracked: replayed to reconnecting browsers, cancelled on timeout,
// abort and session switch (SEC-8 in docs/review-2026-12-17.md).

func (s *Server) trackUIRequest(raw []byte) {
	var ev struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		Method string `json:"method"`
		Title  string `json:"title"`
	}
	if json.Unmarshal(raw, &ev) != nil || ev.Type != "extension_ui_request" || ev.ID == "" {
		return
	}
	s.uiMu.Lock()
	s.uiPending[ev.ID] = uiPending{
		Method:   ev.Method,
		Title:    ev.Title,
		Raw:      append([]byte(nil), raw...),
		Deadline: time.Now().Add(confirmTimeout),
	}
	s.uiMu.Unlock()
}

// cancelPendingUI answers every pending request as cancelled.
func (s *Server) cancelPendingUI(sess *agent.Session) {
	s.uiMu.Lock()
	pending := s.uiPending
	s.uiPending = map[string]uiPending{}
	s.uiMu.Unlock()
	for id := range pending {
		_ = sess.SendRaw(map[string]any{"type": "extension_ui_response", "id": id, "cancelled": true})
	}
}

// clearPending drops tracking without answering (the child is going away).
func (s *Server) clearPendingUI() {
	s.uiMu.Lock()
	s.uiPending = map[string]uiPending{}
	s.uiMu.Unlock()
}

// expirePendingUI cancels requests past their deadline so a closed browser
// tab cannot leave the turn hanging forever.
func (s *Server) expirePendingUI(sess *agent.Session) {
	s.uiMu.Lock()
	now := time.Now()
	var expired []string
	for id, p := range s.uiPending {
		if now.After(p.Deadline) {
			expired = append(expired, id)
			delete(s.uiPending, id)
		}
	}
	s.uiMu.Unlock()
	for _, id := range expired {
		_ = sess.SendRaw(map[string]any{"type": "extension_ui_response", "id": id, "cancelled": true})
	}
}

// ---- event hub (P1-9) -----------------------------------------------------
//
// One tap goroutine per live pi session feeds a sequence-numbered ring
// buffer; SSE clients attach to the hub, not to the session. Opening the
// page no longer spawns pi: with no live child the stream just waits (and
// picks the child up when the first prompt spawns one). Reconnecting
// browsers send Last-Event-ID (native EventSource behaviour) and receive
// everything they missed from the ring buffer.

type loggedEvent struct {
	seq int64
	raw []byte
}

const (
	eventRingMax      = 1000
	eventRingMaxBytes = 1 << 20
)

// ensureTap starts the hub tap for sess if not already running.
func (s *Server) ensureTap(sess *agent.Session) {
	s.evMu.Lock()
	if s.tapSession == sess {
		s.evMu.Unlock()
		return
	}
	s.tapSession = sess
	s.evMu.Unlock()
	events, unsub := sess.Subscribe()
	go func() {
		defer unsub()
		for raw := range events {
			s.manager.Touch()
			ev := s.recordEvent(raw)
			s.broadcast(ev)
			s.trackUIRequest(raw)
		}
		// session closed (reap or restart): detach so a later session can
		// install a fresh tap
		s.evMu.Lock()
		if s.tapSession == sess {
			s.tapSession = nil
		}
		s.evMu.Unlock()
	}()
}

// recordEvent appends to the ring buffer with the next sequence number.
func (s *Server) recordEvent(raw []byte) loggedEvent {
	s.evMu.Lock()
	defer s.evMu.Unlock()
	s.eventSeq++
	ev := loggedEvent{seq: s.eventSeq, raw: append([]byte(nil), raw...)}
	s.eventLog = append(s.eventLog, ev)
	for len(s.eventLog) > eventRingMax || s.eventBytes > eventRingMaxBytes {
		s.eventBytes -= len(s.eventLog[0].raw)
		s.eventLog = s.eventLog[1:]
	}
	s.eventBytes += len(ev.raw)
	return ev
}

func (s *Server) broadcast(ev loggedEvent) {
	s.evMu.Lock()
	defer s.evMu.Unlock()
	for ch := range s.evClients {
		select {
		case ch <- ev:
		default: // slow client: it will catch up via Last-Event-ID replay
		}
	}
}

// eventsAfter returns ring events with seq > after.
func (s *Server) eventsAfter(after int64) []loggedEvent {
	s.evMu.Lock()
	defer s.evMu.Unlock()
	var out []loggedEvent
	for _, ev := range s.eventLog {
		if ev.seq > after {
			out = append(out, ev)
		}
	}
	return out
}

func (s *Server) attachEventClient() (chan loggedEvent, func()) {
	ch := make(chan loggedEvent, 256)
	s.evMu.Lock()
	s.evClients[ch] = struct{}{}
	s.evMu.Unlock()
	return ch, func() {
		s.evMu.Lock()
		delete(s.evClients, ch)
		s.evMu.Unlock()
	}
}

func (s *Server) sseConnected() bool {
	s.evMu.Lock()
	defer s.evMu.Unlock()
	return len(s.evClients) > 0
}

// handleChatEvents streams pi RPC events to the browser (SSE). Events are
// forwarded byte-for-byte with a sequence id; the web client interprets
// them, and its EventSource replays gaps via Last-Event-ID automatically.
func (s *Server) handleChatEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// A browser reconnect carries Last-Event-ID; a fresh page load does
	// not and rebuilds from history instead (avoids double-rendering).
	replayAfter := int64(-1)
	if v := r.Header.Get("Last-Event-ID"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			replayAfter = n
		}
	}

	events, detach := s.attachEventClient()
	defer detach()
	s.manager.Touch()

	sess := s.manager.Peek()
	s.ensureTap(sess) // nil-safe: tap starts once a child exists

	var sb strings.Builder
	fmt.Fprintf(&sb, "event: ready\ndata: {\"sessionId\":%q}\n\n", s.manager.CurrentID())
	if replayAfter >= 0 {
		for _, ev := range s.eventsAfter(replayAfter) {
			fmt.Fprintf(&sb, "id: %d\ndata: %s\n\n", ev.seq, ev.raw)
		}
	}
	// unanswered confirmation dialogs must resurface on any connect (a
	// fresh page has no Last-Event-ID and would otherwise orphan them)
	s.uiMu.Lock()
	pendingUI := make([]uiPending, 0, len(s.uiPending))
	for _, p := range s.uiPending {
		pendingUI = append(pendingUI, p)
	}
	s.uiMu.Unlock()
	sort.Slice(pendingUI, func(i, j int) bool { return pendingUI[i].Deadline.Before(pendingUI[j].Deadline) })
	for _, p := range pendingUI {
		sb.Write([]byte("data: "))
		sb.Write(p.Raw)
		sb.WriteString("\n\n")
	}
	if _, err := w.Write([]byte(sb.String())); err != nil {
		return
	}
	flusher.Flush()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.stopCh: // shutdown: release the stream for httpSrv.Shutdown
			return
		case <-heartbeat.C:
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			flusher.Flush()
			if cur := s.manager.Peek(); cur != nil {
				s.expirePendingUI(cur)
			}
			// a child may have been spawned since we attached
			s.ensureTap(s.manager.Peek())
		case ev, ok := <-events:
			if !ok {
				// the child went away (idle reap/restart): keep the stream
				// alive in waiting mode; the next heartbeat re-attaches
				heartbeat.Stop()
				heartbeat = time.NewTicker(2 * time.Second)
				events = nil
				continue
			}
			if _, err := w.Write(append(append([]byte(fmt.Sprintf("id: %d\ndata: ", ev.seq)), ev.raw...), '\n', '\n')); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
