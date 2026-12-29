package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/ericbyz/pagent/internal/skills"
)

// registerSkillsRoutes manages the agent skill layers. Installing or
// removing a skill bounces the pi session, which re-scans the directories
// on the next spawn (hot reload for the agent).
func (s *Server) registerSkillsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/skills/market", func(w http.ResponseWriter, r *http.Request) {
		items, err := skills.Market()
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": "无法读取技能市场"})
			return
		}
		writeJSON(w, 200, items)
	})
	mux.HandleFunc("GET /api/skills/market/{name}", func(w http.ResponseWriter, r *http.Request) {
		files, err := skills.MarketFiles(r.PathValue("name"))
		if err != nil {
			marketError(w, err)
			return
		}
		writeJSON(w, 200, files)
	})
	mux.HandleFunc("POST /api/skills/market/{name}", s.requireAdminHandler((*Tenant).handleMarketInstall))
	mux.HandleFunc("GET /api/skills", s.tHandler((*Tenant).handleSkillsList))
	mux.HandleFunc("POST /api/skills", s.requireAdminHandler((*Tenant).handleSkillsInstall))
	mux.HandleFunc("DELETE /api/skills/{name}", s.requireAdminHandler((*Tenant).handleSkillsRemove))
}

func marketError(w http.ResponseWriter, err error) {
	code, msg := http.StatusInternalServerError, "技能包读取或安装失败"
	switch {
	case errors.Is(err, fs.ErrNotExist):
		code, msg = http.StatusNotFound, "市场中没有这个技能"
	case errors.Is(err, skills.ErrSkillExists):
		code, msg = http.StatusConflict, err.Error()
	}
	writeJSON(w, code, map[string]string{"error": msg})
}

func (t *Tenant) handleMarketInstall(w http.ResponseWriter, r *http.Request) {
	t.skillsMu.Lock()
	defer t.skillsMu.Unlock()
	if !t.canReloadSkills(w, r) {
		return
	}
	info, err := skills.InstallMarket(r.PathValue("name"), t.cfg.BuiltinSkillsDir, t.cfg.InstalledSkillsDir)
	if err != nil {
		marketError(w, err)
		return
	}
	t.manager.Restart()
	writeJSON(w, http.StatusCreated, info)
}

// A fresh pi process discovers the updated skill layer. Preserve its current
// conversation and refuse to interrupt a reply, even from another browser tab.
func (t *Tenant) canReloadSkills(w http.ResponseWriter, r *http.Request) bool {
	sess := t.manager.Peek()
	if sess == nil {
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	raw, err := sess.Request(ctx, "get_state", nil)
	var state struct {
		Data *struct {
			ID         string `json:"sessionId"`
			Streaming  bool   `json:"isStreaming"`
			Compacting bool   `json:"isCompacting"`
			Pending    int    `json:"pendingMessageCount"`
		} `json:"data"`
	}
	if err != nil || json.Unmarshal(raw, &state) != nil || state.Data == nil || state.Data.Streaming || state.Data.Compacting || state.Data.Pending > 0 {
		writeJSON(w, 409, map[string]string{"error": "对话正在处理中，请稍后再修改技能"})
		return false
	}
	for _, info := range t.manager.ListSessions("") {
		if info.ID == state.Data.ID {
			t.manager.SetResumePath(info.Path)
			break
		}
	}
	return true
}

func (t *Tenant) handleSkillsList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, skills.List(t.cfg.BuiltinSkillsDir, t.cfg.InstalledSkillsDir))
}

func (t *Tenant) handleSkillsInstall(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "expected multipart form with a zip file"})
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing file field"})
		return
	}
	defer file.Close()

	out, err := os.CreateTemp("", "pagent-skill-*.zip")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	defer os.Remove(out.Name())
	if _, err := io.Copy(out, file); err != nil {
		out.Close()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := out.Close(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}

	t.skillsMu.Lock()
	defer t.skillsMu.Unlock()
	if !t.canReloadSkills(w, r) {
		return
	}
	info, err := skills.Install(out.Name(), t.cfg.InstalledSkillsDir)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	t.manager.Restart()
	writeJSON(w, http.StatusOK, info)
}

func (t *Tenant) handleSkillsRemove(w http.ResponseWriter, r *http.Request) {
	t.skillsMu.Lock()
	defer t.skillsMu.Unlock()
	if !t.canReloadSkills(w, r) {
		return
	}
	name := r.PathValue("name")
	if err := skills.Remove(t.cfg.InstalledSkillsDir, name); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	t.manager.Restart()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// EnsurePiSkillsSettings keeps pi's settings.json pointed at both skill
// layers with built-in tools off (P1-6: the installed layer lives under
// DataDir, not the agent dir, so it must be listed explicitly; SEC-4).
// Existing settings are merged on every start, so upgrades repair the file.
func EnsurePiSkillsSettings(agentDir, builtinDir, installedDir string) {
	settings := filepath.Join(agentDir, "settings.json")
	var existing []byte
	if data, err := os.ReadFile(settings); err == nil {
		existing = data
	}
	data, err := skills.SettingsJSON(builtinDir, installedDir, existing)
	if err != nil {
		return
	}
	_ = os.MkdirAll(agentDir, 0o755)
	_ = os.WriteFile(settings, data, 0o644)
}
