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
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ericbyz/pagent/internal/ai"
	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/db"
	"github.com/ericbyz/pagent/internal/embedcfg"
	"github.com/ericbyz/pagent/internal/jobs"
	"github.com/ericbyz/pagent/internal/media"
	modelreg "github.com/ericbyz/pagent/internal/model"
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

	// A runtime policy override (written by Settings) wins over config.json;
	// policy-v2 parameter rules ride along in the same file. This seeds
	// NEW tenants; each tenant keeps its own override on top.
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

	// Per-user runtimes (authz Phase C) are built lazily by the server;
	// what remains here is the GLOBAL side: model registry, index spaces,
	// media store and its scheduler — all admin-managed.
	srv := server.New(cfg, logger, web.Dist())
	srv.SetPolicyRules(policyRules)

	// V2 global tables (docs/architecture-v2.md §3-§6) on the global db:
	// registry, spaces, media, and the media scheduler's job store.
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

	jobStore, err := jobs.Open(searchDB)
	if err != nil {
		return fmt.Errorf("job store: %w", err)
	}
	defer jobStore.Close()
	srv.SetJobs(jobStore)

	// Fresh installations have no legacy tables until the first Open.
	// RegisterLegacySpaces and coverage checks need them at startup.
	st, err := search.Open(searchDB)
	if err != nil {
		return fmt.Errorf("global index schema: %w", err)
	}
	st.Close()
	spaceStore, err := search.OpenSpaces(searchDB)
	if err != nil {
		return fmt.Errorf("index spaces: %w", err)
	}
	defer spaceStore.Close()
	global := search.New(searchDB, filepath.Join(cfg.DataDir, "embed.cfg.json"),
		filepath.Join(cfg.DataDir, "library.json"), logger)
	global.SetSpaces(spaceStore)
	srv.SetSearch(global)
	defer global.Stop()
	pins := map[string]*modelreg.Manifest{}
	for _, pin := range ai.PinnedLocalEmbedders() {
		pins[pin.ModelID] = pin
	}
	if err := spaceStore.RegisterLegacySpaces(
		modelreg.LegacyEndpointHash(embedCfg.BaseURL, embedCfg.Model),
		embedCfg.Model, pins); err != nil {
		logger.Warn("legacy space registration skipped", "err", err)
	}

	mediaStore, err := media.Open(searchDB)
	if err != nil {
		return fmt.Errorf("media store: %w", err)
	}
	defer mediaStore.Close()
	// media model files may live in the worker root (/opt/pagent-media,
	// root-owned) or the service-writable data tree; the worker subprocess
	// gets the same fallback via PAGENT_MEDIA_MODELS (see media.Resolve)
	media.SetModelsDir(filepath.Join(cfg.DataDir, "media"))
	analyzer := &media.Analyzer{Store: mediaStore, StageDir: cfg.WorkDir, Logger: logger}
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

	// The TOS unit omits Restart= on purpose (the platform owns the service
	// lifecycle), so stop cleanly on the first signal.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go sched.Run(ctx)
	return serveSockets(ctx, srv, cfg, logger)
}

// serveSockets runs the two listeners (authz Phase C / platform .sock mode):
//
//   - /var/api/pagent.sock — the user surface, proxied by the platform
//     nginx (portal /pagent/ + API /v2/proxy/pagent/). The platform
//     validates the session cookie before proxying, and the handler
//     re-checks it (defense in depth).
//   - 127.0.0.1:<port> — loopback only, exclusively the pi bridge's
//     callback endpoints; the LAN gets nothing here (404 guard).
func serveSockets(ctx context.Context, srv *server.Server, cfg config.Config, logger *slog.Logger) error {
	// Legacy TCP mode: boxes registered with the platform by port (pre-sock
	// installs, PrivateTmp units, direct LAN access) keep serving the full
	// app on TCP; no socket is created. Current packaging never sets this.
	if strings.EqualFold(os.Getenv("PAGENT_SOCK"), "off") {
		tcpAddr := fmt.Sprintf(":%d", cfg.Port)
		tcp, err := net.Listen("tcp", tcpAddr)
		if err != nil {
			return fmt.Errorf("listen %s: %w", tcpAddr, err)
		}
		full := &http.Server{
			Handler:           srv.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       120 * time.Second, // keep-alive idle, SSE writes exempt
		}
		logger.Info("listening (legacy tcp mode)", "addr", tcpAddr)
		errCh := make(chan error, 1)
		go func() { errCh <- full.Serve(tcp) }()
		select {
		case err := <-errCh:
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			_ = full.Close()
			return err
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = full.Shutdown(shutdownCtx)
			return nil
		}
	}
	sockPath := "/var/api/pagent.sock"
	if v := os.Getenv("PAGENT_SOCK"); v != "" {
		sockPath = v
	}
	if dir := filepath.Dir(sockPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	// stale socket from a hard kill would make Listen fail
	if fi, err := os.Stat(sockPath); err == nil && fi.Mode()&os.ModeSocket != 0 {
		_ = os.Remove(sockPath)
	}
	sock, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen %s: %w", sockPath, err)
	}
	// the platform nginx user must connect: world-writable socket is how
	// the probe verified proxy access (mode 0666, guide §8.7.1 asks 0660
	// + group access; TOS ships no group mapping we can rely on)
	if err := os.Chmod(sockPath, 0o666); err != nil {
		logger.Warn("socket chmod failed", "path", sockPath, "err", err)
	}
	tcpAddr := fmt.Sprintf("127.0.0.1:%d", cfg.Port)
	tcp, err := net.Listen("tcp", tcpAddr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", tcpAddr, err)
	}

	sockSrv := &http.Server{
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second, // keep-alive idle, SSE writes exempt
	}
	tcpSrv := &http.Server{
		Handler:           srv.BridgeHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	logger.Info("listening", "socket", sockPath, "bridge", tcpAddr)

	errCh := make(chan error, 2)
	go func() { errCh <- sockSrv.Serve(sock) }()
	go func() { errCh <- tcpSrv.Serve(tcp) }()

	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		// one listener died (port taken): tear the other down too, the
		// service is useless half-armed
		_ = sockSrv.Close()
		_ = tcpSrv.Close()
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sockSrv.Shutdown(shutdownCtx)
		_ = tcpSrv.Shutdown(shutdownCtx)
		_ = os.Remove(sockPath) // postrm also cleans; be tidy on SIGTERM
		return nil
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  pagent serve [--config <file>]   start the host (default command)
  pagent version                   print the version
`)
}
