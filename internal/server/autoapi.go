package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/automation"
	"github.com/ericbyz/pagent/internal/modelcfg"
)

// registerAutomationRoutes wires the scheduled-prompt CRUD + run-now.
func (s *Server) registerAutomationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/automations", s.tHandler((*Tenant).handleAutomationsList))
	mux.HandleFunc("POST /api/automations", s.tHandler((*Tenant).handleAutomationsCreate))
	mux.HandleFunc("PUT /api/automations", s.tHandler((*Tenant).handleAutomationsSave))
	mux.HandleFunc("POST /api/automations/run", s.tHandler((*Tenant).handleAutomationsRun))
}

func (t *Tenant) handleAutomationsList(w http.ResponseWriter, _ *http.Request) {
	tasks, err := t.auto.Load()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, tasks)
}

// decodeTaskList is the shared PUT body (full replace keeps the UI simple).
func (t *Tenant) decodeTaskList(w http.ResponseWriter, r *http.Request) []automation.Task {
	var in struct {
		Tasks []automation.Task `json:"tasks"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return nil
	}
	for i := range in.Tasks {
		if err := automation.Validate(in.Tasks[i]); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "task " + in.Tasks[i].Name + ": " + err.Error()})
			return nil
		}
	}
	return in.Tasks
}

func (t *Tenant) handleAutomationsCreate(w http.ResponseWriter, r *http.Request) {
	tasks := t.decodeTaskList(w, r)
	if tasks == nil {
		return
	}
	if err := t.auto.Save(tasks); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, tasks)
}

func (t *Tenant) handleAutomationsSave(w http.ResponseWriter, r *http.Request) {
	t.handleAutomationsCreate(w, r)
}

// handleAutomationsRun executes one task right now and returns its result,
// bypassing the scheduler.
func (t *Tenant) handleAutomationsRun(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Prompt string `json:"prompt"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if in.Prompt == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing prompt"})
		return
	}

	runCtx, cancel := contextWithTimeout(r.Context(), 5*time.Minute)
	defer cancel()
	cur, err := modelcfg.Load(t.modelPath)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	// NoSession: a run-now must not create a conversation in the sidebar.
	// Interactive=false: nobody answers confirmations in a fire-and-forget
	// run, so confirm-gated tools are denied outright (SEC-8).
	sess, err := agent.Spawn(agent.SpawnOptions{
		PiPath: t.cfg.PiBinary, BridgePath: t.cfg.BridgePath, SessionsDir: t.cfg.SessionsDir,
		WorkDir: t.cfg.WorkDir, HostURL: t.cfg.HostURL(), AgentDir: t.cfg.AgentDir,
		Model: cur.DefaultModelID(), NoSession: true, DataDir: t.cfg.DataDir,
		Interactive: false, ModelEnvs: modelcfg.EnvVars(cur),
	}, slog.Default())
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	defer sess.Close()

	text, err := sess.PromptAndWait(runCtx, in.Prompt, 4*time.Minute)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"text": text})
}

// helpers kept tiny to avoid widening imports elsewhere.
func contextWithTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, d)
}
