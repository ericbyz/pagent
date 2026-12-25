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
	"time"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/ai"
	"github.com/ericbyz/pagent/internal/authz"
	"github.com/ericbyz/pagent/internal/automation"
	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/embedcfg"
	"github.com/ericbyz/pagent/internal/jobs"
	"github.com/ericbyz/pagent/internal/media"
	"github.com/ericbyz/pagent/internal/modelcfg"
	"github.com/ericbyz/pagent/internal/nasfs"
	"github.com/ericbyz/pagent/internal/policy"
	"github.com/ericbyz/pagent/internal/search"
	"github.com/ericbyz/pagent/internal/version"
)

// Server serves the JSON API under /api/ and the web UI from assets.
// Per-user state lives in Tenants (authz Phase C); what remains here is
// process-global and admin-managed: model providers, the embedding config,
// V2 spaces/registry, the media store and its scheduler.
type Server struct {
	cfg       config.Config
	modelPath string
	handler   http.Handler

	// V2 global index spaces (nil in minimal deployments) — admin-managed;
	// the global indexer instance backs them. User searches go through the
	// per-tenant indexers instead.
	search   *search.Indexer
	embedPath string

	// AI manager (V2 Model Registry; nil in minimal deployments) — admin
	aiMgr *ai.Manager
	log   *slog.Logger

	// V2 media manager + its scheduler store (global, admin-managed)
	mediaStore  *media.Store
	mediaJobs   *jobs.Store
	mediaSubmit func(path, kind, name string, size, mtime int64, lowCPU bool) (string, error)

	// stopCh is closed when the process begins shutting down; SSE handlers
	// watch it so http.Server.Shutdown does not block on their open streams
	// (Shutdown does not cancel request contexts).
	stopCh chan struct{}

	// auth state: the independent permission layer (internal/authz) owns
	// TOS identity resolution, CSRF and the scoped-confirmation grants.
	authz  *authz.Service

	// tenants: lazily-built per-user runtimes (chat manager, fence,
	// indexer, jobs, automations, policy, grants, chat event hub)
	tenantsMu sync.Mutex
	tenants   map[string]*Tenant

	// policyPreset seeds a fresh tenant's engine
	policyPreset string
	policyAllow  []string
	policyDeny   []string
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
func New(cfg config.Config, logger *slog.Logger, assets fs.FS) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	s := &Server{
		cfg:          cfg,
		log:          logger,
		modelPath:    cfg.ModelPath,
		embedPath:    filepath.Join(cfg.DataDir, "embed.cfg.json"),
		tenants:      map[string]*Tenant{},
		policyPreset: cfg.PolicyPreset,
		policyAllow:  cfg.PolicyAllow,
		policyDeny:   cfg.PolicyDeny,
		stopCh:       make(chan struct{}),
	}

	// independent permission layer (internal/authz)
	s.authz = authz.NewService()
	s.authz.TOS.Base = s.tosBaseURL

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/policy", s.tHandler((*Tenant).handleGetPolicy))
	mux.HandleFunc("PUT /api/policy", s.tHandler((*Tenant).handlePutPolicy))
	mux.HandleFunc("GET /api/policy/grants", s.tHandler((*Tenant).handleGetGrants))
	mux.HandleFunc("POST /api/policy/grants", s.tHandler((*Tenant).handlePostGrant))
	mux.HandleFunc("DELETE /api/policy/grants", s.tHandler((*Tenant).handleDeleteGrants))
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/version", s.handleVersion)
	// The bridge already knows its own workspace. Keep /api/version
	// and the host's workdir outside the bridge scope.
	mux.HandleFunc("GET /api/bridge/info", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"version": version.Version, "pi": version.Pi})
	})
	mux.HandleFunc("POST /api/bridge/policy", s.handleBridgePolicy)
	mux.HandleFunc("GET /api/auth", s.handleGetAuth)
	s.registerFSRoutes(mux)
	s.registerSkillsRoutes(mux)
	s.registerAutomationRoutes(mux)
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
// It serves the user surface under any of its portal prefixes (TerraSync-style
// portal path /pagent/*, and the platform /v2/proxy/pagent/* channel whose
// gateway may forward the prefix unstripped), plus the bare paths for dev,
// bridge callbacks and direct LAN access.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/pagent":
			http.Redirect(w, r, "/pagent/", http.StatusMovedPermanently)
			return
		case r.URL.Path == "/pagent/" || strings.HasPrefix(r.URL.Path, "/pagent/"):
			http.StripPrefix("/pagent", s.handler).ServeHTTP(w, r)
			return
		case strings.HasPrefix(r.URL.Path, "/v2/proxy/pagent/"):
			http.StripPrefix("/v2/proxy/pagent", s.handler).ServeHTTP(w, r)
			return
		}
		s.handler.ServeHTTP(w, r)
	})
}

