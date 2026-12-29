package server

// Tenant is one TOS user's runtime (authz Phase C / F-17): chat manager,
// file fence, indexer, job store, automations, policy and grants — all
// rooted at dataDir/users/<name> so no state is shared between users.
// Built lazily on the user's first request and kept warm; an idle-reaped
// pi child costs nothing, the sqlite handles are small.
//
// Global (per-process, admin-managed) state stays on Server: model
// providers, the embedding config, V2 index spaces, the media store and
// its scheduler. See docs/architecture.md「权限层目标形态」.

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/ericbyz/pagent/internal/db"
	"sync/atomic"
	"time"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/authz"
	"github.com/ericbyz/pagent/internal/automation"
	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/jobs"
	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/modelcfg"
	"github.com/ericbyz/pagent/internal/nasfs"
	"github.com/ericbyz/pagent/internal/policy"
	"github.com/ericbyz/pagent/internal/search"
)

type Tenant struct {
	name string
	log  *slog.Logger
	cfg  config.Config
	dir  string // dataDir/users/<name>
	srv  *Server // global side (media submit, health)

	skillsMu sync.Mutex // serialize changes to the skill layer with prompt submission
	manager   *agent.Manager
	modelPath string // global chat-provider config (admin-managed)
	nas       *nasfs.Service
	ix        *search.Indexer
	jobStore  *jobs.Store
	auto      *automation.Store
	grants    *authz.Grants
	policy    atomic.Pointer[policy.Engine]
	libraryPath string
	sessionPath string
	chatCookie atomic.Pointer[string] // verified TOS chat session, in memory only

	// chat event plumbing (one hub per tenant; P1-9 semantics unchanged)
	evMu       sync.Mutex
	evClients  map[chan loggedEvent]struct{}
	eventLog   []loggedEvent
	eventBytes int
	eventSeq   int64
	tapSession *agent.Session

	uiMu      sync.Mutex
	uiPending map[string]uiPending

	stopCh <-chan struct{} // shared with Server (shutdown aborts SSE)
	schedCancel context.CancelFunc
	wg         sync.WaitGroup // background goroutines holding tenant handles

	lastUsed atomic.Int64
}

// TenantDir is where a user's isolated state lives.
func TenantDir(dataDir, name string) string {
	return filepath.Join(dataDir, "users", authz.SanitizeName(name))
}

