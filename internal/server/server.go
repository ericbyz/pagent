// Package server implements the HTTP host of pagent.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/ai"
	"github.com/ericbyz/pagent/internal/authz"
	"github.com/ericbyz/pagent/internal/automation"
	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/jobs"
	"github.com/ericbyz/pagent/internal/media"
	"github.com/ericbyz/pagent/internal/nasfs"
	"github.com/ericbyz/pagent/internal/policy"
	"github.com/ericbyz/pagent/internal/search"
	"github.com/ericbyz/pagent/internal/version"
)

// Server serves the JSON API under /api/ and the web UI from assets.
type Server struct {
	cfg       config.Config
	policy    atomic.Pointer[policy.Engine]
	manager   *agent.Manager
	modelPath string
	nas       *nasfs.Service
	tosPath   string
	tos       tosSession
	auto      *automation.Store
	handler   http.Handler

	// semantic search (nil in minimal deployments)
	search      *search.Indexer
	embedPath   string
	libraryPath string
	sessionPath string
	// uiPrefsPath archives the UI language so the agent matches it
	uiPrefsPath string

	// AI manager (V2 Model Registry; nil in minimal deployments)
	aiMgr *ai.Manager
	log   *slog.Logger

	// V2 job scheduler persistence (nil in minimal deployments)
	jobsStore *jobs.Store

	// V2 media manager (nil in minimal deployments)
	mediaStore  *media.Store
	mediaSubmit func(path, kind, name string, size, mtime int64, lowCPU bool) (string, error)

	// stopCh is closed when the process begins shutting down; SSE handlers
	// watch it so http.Server.Shutdown does not block on their open streams
	// (Shutdown does not cancel request contexts).
	stopCh chan struct{}

	// auth state: the independent permission layer (internal/authz) owns
	// sessions, the TOS validation cache, CSRF, the login limiter and the
	// scoped-confirmation grants; adminPath points at its password file.
	// secretKey is the TOS credential encryption handle (SEC-6).
	adminPath string
	authz     *authz.Service
	grants    *authz.Grants

	// pendingUI tracks unanswered extension_ui_request events (the policy
	// confirmation dialogs) so they can be replayed to reconnecting browsers
	// and cancelled on timeout, abort or session switch (SEC-8).
	uiMu      sync.Mutex
	uiPending map[string]uiPending

	// event hub (P1-9): one tap per live pi session feeds a sequence-
	// numbered ring buffer; SSE clients attach to the hub so an open page
	// neither spawns pi nor dies with an idle-reaped child.
	evMu       sync.Mutex
	evClients  map[chan loggedEvent]struct{}
	eventLog   []loggedEvent
	eventBytes int
	eventSeq   int64
	tapSession *agent.Session

	// secretKey lazily loads/creates DataDir/.hostkey for encrypting stored
	// TOS credentials.
	secretKey  []byte
	secretOnce sync.Once
}

// uiPending is one unanswered extension UI request.
type uiPending struct {
	Method   string
	Title    string
	Raw      []byte
	Deadline time.Time
}

// New builds the handler tree. assets is the root of the built web UI
// (web.Dist() in production); manager and nas may be nil in minimal
// deployments, which makes the chat/fs endpoints answer 503.
func New(cfg config.Config, logger *slog.Logger, assets fs.FS, manager *agent.Manager, nas *nasfs.Service) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		cfg:         cfg,
		log:         logger,
		manager:     manager,
		modelPath:   cfg.ModelPath,
		nas:         nas,
		tosPath:     cfg.TOSConfigPath,
		auto:        automation.NewStore(filepath.Join(cfg.DataDir, "automations.json")),
		embedPath:   filepath.Join(cfg.DataDir, "embed.cfg.json"),
		uiPrefsPath: filepath.Join(cfg.DataDir, "ui.json"),
		adminPath:   filepath.Join(cfg.DataDir, "admin.json"),
		uiPending:   map[string]uiPending{},
		evClients:   map[chan loggedEvent]struct{}{},
		stopCh:      make(chan struct{}),
	}

	// independent permission layer (internal/authz)
	s.authz = authz.NewService(s.adminPath)
	s.authz.TOS.Base = s.tosBaseURL
	s.grants = authz.NewGrants()

	s.policy.Store(policy.NewV2(policy.Preset(cfg.PolicyPreset), cfg.PolicyAllow, cfg.PolicyDeny, nil, s.grants))

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/policy", s.handleGetPolicy)
	mux.HandleFunc("PUT /api/policy", s.handlePutPolicy)
	mux.HandleFunc("GET /api/policy/grants", s.handleGetGrants)
	mux.HandleFunc("POST /api/policy/grants", s.handlePostGrant)
	mux.HandleFunc("DELETE /api/policy/grants", s.handleDeleteGrants)
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/version", s.handleVersion)
	mux.HandleFunc("POST /api/bridge/policy", s.handleBridgePolicy)
	mux.HandleFunc("GET /api/auth", s.handleGetAuth)
	mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)
	mux.HandleFunc("PUT /api/auth/password", s.handleAuthPassword)
	if s.nas != nil {
		s.registerFSRoutes(mux)
		s.registerSkillsRoutes(mux)
	}
	if s.auto != nil {
		s.registerAutomationRoutes(mux)
	}
	s.registerChatRoutes(mux)
	s.registerSearchRoutes(mux)
	s.registerLibraryRoutes(mux)
	s.registerAIRoutes(mux)
	s.registerJobsRoutes(mux)
	s.registerMediaRoutes(mux)
	s.registerSpacesRoutes(mux)
	mux.HandleFunc("GET /api/ui-prefs", s.handleGetUiPrefs)
	mux.HandleFunc("PUT /api/ui-prefs", s.handlePutUiPrefs)
	// Unknown API routes answer with JSON, not with the SPA shell.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	})
	// Registered without a method: ServeMux rejects a method-less "/api/"
	// next to a method-specific root pattern.
	mux.Handle("/", static(assets))

	s.handler = s.authWrap(withAccessLog(mux, logger))
	return s
}