// BridgeHandler returns a handler for the loopback TCP listener. In
// production it only exposes the endpoints the pi bridge needs
// (authz.BridgeAllowed + health); anything else answers 404 so the LAN
// cannot reach the API on the port. With PAGENT_DEV_USER set (development
// checkouts) the full handler is exposed instead — see devSubject.
func (s *Server) BridgeHandler() http.Handler {
	if os.Getenv(authz.DevUserEnv) != "" {
		return s.handler
	}
	guard := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !bridgeAllowed(r.URL.Path) && r.URL.Path != "/api/health" {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	return guard(s.handler)
}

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

// SetPolicyRules seeds future tenants with policy-v2 parameter rules
// (loaded by cmd/pagent from the global override file). Each tenant keeps
// its own engine; existing tenants are updated in place.
func (s *Server) SetPolicyRules(rules []policy.Rule) {
	s.tenantsMu.Lock()
	defer s.tenantsMu.Unlock()
	for _, t := range s.tenants {
		cur := t.policy.Load()
		t.policy.Store(policy.NewV2(cur.Preset(), cur.AllowList(), cur.DenyList(), rules, t.grants))
	}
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
	// the gate is called by the pi child (bridge token) and, in tests and
	// future client tooling, by an authenticated user
	t := s.tenantFromBridge(r)
	if t == nil {
		t = s.tenantOf(r)
	}
	if t == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unknown bridge token"})
		return
	}
	v := t.policy.Load().Decide(req.Tool, req.Input)
	writeJSON(w, http.StatusOK, v)
}

// userPrefsPath is the per-user UI preference file (language).
func (s *Server) userPrefsPath(r *http.Request) string {
	return filepath.Join(TenantDir(s.cfg.DataDir, subjectName(r)), "ui.json")
}

// subjectName extracts the TOS username from the request ("" when absent).
func subjectName(r *http.Request) string {
	return authz.SubjectNameFrom(r.Context())
}

