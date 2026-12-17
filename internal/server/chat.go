package server

import (
	"context"
	"encoding/json"
	"net/http"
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
	// empty api_key keeps the stored one per provider (settings form omits it)
	old, _ := modelcfg.Load(s.modelPath)
	for i := range in.Providers {
		if in.Providers[i].APIKey == "" && i < len(old.Providers) && old.Providers[i].SameEndpoint(in.Providers[i]) {
			in.Providers[i].APIKey = old.Providers[i].APIKey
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
	s.manager.Restart()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restarted": true})
}

// handleChatModels lists provider/model pairs the current pi session can
// switch to (from pi itself, so it reflects what the session really offers).
func (s *Server) handleChatModels(w http.ResponseWriter, r *http.Request) {
	sess := s.requireSession(w, r)
	if sess == nil {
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
	writeJSON(w, http.StatusOK, map[string]bool{"new_session": true})
}

func (s *Server) handleChatHistory(w http.ResponseWriter, r *http.Request) {
	sess := s.requireSession(w, r)
	if sess == nil {
		return
	}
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
	sess := s.requireSession(w, r)
	if sess == nil {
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
	if err := s.manager.SwitchTo(in.Path); err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// handleChatEvents streams pi RPC events to the browser (SSE). Events are
// forwarded byte-for-byte; the web client interprets them.
func (s *Server) handleChatEvents(w http.ResponseWriter, r *http.Request) {
	sess := s.requireSession(w, r)
	if sess == nil {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	events, unsub := sess.Subscribe()
	defer unsub()
	// so a fresh subscriber knows where the session stands
	if _, err := w.Write([]byte("event: ready\ndata: {}\n\n")); err != nil {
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
		case raw, ok := <-events:
			if !ok {
				return
			}
			if _, err := w.Write(append(append([]byte("data: "), raw...), '\n', '\n')); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