// newTenant builds the runtime for one user. The fence mirrors the global
// one plus the user's own library selection; M3 narrows it further to the
// shares the user can actually see on the NAS. importEmbed (optional)
// pulls the admin's embedding config into the user's index so search
// works out of the box.
func newTenant(cfg config.Config, name string, logger *slog.Logger, importEmbed func(context.Context, string) error) *Tenant {
	dir := TenantDir(cfg.DataDir, name)
	t := &Tenant{
		name:        name,
		log:         logger,
		cfg:         cfg,
		dir:         dir,
		evClients:   map[chan loggedEvent]struct{}{},
		uiPending:   map[string]uiPending{},
		libraryPath: filepath.Join(dir, "library.json"),
		sessionPath: filepath.Join(dir, "tos.session.json"),
	}
	t.lastUsed.Store(time.Now().UnixNano())

	// derived dirs: workspace, pi-home (settings+models.json), sessions,
	// installed skills — all per user. t.cfg BECOMES the per-user config so
	// every consumer (PutModels render, automation runner, handlers) sees
	// the right paths — a partial local copy leaked the global AgentDir and
	// left tenant children without models.json.
	userCfg := cfg
	userCfg.WorkDir = filepath.Join(dir, "workspace")
	userCfg.AgentDir = filepath.Join(dir, "pi-home")
	userCfg.SessionsDir = filepath.Join(dir, "sessions")
	userCfg.InstalledSkillsDir = filepath.Join(dir, "skills")
	for _, d := range []string{userCfg.WorkDir, userCfg.AgentDir, userCfg.SessionsDir, userCfg.InstalledSkillsDir} {
		_ = os.MkdirAll(d, 0o755)
	}
	t.cfg = userCfg

	hostURL := cfg.HostURL()
	t.modelPath = cfg.ModelPath
	t.manager = agent.NewManager(name, cfg.PiBinary, cfg.BridgePath, userCfg.SessionsDir,
		userCfg.WorkDir, userCfg.AgentDir, hostURL, "", cfg.DataDir, cfg.ModelPath, logger)

	// fence: global roots (ro) + the user's library selection (ro) + the
	// two skill layers (ro) + the user's workspace (rw)
	libRoots, err := library.Load(t.libraryPath)
	if err != nil {
		logger.Warn("tenant: library roots unreadable", "user", name, "err", err)
		libRoots = library.Roots{}
	}
	fenceRoots := nasRoots(cfg.FSRoots)
	for _, p := range libRoots.Paths {
		fenceRoots = append(fenceRoots, nasfs.Root{Path: p, Mode: "ro"})
	}
	fenceRoots = append(fenceRoots,
		nasfs.Root{Path: cfg.BuiltinSkillsDir, Mode: "ro"},
		nasfs.Root{Path: cfg.InstalledSkillsDir, Mode: "ro"},
		nasfs.Root{Path: userCfg.InstalledSkillsDir, Mode: "ro"})
	t.nas = nasfs.NewService(userCfg.WorkDir, fenceRoots)

	// per-user index + job history (legacy tables on the user's db; the
	// global db keeps registry/spaces/media — admin-managed)
	t.ix = search.New(filepath.Join(dir, "search.db"),
		filepath.Join(dir, "embed.cfg.json"), t.libraryPath, logger)
	if js, err := jobs.Open(filepath.Join(dir, "search.db")); err == nil {
		t.jobStore = js
	}
	// the tenant db carries its own V2 job tables (ai_jobs/ai_job_items);
	// without the migrate, job handlers 500 with "no such table"
	if err := db.Migrate(filepath.Join(dir, "search.db")); err != nil {
		t.log.Warn("tenant: job schema migrate failed", "user", name, "err", err)
	}
	t.ix.SetJobStore(t.jobStore)
	t.ix.SetSessionPath(t.sessionPath)

	t.auto = automation.NewStore(filepath.Join(dir, "automations.json"))
	t.grants = authz.NewGrants()

	// per-user policy engine: global preset as the seed, the user's own
	// override file on top (their agent, their confirmation policy)
	preset := cfg.PolicyPreset
	var allow, deny []string
	var rules []policy.Rule
	if data, err := os.ReadFile(filepath.Join(dir, "policy.override.json")); err == nil {
		var ov struct {
			PolicyPreset string        `json:"policy_preset"`
			PolicyAllow  []string      `json:"policy_allow"`
			PolicyDeny   []string      `json:"policy_deny"`
			PolicyRules  []policy.Rule `json:"policy_rules"`
		}
		if json.Unmarshal(data, &ov) == nil && ov.PolicyPreset != "" {
			preset = ov.PolicyPreset
			allow, deny, rules = ov.PolicyAllow, ov.PolicyDeny, ov.PolicyRules
		}
	}
	if allow == nil {
		allow, deny = cfg.PolicyAllow, cfg.PolicyDeny
	}
	t.policy.Store(policy.NewV2(policy.Preset(preset), allow, deny, rules, t.grants))

	// pi settings.json (skill layers + built-in tools off, SEC-4) per user
	EnsurePiSkillsSettings(userCfg.AgentDir, cfg.BuiltinSkillsDir, userCfg.InstalledSkillsDir)
	// render the current provider list so a freshly built tenant can chat
	// immediately (handlePutModels keeps existing tenants in sync)
	if model, err := modelcfg.Load(cfg.ModelPath); err == nil {
		t.manager.SetDefaultModel(model.DefaultModelID())
		if _, err := modelcfg.WritePiModels(userCfg.AgentDir, model); err != nil {
			logger.Warn("tenant: pi models.json not written", "user", name, "err", err)
		}
	}

	if importEmbed != nil {
		// best-effort: import the admin's embedding config so the user's
		// search works out of the box
		if err := importEmbed(context.Background(), filepath.Join(dir, "embed.cfg.json")); err != nil {
			logger.Warn("tenant: embedding config import skipped", "user", name, "err", err)
		}
	}
	return t
}

// Touch records activity for the tenant idle reaper.
func (t *Tenant) Touch() { t.lastUsed.Store(time.Now().UnixNano()) }

// Close releases the tenant's handles (job store / index db). It waits for
// background goroutines first — on Windows an open sqlite handle blocks
// deletion. Idempotent.
func (t *Tenant) Close() {
	if t.schedCancel != nil {
		t.schedCancel()
	}
	if t.ix != nil {
		t.ix.Stop()
	}
	t.wg.Wait()
	if t.jobStore != nil {
		_ = t.jobStore.Close()
		t.jobStore = nil
	}
	// modernc sqlite releases the file asynchronously on Windows; give the
	// driver a beat so test TempDir cleanup does not race (no-op on Linux).
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
}

// TenantStore is the lazily-built registry of user runtimes.
type TenantStore struct {
	mu      sync.Mutex
	tenants map[string]*Tenant
}

func NewTenantStore() *TenantStore {
	return &TenantStore{tenants: map[string]*Tenant{}}
}

// Get returns the tenant for a user, building it on first use. Nil name
// (bridge calls without an owner) yields nil.
func (ts *TenantStore) Get(cfg config.Config, name string, logger *slog.Logger,
	start func(*Tenant), importEmbed func(context.Context, string) error) *Tenant {
	if name == "" {
		return nil
	}
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if t, ok := ts.tenants[name]; ok {
		t.Touch()
		return t
	}
	t := newTenant(cfg, name, logger, importEmbed)
	ts.tenants[name] = t
	if start != nil {
		start(t) // per-tenant scheduler + idle reaper wiring
	}
	return t
}

// Lookup returns an existing tenant without building one.
func (ts *TenantStore) Lookup(name string) *Tenant {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.tenants[name]
}

// Each iterates live tenants (idle reaper sweep, shutdown).
func (ts *TenantStore) Each(fn func(*Tenant)) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	for _, t := range ts.tenants {
		fn(t)
	}
}
