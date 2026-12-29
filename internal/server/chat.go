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
	"github.com/ericbyz/pagent/internal/authz"
	"github.com/ericbyz/pagent/internal/modelcfg"
)

// confirmTimeout is how long an unanswered confirmation dialog (policy
// extension_ui_request) stays replayable before it is cancelled.
const confirmTimeout = 2 * time.Minute

// registerChatRoutes wires the model-config and chat endpoints. Chat events
// stream to the browser as SSE; pi's JSON is forwarded verbatim so the web
// side owns event semantics (text deltas, tool calls, confirmation cards).
func (s *Server) registerChatRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/models", s.handleGetModels)
	mux.HandleFunc("PUT /api/models", s.handlePutModels) // admin-gated in-handler
	mux.HandleFunc("GET /api/chat/models", s.tHandler((*Tenant).handleChatModels))
	mux.HandleFunc("POST /api/chat/model", s.tHandler((*Tenant).handleChatSetModel))
	mux.HandleFunc("GET /api/chat/sessions", s.tHandler((*Tenant).handleChatSessions))
	mux.HandleFunc("DELETE /api/chat/sessions", s.tHandler((*Tenant).handleChatSessionDelete))
	s.registerTOSRoutes(mux)
	mux.HandleFunc("POST /api/chat/session/switch", s.tHandler((*Tenant).handleChatSessionSwitch))
	mux.HandleFunc("POST /api/chat/session/rename", s.tHandler((*Tenant).handleChatSessionRename))
	mux.HandleFunc("GET /api/chat/events", s.tHandler((*Tenant).handleChatEvents))
	mux.HandleFunc("POST /api/chat/prompt", s.tHandler((*Tenant).handleChatPrompt))
	mux.HandleFunc("POST /api/chat/abort", s.tHandler((*Tenant).handleChatAbort))
	mux.HandleFunc("POST /api/chat/new", s.tHandler((*Tenant).handleChatNew))
	mux.HandleFunc("GET /api/chat/history", s.tHandler((*Tenant).handleChatHistory))
	mux.HandleFunc("POST /api/chat/ui-response", s.tHandler((*Tenant).handleChatUIResponse))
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

// handlePutModels saves the provider list. Administrators manage the list
// freely; a normal user may ADD providers (their own endpoints and keys)
// but cannot modify, delete or re-default the existing ones (authz Phase C
// product rule: 新增可以，管理不行).
func (s *Server) handlePutModels(w http.ResponseWriter, r *http.Request) {
	admin := s.subjectAdmin(r)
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
	if !admin {
		// append-only: every pre-existing provider must survive untouched,
		// and the default model stays as the admin set it
		for _, prev := range old.Providers {
			found := false
			for _, np := range in.Providers {
				if np == prev {
					found = true
					break
				}
			}
			if !found {
				writeJSON(w, http.StatusForbidden, map[string]string{
					"error": "普通用户只能新增模型；修改或删除已有模型请联系管理员"})
				return
			}
		}
		if in.Active != old.Active {
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error": "普通用户不能更改默认模型"})
			return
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
	// render pi models.json into every tenant's pi-home and bounce their
	// sessions so the new models are live
	s.tenantsMu.Lock()
	for _, t := range s.tenants {
		if _, err := modelcfg.WritePiModels(t.cfg.AgentDir, in); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			s.tenantsMu.Unlock()
			return
		}
	}
	s.tenantsMu.Unlock()
	// respawned children must pin the new active provider, not pi's default
	s.tenantsMu.Lock()
	for _, t := range s.tenants {
		t.manager.SetDefaultModel(in.DefaultModelID())
		t.clearPendingUI() // the child holding those request ids is going away
		t.manager.Restart()
	}
	s.tenantsMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restarted": true})
}

// handleChatModels lists provider/model pairs the current pi session can
// switch to (from pi itself, so it reflects what the session really offers).
// The browser asks on every SSE (re)connect; it must NOT spawn a child —
// an open-but-idle page keeps the empty list until the first prompt (P1-9).
func (t *Tenant) handleChatModels(w http.ResponseWriter, r *http.Request) {
	sess := t.manager.Peek()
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
func (t *Tenant) handleChatSetModel(w http.ResponseWriter, r *http.Request) {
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
	sess := t.requireSession(w, r)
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
func (t *Tenant) requireSession(w http.ResponseWriter, r *http.Request) *agent.Session {
	sess, err := t.manager.Get()
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{
			"error": "pi session unavailable (configure a model first?): " + err.Error()})
		return nil
	}
	t.manager.Touch()
	t.ensureTap(sess)
	return sess
}

func (t *Tenant) handleChatPrompt(w http.ResponseWriter, r *http.Request) {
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
	if model, err := modelcfg.Load(t.modelPath); err != nil || !model.Valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "no chat model configured — open Settings and add an endpoint (base URL, API key, model ID)"})
		return
	}
	t.skillsMu.Lock()
	defer t.skillsMu.Unlock()
	sess := t.requireSession(w, r)
	if sess == nil {
		return
	}
	// The pi child has only its owner-scoped bridge token. Keep the
	// verified user's TOS cookie on the host, never in the child or prompt.
	if sub := authz.SubjectFrom(r.Context()); sub != nil && sub.Name == t.name {
		ck := stripSessionCookie(sub.Cookie)
		t.chatCookie.Store(&ck)
	}
	if err := sess.Prompt(r.Context(), in.Message); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]bool{"queued": true})
}

