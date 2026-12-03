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

	"github.com/ericbyz/pagent/internal/agent"
	"github.com/ericbyz/pagent/internal/automation"
	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/modelcfg"
	"github.com/ericbyz/pagent/internal/nasfs"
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
	// point pi at the builtin skill layer (installed layer = agentDir/skills)
	server.EnsurePiSkillsSettings(cfg.AgentDir, cfg.BuiltinSkillsDir)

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

	manager := agent.NewManager(cfg.PiBinary, cfg.BridgePath, cfg.SessionsDir, cfg.WorkDir, cfg.AgentDir,
		fmt.Sprintf("http://127.0.0.1:%d", cfg.Port), logger)
	nas := nasfs.NewService(cfg.WorkDir, nasRoots(cfg.FSRoots))
	srv := server.New(cfg, logger, web.Dist(), manager, nas)

	// scheduled agent prompts (Settings → 自动化): run due tasks on start
	// and every minute afterwards.
	autoStore := automation.NewStore(filepath.Join(cfg.DataDir, "automations.json"))
	runner := func(ctx context.Context, prompt string) (string, error) {
		sess, err := agent.Spawn(cfg.PiBinary, cfg.BridgePath, cfg.SessionsDir, cfg.WorkDir,
			fmt.Sprintf("http://127.0.0.1:%d", cfg.Port), cfg.AgentDir, logger)
		if err != nil {
			return "", err
		}
		defer sess.Close()
		if err := sess.Prompt(ctx, prompt); err != nil {
			return "", err
		}
		return sess.LastAssistantText(ctx)
	}

	// The TOS unit omits Restart= on purpose (the platform owns the service
	// lifecycle), so stop cleanly on the first signal.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	automation.NewScheduler(autoStore, runner).Start(ctx)
	return srv.Run(ctx)
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  pagent serve [--config <file>]   start the host (default command)
  pagent version                   print the version
`)
}
