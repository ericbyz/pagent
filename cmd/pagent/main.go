// Command pagent is the host process of the pagent NAS assistant.
//
// The host serves the web UI and the HTTP API, enforces the tool policy,
// manages skills and drives pi (https://github.com/earendil-works/pi) as an
// RPC child process. At this stage only the HTTP server and the embedded
// web UI are wired up; the target design is described in docs/architecture.md.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/ai"
	"github.com/ericbyz/pagent/internal/automation"
	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/db"
	"github.com/ericbyz/pagent/internal/embedcfg"
	"github.com/ericbyz/pagent/internal/jobs"
	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/media"
	modelreg "github.com/ericbyz/pagent/internal/model"
	"github.com/ericbyz/pagent/internal/modelcfg"
	"github.com/ericbyz/pagent/internal/nasfs"
	"github.com/ericbyz/pagent/internal/policy"
	"github.com/ericbyz/pagent/internal/search"
	"github.com/ericbyz/pagent/internal/server"
	"github.com/ericbyz/pagent/internal/version"
	"github.com/ericbyz/pagent/web"
)

// nasRoots converts config entries to fence roots.
func nasRoots(in []config.FSRoot) []nasfs.Root {
	out := make([]nasfs.Root, 0, len(in))
	for _, r := range in {
		out = append(out, nasfs.Root{Path: r.Path, Mode: r.Mode})
	}
	return out
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "pagent:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return serve(nil)
	}
	switch args[0] {
	case "serve":
		return serve(args[1:])
	case "version":
		fmt.Println(version.String())
		return nil
	case "help", "-h", "--help":
		usage(os.Stdout)
		return nil
	default:
		usage(os.Stderr)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func serve(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	cfgPath := fs.String("config", config.DefaultPath(), "config file `path` ($PAGENT_CONFIG)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	// self-contained runtime layout: the deb ships the skeleton, but a bare
	// checkout or wiped tree must still boot
	if err := cfg.EnsureDirs(); err != nil {
		return err
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))

	// Render the stored model config as pi's models.json so children pick
	// it up; keep the host's own copy of the settings as source of truth.
	model, err := modelcfg.Load(cfg.ModelPath)
	if err != nil {
		logger.Warn("model config unreadable", "err", err)
	}
	if _, err := modelcfg.WritePiModels(cfg.AgentDir, model); err != nil {
		logger.Warn("pi models.json not written", "err", err)
	}
	// wire pi's settings.json: skill layers + built-in tools off (SEC-4)
	server.EnsurePiSkillsSettings(cfg.AgentDir, cfg.BuiltinSkillsDir, cfg.InstalledSkillsDir)

	// a runtime policy override (written by Settings) wins over config.json;
	// policy-v2 parameter rules ride along in the same file
	policyRules := []policy.Rule{}
	if data, err := os.ReadFile(filepath.Join(cfg.DataDir, "policy.override.json")); err == nil {
		var ov struct {
			PolicyPreset string        `json:"policy_preset"`
			PolicyAllow  []string      `json:"policy_allow"`
			PolicyDeny   []string      `json:"policy_deny"`
			PolicyRules  []policy.Rule `json:"policy_rules"`
		}
		if json.Unmarshal(data, &ov) == nil && ov.PolicyPreset != "" {
			cfg.PolicyPreset = ov.PolicyPreset
			cfg.PolicyAllow = ov.PolicyAllow
			cfg.PolicyDeny = ov.PolicyDeny
			policyRules = ov.PolicyRules
		}
	}

	hostURL := cfg.HostURL()
	manager := agent.NewManager(cfg.PiBinary, cfg.BridgePath, cfg.SessionsDir, cfg.WorkDir, cfg.AgentDir,
		hostURL, model.DefaultModelID(), cfg.DataDir, cfg.ModelPath, logger)
	// the agent's fence covers the config roots plus the library selection
	// (read-only), so file tools can reach everything the user picked
	libRoots, err := library.Load(filepath.Join(cfg.DataDir, "library.json"))
	if err != nil {
		logger.Warn("library roots unreadable", "err", err)
	}
	fenceRoots := nasRoots(cfg.FSRoots)
	for _, p := range libRoots.Paths {
		fenceRoots = append(fenceRoots, nasfs.Root{Path: p, Mode: "ro"})
	}
	// the agent reads skill instructions through the fence (built-in tools
	// are off; SEC-4), so both skill layers must be inside, read-only
	fenceRoots = append(fenceRoots,
		nasfs.Root{Path: cfg.BuiltinSkillsDir, Mode: "ro"},
		nasfs.Root{Path: cfg.InstalledSkillsDir, Mode: "ro"})
	nas := nasfs.NewService(cfg.WorkDir, fenceRoots)
	srv := server.New(cfg, logger, web.Dist(), manager, nas)
	srv.SetPolicyRules(policyRules)

	// semantic search over the folders selected on the library page
	ix := search.New(filepath.Join(cfg.DataDir, "search.db"),
		filepath.Join(cfg.DataDir, "embed.cfg.json"),
		filepath.Join(cfg.DataDir, "library.json"), logger)
	ix.SetSessionPath(filepath.Join(cfg.DataDir, "tos.session.json"))
	srv.SetSearch(ix)
	srv.SetLibraryPath(filepath.Join(cfg.DataDir, "library.json"))
	srv.SetSessionPath(filepath.Join(cfg.DataDir, "tos.session.json"))

	// V2 model registry (docs/architecture-v2.md §3): migrate the schema,
	// import the current embedding settings and expose /api/ai/*. The old
	// search path keeps working untouched — the registry is additive.
	searchDB := filepath.Join(cfg.DataDir, "search.db")
	if err := db.Migrate(searchDB); err != nil {
		return fmt.Errorf("schema migrate: %w", err)
	}
	reg, err := modelreg.Open(searchDB)
	if err != nil {
		return fmt.Errorf("model registry: %w", err)
	}
	defer reg.Close()
	aiMgr := ai.NewManager(reg)
	embedCfg, _ := embedcfg.Load(filepath.Join(cfg.DataDir, "embed.cfg.json"))
	aiMgr.SetInstalledProbe(server.LocalEmbedProbe(embedCfg.BaseURL))
	if err := aiMgr.SyncEmbeddingConfig(context.Background(), embedCfg); err != nil {
		logger.Warn("ai: embedding config import skipped", "err", err)
	}
	srv.SetAI(aiMgr)

	// V2 job scheduler persistence (docs/architecture-v2.md §4): the
	// indexer records runs in ai_jobs, so restarts resume interrupted
	// scans and history is queryable via /api/jobs.
	jobStore, err := jobs.Open(searchDB)
	if err != nil {
		return fmt.Errorf("job store: %w", err)
	}
	defer jobStore.Close()
	ix.SetJobStore(jobStore)
	srv.SetJobs(jobStore)

	// V2 index spaces (docs/architecture-v2.md §6): register pre-V2
	// fingerprint groups as legacy spaces (verified only for locally
	// pinned ONNX models) and bind one when nothing is bound yet — the
	// served behavior stays byte-identical until a new space activates.
	spaceStore, err := search.OpenSpaces(searchDB)
	if err != nil {
		return fmt.Errorf("index spaces: %w", err)
	}
	defer spaceStore.Close()
	ix.SetSpaces(spaceStore)
	pins := map[string]*modelreg.Manifest{}
	for _, pin := range ai.PinnedLocalEmbedders() {
		pins[pin.ModelID] = pin
	}
	if err := spaceStore.RegisterLegacySpaces(
		modelreg.LegacyEndpointHash(embedCfg.BaseURL, embedCfg.Model),
		embedCfg.Model, pins); err != nil {
		logger.Warn("legacy space registration skipped", "err", err)
	}

	// V2 media manager (docs/architecture-v2.md §5): structured worker
	// results land in media_assets/annotations/tags; uploads enqueue
	// media.analyze jobs; the generic scheduler runs them (reindex stays
	// indexer-driven via the claim whitelist).
	mediaStore, err := media.Open(searchDB)
	if err != nil {
		return fmt.Errorf("media store: %w", err)
	}
	defer mediaStore.Close()
	analyzer := &media.Analyzer{Store: mediaStore, StageDir: cfg.WorkDir, Logger: logger}
	ix.SetMediaSink(func(path, kind string, size, mtime int64, res media.Result) {
		if err := mediaStore.Record(path, kind, size, mtime, res, media.Fingerprints()); err != nil {
			logger.Warn("media: annotation record", "path", path, "err", err)
		}
	})
	srv.SetMedia(mediaStore, func(path, kind, name string, size, mtime int64, lowCPU bool) (string, error) {
		return media.SubmitAnalyze(jobStore, path, kind, name, size, mtime, lowCPU)
	})
	sched := jobs.NewScheduler(jobStore, jobs.ExecutorFunc(func(ctx context.Context, j jobs.Job, js *jobs.Store) error {
		if j.Type == media.AnalyzeJobType {
			return analyzer.Execute(ctx, j, js)
		}
		return fmt.Errorf("jobs: no executor for %s", j.Type)
	}), logger)
	sched.ClaimTypes = []string{media.AnalyzeJobType} // reindex stays indexer-driven
	defer func() { /* scheduler exits with the process context below */ }()

	// scheduled agent prompts (Settings → 自动化): run due tasks on start
	// and every minute afterwards.
	autoStore := automation.NewStore(filepath.Join(cfg.DataDir, "automations.json"))
	runner := func(ctx context.Context, prompt string) (string, error) {
		// re-read the config so a task spawned later uses the current default
		cur, err := modelcfg.Load(cfg.ModelPath)
		if err != nil {
			return "", err
		}
		// NoSession: a scheduled prompt must not drop a JSONL into the
		// sessions directory every run. NonInteractive: a scheduled run has
		// nobody to confirm with, so confirm-gated tools are denied (SEC-8).
		sess, err := agent.Spawn(agent.SpawnOptions{
			PiPath: cfg.PiBinary, BridgePath: cfg.BridgePath, SessionsDir: cfg.SessionsDir,
			WorkDir: cfg.WorkDir, HostURL: hostURL, AgentDir: cfg.AgentDir,
			Model: cur.DefaultModelID(), NoSession: true, DataDir: cfg.DataDir,
			Interactive: false, ModelEnvs: modelcfg.EnvVars(cur),
		}, logger)
		if err != nil {
			return "", err
		}
		defer sess.Close()
		return sess.PromptAndWait(ctx, prompt, 5*time.Minute)
	}

	// The TOS unit omits Restart= on purpose (the platform owns the service
	// lifecycle), so stop cleanly on the first signal.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer ix.Stop() // Indexing requires an explicit folder selection and start.
	// resume reindex runs interrupted by the previous shutdown (V2 M03)
	go ix.ResumeInterrupted()
	go sched.Run(ctx)
	manager.StartIdleReaper(ctx)
	automation.NewScheduler(autoStore, runner).Start(ctx)
	return srv.Run(ctx)
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  pagent serve [--config <file>]   start the host (default command)
  pagent version                   print the version
`)
}