// Handler returns the fully wired handler, for tests and for custom servers.
func (s *Server) Handler() http.Handler { return s.handler }

// Run listens on the configured port until ctx is cancelled, then shuts down
// gracefully.
func (s *Server) Run(ctx context.Context) error {
	httpSrv := &http.Server{
		Addr:              fmt.Sprintf(":%d", s.cfg.Port),
		Handler:           s.handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second, // keep-alive idle, SSE writes exempt
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- httpSrv.ListenAndServe()
	}()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		// abort SSE streams first: Shutdown waits for active handlers, and
		// open event streams would otherwise block it until the timeout.
		close(s.stopCh)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := httpSrv.Shutdown(shutdownCtx); err != nil {
			_ = httpSrv.Close() // still-held connections (rare): drop them
			return err
		}
		return nil
	}
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// SetPolicyRules swaps in policy-v2 parameter rules (loaded by cmd/pagent
// from the runtime override file) and restarts the engine with them.
func (s *Server) SetPolicyRules(rules []policy.Rule) {
	cur := s.policy.Load()
	s.policy.Store(policy.NewV2(cur.Preset(), cur.AllowList(), cur.DenyList(), rules, s.grants))
}

func (s *Server) handleVersion(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{
		"version": version.Version,
		"pi":      version.Pi,
		"workdir": s.cfg.WorkDir,
	})
}

// handleBridgePolicy answers the bridge extension's tool_call gate. The
// request is the tool call as pi saw it; the response is the verdict the
// bridge enforces (bridge/src/index.ts).
func (s *Server) handleBridgePolicy(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Tool  string `json:"tool"`
		Input any    `json:"input"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if req.Tool == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing tool"})
		return
	}
	v := s.policy.Load().Decide(req.Tool, req.Input)
	writeJSON(w, http.StatusOK, v)
}

// handleGetUiPrefs returns the archived UI preferences (language).
func (s *Server) handleGetUiPrefs(w http.ResponseWriter, _ *http.Request) {
	var out struct {
		Locale string `json:"locale"`
	}
	if data, err := os.ReadFile(s.uiPrefsPath); err == nil {
		_ = json.Unmarshal(data, &out)
	}
	writeJSON(w, http.StatusOK, out)
}

// handlePutUiPrefs archives UI preferences set in the web app.
func (s *Server) handlePutUiPrefs(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Locale string `json:"locale"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*1024)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	switch in.Locale {
	case "auto", "zh-CN", "en":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "locale must be auto, zh-CN or en"})
		return
	}
	data, _ := json.MarshalIndent(map[string]string{"locale": in.Locale}, "", "  ")
	tmp := s.uiPrefsPath + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := os.Rename(tmp, s.uiPrefsPath); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// the reply language rides on the pi child's env; bounce it so the next
	// turn spawns with the new instruction
	if s.manager != nil {
		s.manager.Restart()
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true, "restarted": true})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// static serves a single-page app: existing files are returned as they are,
// any other path renders the entry page so client-side routes keep working.
func static(assets fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if name == "" || name == "." {
			name = "index.html"
		}
		if _, err := fs.Stat(assets, name); err != nil {
			name = "index.html"
			w.Header().Set("Cache-Control", "no-cache")
		}
		http.ServeFileFS(w, r, assets, name)
	})
}

func withAccessLog(next http.Handler, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rec, r)
		logger.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"dur", time.Since(start).Round(time.Millisecond),
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

// Flush proxies the Flusher interface so SSE handlers keep streaming through
// the access-log wrapper.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