// handleGetUiPrefs returns the archived UI preferences (language).
func (s *Server) handleGetUiPrefs(w http.ResponseWriter, r *http.Request) {
	var out struct {
		Locale string `json:"locale"`
	}
	if data, err := os.ReadFile(s.userPrefsPath(r)); err == nil {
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
	path := s.userPrefsPath(r)
	data, _ := json.MarshalIndent(map[string]string{"locale": in.Locale}, "", "  ")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if err := os.Rename(tmp, path); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	// the reply language rides on the pi child's env; bounce it so the next
	// turn spawns with the new instruction
	if t := s.tenantOf(r); t != nil {
		t.manager.Restart()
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
			w.Header().Set("Cache-Control", "no-cache")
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

// ---- tenants (authz Phase C) ----

// nasRoots maps config roots to fence roots (see cmd/pagent serve).
func nasRoots(in []config.FSRoot) []nasfs.Root {
	out := make([]nasfs.Root, 0, len(in))
	for _, r := range in {
		out = append(out, nasfs.Root{Path: r.Path, Mode: r.Mode})
	}
	return out
}

// tenantOf resolves (and lazily builds) the calling user's runtime.
func (s *Server) tenantOf(r *http.Request) *Tenant {
	name := subjectName(r)
	if name == "" {
		return nil
	}
	s.tenantsMu.Lock()
	if t, ok := s.tenants[name]; ok {
		s.tenantsMu.Unlock()
		t.Touch()
		return t
	}
	s.tenantsMu.Unlock()
	t := s.tenantsGet(name)
	if t == nil {
		return nil
	}
	s.startTenant(t)
	t.Touch()
	return t
}

// tenantsGet builds (or returns) the tenant outside the registry lock.
func (s *Server) tenantsGet(name string) *Tenant {
	s.tenantsMu.Lock()
	defer s.tenantsMu.Unlock()
	if t, ok := s.tenants[name]; ok {
		return t
	}
	importEmbed := func(ctx context.Context, userEmbedPath string) error {
		if s.aiMgr == nil {
			return nil
		}
		userCfg, _ := embedcfg.Load(userEmbedPath)
		if userCfg.BaseURL == "" {
			return nil
		}
		return s.aiMgr.SyncEmbeddingConfig(ctx, userCfg)
	}
	// build outside the lock via a tiny copy of Get's body
	t := newTenant(s.cfg, name, s.log, importEmbed)
	t.stopCh = s.stopCh
	t.srv = s
	s.tenants[name] = t
	return t
}

// startTenant wires per-tenant background loops: the automation scheduler,
// the pi idle reaper and interrupted-scan resume.
func (s *Server) startTenant(t *Tenant) {
	runner := func(ctx context.Context, prompt string) (string, error) {
		cur, err := modelcfg.Load(s.modelPath)
		if err != nil {
			return "", err
		}
		// NoSession: a scheduled prompt must not drop a JSONL into the
		// sessions directory every run. NonInteractive: a scheduled run has
		// nobody to confirm with, so confirm-gated tools are denied (SEC-8).
		sess, err := agent.Spawn(agent.SpawnOptions{
			PiPath: t.cfg.PiBinary, BridgePath: t.cfg.BridgePath,
			SessionsDir: t.cfg.SessionsDir, WorkDir: t.cfg.WorkDir,
			HostURL: t.cfg.HostURL(), AgentDir: t.cfg.AgentDir,
			Model: cur.DefaultModelID(), NoSession: true, DataDir: t.cfg.DataDir,
			Owner: t.name, Interactive: false, ModelEnvs: modelcfg.EnvVars(cur),
		}, t.log)
		if err != nil {
			return "", err
		}
		defer sess.Close()
		return sess.PromptAndWait(ctx, prompt, 5*time.Minute)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.schedCancel = cancel
	automation.NewScheduler(t.auto, runner).Start(ctx)
	t.manager.StartIdleReaper(ctx)
	// EXPERIMENT: resume disabled to isolate the windows handle leak
	_ = t.ix
}

// tenantFromBridge resolves the pi child's owner from its token.
func (s *Server) tenantFromBridge(r *http.Request) *Tenant {
	tok := r.Header.Get(bridgeHeader)
	owner, ok := agent.ValidBridgeToken(tok)
	if !ok || owner == "" {
		return nil
	}
	return s.tenantsGet(owner)
}

// TenantFor returns (building if needed) the named user's runtime. Test
// and admin tooling hook — handlers use tenantOf instead.
func (s *Server) TenantFor(name string) *Tenant { return s.tenantsGet(name) }

// CloseTenants releases every tenant's handles (shutdown, tests). On
// Windows, Defender briefly locks freshly written files and modernc sqlite
// releases the main db asynchronously — the per-tenant db (and WAL
// sidecars) is probe-removed so the test TempDir cleanup cannot race.
// Production (Linux) never calls this.
func (s *Server) CloseTenants() {
	s.tenantsMu.Lock()
	defer s.tenantsMu.Unlock()
	for _, t := range s.tenants {
		t.Close()
		deadline := time.Now().Add(2 * time.Second)
		for _, suffix := range []string{"search.db", "search.db-wal", "search.db-shm"} {
			dbPath := filepath.Join(t.dir, suffix)
			for {
				err := os.Remove(dbPath)
				if err == nil || os.IsNotExist(err) || time.Now().After(deadline) {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
	}
	s.tenants = map[string]*Tenant{}
}

// SetSearch installs the GLOBAL indexer backing the admin index-space
// endpoints (V2 §6). User searches go through per-tenant indexers.
func (s *Server) SetSearch(ix *search.Indexer) { s.search = ix }

// tHandler adapts a per-tenant handler for the mux: it resolves the
// caller's tenant and 503s when there is none (unauthenticated bridge).
func (s *Server) tHandler(h func(*Tenant, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t := s.tenantOf(r)
		if t == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "no session"})
			return
		}
		h(t, w, r)
	}
}

// requireAdminHandler adapts a per-tenant handler behind the admin gate
// (global resources: model providers, skills installs, embedding config).
func (s *Server) requireAdminHandler(h func(*Tenant, http.ResponseWriter, *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t := s.tenantOf(r)
		if t == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "no session"})
			return
		}
		if !s.subjectAdmin(r) {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅管理员可以修改全局设置"})
			return
		}
		h(t, w, r)
	}
}

// subjectAdmin reports whether the request's subject is a TOS administrator.
func (s *Server) subjectAdmin(r *http.Request) bool {
	sub := authz.SubjectFrom(r.Context())
	return sub != nil && sub.Admin
}

// requireAdmin resolves the tenant and gates on the TOS admin role.
func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) *Tenant {
	t := s.tenantOf(r)
	if t == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "no session"})
		return nil
	}
	if !s.subjectAdmin(r) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "仅管理员可以修改全局设置"})
		return nil
	}
	return t
}
