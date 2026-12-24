package server

// TOS surface after Phase C: pagent no longer stores a TOS account — every
// TOS call runs as the requesting user. /api/tos/get forwards the browser
// session; the base URL is configuration, not a credential.

import (
	"encoding/json"
	"net/http"

	"github.com/ericbyz/pagent/internal/tosbridge"
)

// tosBaseURL returns the TOS web API origin (config resolution lives in
// config.Config.TOSBase).
func (s *Server) tosBaseURL() string { return s.cfg.TOSBase() }

// registerTOSRoutes exposes the whitelisted read proxy (config endpoints
// are gone: there is no stored account to configure anymore).
func (s *Server) registerTOSRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/tos/get", s.handleTOSGet)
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
