package server

import (
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/ericbyz/pagent/internal/skills"
)

// registerSkillsRoutes manages the agent skill layers. Installing or
// removing a skill bounces the pi session, which re-scans the directories
// on the next spawn (hot reload for the agent).
func (s *Server) registerSkillsRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/skills", s.tHandler((*Tenant).handleSkillsList))
	mux.HandleFunc("POST /api/skills", s.requireAdminHandler((*Tenant).handleSkillsInstall))
	mux.HandleFunc("DELETE /api/skills/{name}", s.requireAdminHandler((*Tenant).handleSkillsRemove))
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

	info, err := skills.Install(tmp, t.cfg.InstalledSkillsDir)
	os.Remove(tmp)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	t.manager.Restart()
	writeJSON(w, http.StatusOK, info)
}

func (t *Tenant) handleSkillsRemove(w http.ResponseWriter, r *http.Request) {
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