func (t *Tenant) handleChatAbort(w http.ResponseWriter, r *http.Request) {
	if t.manager == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "chat not available"})
		return
	}
	sess := t.manager.Peek()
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
	t.cancelPendingUI(sess)
	writeJSON(w, http.StatusOK, map[string]bool{"aborted": true})
}

func (t *Tenant) handleChatNew(w http.ResponseWriter, r *http.Request) {
	sess := t.requireSession(w, r)
	if sess == nil {
		return
	}
	if err := sess.NewSession(r.Context()); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	t.cancelPendingUI(sess)
	t.manager.SetResumePath("") // an explicit new chat overrides any resume
	writeJSON(w, http.StatusOK, map[string]bool{"new_session": true})
}

// handleChatHistory returns the transcript. With a live child it asks pi
// (exact, branch-aware); without one it reads the newest persisted session
// file, so a fresh page load shows the last conversation without spawning
// pi (P1-9) — and pins it as the resume target for the next prompt.
func (t *Tenant) handleChatHistory(w http.ResponseWriter, r *http.Request) {
	if t.manager == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "chat not available"})
		return
	}
	if sess := t.manager.Peek(); sess != nil {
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
	latest := agent.LatestSessionPath(t.cfg.SessionsDir)
	if latest == "" {
		writeJSON(w, http.StatusOK, json.RawMessage(`{"messages":[]}`))
		return
	}
	msgs, err := agent.ReadSessionMessages(latest, 500)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	t.manager.SetResumePath(latest)
	if msgs == nil {
		msgs = []agent.SessionMessage{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
}

// handleChatUIResponse answers a bridge extension_ui_request (the policy
// confirmation dialog). pi's protocol puts the request's own id at the top
// level of the response line and never replies to it, hence SendRaw.
func (t *Tenant) handleChatUIResponse(w http.ResponseWriter, r *http.Request) {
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
	sess := t.manager.Peek()
	if sess == nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "no live session"})
		return
	}
	// only requests this host actually saw (and that did not expire) may be
	// answered; stale or forged ids are rejected (SEC-8)
	t.uiMu.Lock()
	_, known := t.uiPending[in.ID]
	if known {
		delete(t.uiPending, in.ID)
	}
	t.uiMu.Unlock()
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
func (t *Tenant) handleChatSessionDelete(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	if path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing path"})
		return
	}
	if t.manager == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "chat not available"})
		return
	}
	if err := t.manager.RemoveSession(path); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleChatSessionRename renames a persisted conversation. Renaming a
