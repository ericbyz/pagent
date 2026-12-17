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
	"github.com/ericbyz/pagent/internal/automation"
	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/library"
	"github.com/ericbyz/pagent/internal/modelcfg"
	"github.com/ericbyz/pagent/internal/nasfs"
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

	// a runtime policy override (written by Settings) wins over config.json
	if data, err := os.ReadFile(filepath.Join(cfg.DataDir, "policy.override.json")); err == nil {
		var ov struct {
			PolicyPreset string   `json:"policy_preset"`
			PolicyAllow  []string `json:"policy_allow"`
			PolicyDeny   []string `json:"policy_deny"`
		}
		if json.Unmarshal(data, &ov) == nil && ov.PolicyPreset != "" {
			cfg.PolicyPreset = ov.PolicyPreset
			cfg.PolicyAllow = ov.PolicyAllow
			cfg.PolicyDeny = ov.PolicyDeny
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

	// semantic search over the folders selected on the library page
	ix := search.New(filepath.Join(cfg.DataDir, "search.db"),
		filepath.Join(cfg.DataDir, "embed.cfg.json"),
		filepath.Join(cfg.DataDir, "library.json"), logger)
	ix.SetSessionPath(filepath.Join(cfg.DataDir, "tos.session.json"))
	srv.SetSearch(ix)
	srv.SetLibraryPath(filepath.Join(cfg.DataDir, "library.json"))
	srv.SetSessionPath(filepath.Join(cfg.DataDir, "tos.session.json"))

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
