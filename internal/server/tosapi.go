package server

// TOS surface after Phase C: pagent no longer stores a TOS account — every
// TOS call runs as the requesting user. /api/tos/get forwards the browser
// session; the base URL is configuration, not a credential.

import (
	"encoding/json"
	"net/http"

	"github.com/ericbyz/pagent/internal/tosbridge"
	"github.com/ericbyz/pagent/internal/toscli"
)

// tosBaseURL returns the TOS web API origin (config resolution lives in
// config.Config.TOSBase).
func (s *Server) tosBaseURL() string { return s.cfg.TOSBase() }

// registerTOSRoutes exposes the whitelisted read proxy (config endpoints
// are gone: there is no stored account to configure anymore) plus the
// allowlisted TOS CLI runner (internal/toscli).
func (s *Server) registerTOSRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/tos/get", s.handleTOSGet)
	mux.HandleFunc("POST /api/tos/cli", s.handleTOSCLI)
}

// handleTOSCLI runs one allowlisted read-only TOS CLI query (internal/
// toscli: fixed argv, the agent only picks a key). Reachable by the pi
// child (bridge token) and by signed-in users.
func (s *Server) handleTOSCLI(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Command string `json:"command"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in); err != nil || in.Command == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "请选择要查询的命令"})
		return
	}
	c, ok := toscli.Lookup(in.Command)
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "不支持的查询: " + in.Command})
		return
	}
	raw, err := toscli.Run(r.Context(), c)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

// handleTOSGet proxies a whitelisted read to the TOS web API as the
// requesting user (their browser session is forwarded verbatim; the
// validator has already proven the session live).
func (s *Server) handleTOSGet(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	switch in.Path {
	case "/v2/app/list", "/v2/storage/list/volume", "/v2/desktop/init", "/v2/folder/list", "/v2/login/state":
	default:
		writeJSON(w, http.StatusForbidden, map[string]string{
			"error": "path not in the TOS read allowlist"})
		return
	}
	ck := stripSessionCookie(r.Header.Get("Cookie"))
	if tenant := s.tenantFromBridge(r); tenant != nil {
		// A child cannot supply a different session via request headers.
		ck = ""
		if active := tenant.chatCookie.Load(); active != nil {
			ck = *active
		}
	}
	if ck == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "no TOS session"})
		return
	}
	client, err := tosbridge.NewCookieClient(s.tosBaseURL(), ck)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	raw, err := client.Get(in.Path)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	// pass the TOS envelope through untouched
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}
