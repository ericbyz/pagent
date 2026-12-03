package server

import (
	"net/http"
	"io"
	"os"
	"path/filepath"

	"github.com/ericbyz/pagent/internal/skills"
)

// registerSkillsRoutes manages the agent skill layers. Installing or
// removing a skill bounces the pi session, which re-scans the directories
// on the next spawn (hot reload for the agent).
func (s *Server) registerSkillsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/skills", s.handleSkillsList)
	mux.HandleFunc("POST /api/skills", s.handleSkillsInstall)
	mux.HandleFunc("DELETE /api/skills/{name}", s.handleSkillsRemove)
}

func (s *Server) handleSkillsList(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, skills.List(s.cfg.BuiltinSkillsDir, s.cfg.InstalledSkillsDir))
}

func (s *Server) handleSkillsInstall(w http.ResponseWriter, r *http.Request) {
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

	tmp := filepath.Join(os.TempDir(), "pagent-skill-upload.zip")
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if _, err := io.Copy(out, file); err != nil {
		out.Close()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	out.Close()

	info, err := skills.Install(tmp, s.cfg.InstalledSkillsDir)
	os.Remove(tmp)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.manager.Restart()
	writeJSON(w, http.StatusOK, info)
}

func (s *Server) handleSkillsRemove(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := skills.Remove(s.cfg.InstalledSkillsDir, name); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.manager.Restart()
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ensurePiSkillsSettings writes pi's settings.json on first run so pi picks
// up the builtin layer (the installed layer lives in the agent dir already).
// EnsurePiSkillsSettings writes pi settings.json on first run so the agent
// sees the builtin skill layer. Safe to call on every start.
func EnsurePiSkillsSettings(agentDir, builtinDir string) {
	settings := filepath.Join(agentDir, "settings.json")
	if _, err := os.Stat(settings); err == nil {
		return // keep user settings
	}
	data, err := skills.SettingsJSON(builtinDir)
	if err != nil {
		return
	}
	_ = os.MkdirAll(agentDir, 0o755)
	_ = os.WriteFile(settings, data, 0o644)
}