// non-current session switches the live child to it first (pi names the
// loaded session); path omitted renames the live conversation. The client
// reloads the list and the chat view.
func (t *Tenant) handleChatSessionRename(w http.ResponseWriter, r *http.Request) {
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
	if t.manager == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "chat not available"})
		return
	}
	var err error
	if in.Path == "" {
		err = t.manager.RenameSession(in.Name)
	} else {
		err = t.manager.RenameSessionPath(in.Path, in.Name)
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleChatSessions lists persisted conversations, marking the live one.
func (t *Tenant) handleChatSessions(w http.ResponseWriter, _ *http.Request) {
	var out []agent.SessionInfo
	if t.manager != nil {
		out = t.manager.ListSessions(t.manager.CurrentID())
	}
	if out == nil {
		out = []agent.SessionInfo{}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleChatSessionSwitch loads another persisted conversation into the
// live pi child. The web client clears its view and reloads history.
func (t *Tenant) handleChatSessionSwitch(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if t.manager == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "chat not available"})
		return
	}
	sess := t.manager.Peek() // same child throughout switch_session
	if err := t.manager.SwitchTo(in.Path); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	if sess != nil {
		t.cancelPendingUI(sess)
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---- pending extension UI requests (the policy confirmation dialogs) ----
//
// pi blocks the turn until the dialog is answered, so unanswered requests
// are tracked: replayed to reconnecting browsers, cancelled on timeout,
// abort and session switch (SEC-8 in docs/review-2026-12-17.md).

func (t *Tenant) trackUIRequest(raw []byte) {
	var ev struct {
		Type   string `json:"type"`
		ID     string `json:"id"`
		Method string `json:"method"`
		Title  string `json:"title"`
	}
	if json.Unmarshal(raw, &ev) != nil || ev.Type != "extension_ui_request" || ev.ID == "" {
		return
	}
	t.uiMu.Lock()
	t.uiPending[ev.ID] = uiPending{
		Method:   ev.Method,
		Title:    ev.Title,
		Raw:      append([]byte(nil), raw...),
		Deadline: time.Now().Add(confirmTimeout),
	}
	t.uiMu.Unlock()
}

// cancelPendingUI answers every pending request as cancelled.
func (t *Tenant) cancelPendingUI(sess *agent.Session) {
	t.uiMu.Lock()
	pending := t.uiPending
	t.uiPending = map[string]uiPending{}
	t.uiMu.Unlock()
	for id := range pending {
		_ = sess.SendRaw(map[string]any{"type": "extension_ui_response", "id": id, "cancelled": true})
	}
}

// clearPending drops tracking without answering (the child is going away).
func (t *Tenant) clearPendingUI() {
	t.uiMu.Lock()
	t.uiPending = map[string]uiPending{}
	t.uiMu.Unlock()
}

// expirePendingUI cancels requests past their deadline so a closed browser
// tab cannot leave the turn hanging forever.
func (t *Tenant) expirePendingUI(sess *agent.Session) {
	t.uiMu.Lock()
	now := time.Now()
	var expired []string
	for id, p := range t.uiPending {
		if now.After(p.Deadline) {
			expired = append(expired, id)
			delete(t.uiPending, id)
		}
	}
	t.uiMu.Unlock()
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
func (t *Tenant) ensureTap(sess *agent.Session) {
	if sess == nil {
		return
	}
	t.evMu.Lock()
	if t.tapSession == sess {
		t.evMu.Unlock()
		return
	}
	events, unsub := sess.Subscribe()
	t.tapSession = sess
	t.evMu.Unlock()
	go func() {
		defer unsub()
		for raw := range events {
			t.manager.Touch()
			ev := t.recordEvent(raw)
			t.broadcast(ev)
			t.trackUIRequest(raw)
		}
		// session closed (reap or restart): detach so a later session can
		// install a fresh tap
		t.evMu.Lock()
		if t.tapSession == sess {
			t.tapSession = nil
		}
		t.evMu.Unlock()
	}()
}

// recordEvent appends to the ring buffer with the next sequence number.
func (t *Tenant) recordEvent(raw []byte) loggedEvent {
	t.evMu.Lock()
	defer t.evMu.Unlock()
	t.eventSeq++
	ev := loggedEvent{seq: t.eventSeq, raw: append([]byte(nil), raw...)}
	t.eventLog = append(t.eventLog, ev)
	for len(t.eventLog) > eventRingMax || t.eventBytes > eventRingMaxBytes {
		t.eventBytes -= len(t.eventLog[0].raw)
		t.eventLog = t.eventLog[1:]
	}
	t.eventBytes += len(ev.raw)
	return ev
}

func (t *Tenant) broadcast(ev loggedEvent) {
	t.evMu.Lock()
	defer t.evMu.Unlock()
	for ch := range t.evClients {
		select {
		case ch <- ev:
		default: // slow client: it will catch up via Last-Event-ID replay
		}
	}
}

// eventsAfter returns ring events with seq > after.
func (t *Tenant) eventsAfter(after int64) []loggedEvent {
	t.evMu.Lock()
	defer t.evMu.Unlock()
	var out []loggedEvent
	for _, ev := range t.eventLog {
		if ev.seq > after {
			out = append(out, ev)
		}
	}
	return out
}

func (t *Tenant) attachEventClient() (chan loggedEvent, func()) {
	ch := make(chan loggedEvent, 256)
	t.evMu.Lock()
	t.evClients[ch] = struct{}{}
	t.evMu.Unlock()
	return ch, func() {
		t.evMu.Lock()
		delete(t.evClients, ch)
		t.evMu.Unlock()
	}
}

func (t *Tenant) sseConnected() bool {
	t.evMu.Lock()
	defer t.evMu.Unlock()
	return len(t.evClients) > 0
}

// handleChatEvents streams pi RPC events to the browser (SSE). Events are
// forwarded byte-for-byte with a sequence id; the web client interprets
// them, and its EventSource replays gaps via Last-Event-ID automatically.
func (t *Tenant) handleChatEvents(w http.ResponseWriter, r *http.Request) {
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

	events, detach := t.attachEventClient()
	defer detach()
	t.manager.Touch()

	sess := t.manager.Peek()
	t.ensureTap(sess) // nil-safe: tap starts once a child exists

	var sb strings.Builder
	fmt.Fprintf(&sb, "event: ready\ndata: {\"sessionId\":%q}\n\n", t.manager.CurrentID())
	if replayAfter >= 0 {
		for _, ev := range t.eventsAfter(replayAfter) {
			fmt.Fprintf(&sb, "id: %d\ndata: %s\n\n", ev.seq, ev.raw)
		}
	}
	// unanswered confirmation dialogs must resurface on any connect (a
	// fresh page has no Last-Event-ID and would otherwise orphan them)
	t.uiMu.Lock()
	pendingUI := make([]uiPending, 0, len(t.uiPending))
	for _, p := range t.uiPending {
		pendingUI = append(pendingUI, p)
	}
	t.uiMu.Unlock()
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
		case <-t.stopCh: // shutdown: release the stream for httpSrv.Shutdown
			return
		case <-heartbeat.C:
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			flusher.Flush()
			if cur := t.manager.Peek(); cur != nil {
				t.expirePendingUI(cur)
			}
			// a child may have been spawned since we attached
			t.ensureTap(t.manager.Peek())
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
