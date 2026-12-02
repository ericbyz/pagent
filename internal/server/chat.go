package server

import (
	"encoding/json"
	"net/http"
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
	// never echo the API key back to the browser
	writeJSON(w, http.StatusOK, map[string]any{
		"configured": cfg.Valid(),
		"base_url":   cfg.BaseURL,
		"api":        cfg.API,
		"model":      cfg.Model,
		"context":    cfg.Context,
		"key_set":    cfg.APIKey != "",
	})
}

func (s *Server) handlePutModels(w http.ResponseWriter, r *http.Request) {
	var in modelcfg.Config
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if !in.Valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": "base_url and model are required; api must be one of " +
				"openai-completions/openai-responses/anthropic-messages/google-generative-ai"})
		return
	}
	// an empty api_key keeps the stored one (settings form omits the field)
	if in.APIKey == "" {
		if old, err := modelcfg.Load(s.modelPath); err == nil {
			in.APIKey = old.APIKey
		}
	}
	if err := modelcfg.Save(s.modelPath, in); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// render pi models.json and bounce the session so the new model is live
	if _, err := modelcfg.WritePiModels(s.cfg.AgentDir, s.cfg.ProviderID, in); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.manager.Restart()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restarted": true})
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
	if in.Message == "" {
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
	sess := s.requireSession(w, r)
	if sess == nil {
		return
	}
	if err := sess.Abort(r.Context()); err != nil {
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
		msg["value"] = in.Value
	}
	if err := sess.SendRaw(msg); err != nil {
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
