// Command pagent is the host process of the pagent NAS assistant.
//
// The host serves the web UI and the HTTP API, enforces the tool policy,
// manages skills and drives pi (https://github.com/earendil-works/pi) as an
// RPC child process. At this stage only the HTTP server and the embedded
// web UI are wired up; the target design is described in docs/architecture.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/ericbyz/pagent/internal/config"
	"github.com/ericbyz/pagent/internal/server"
	"github.com/ericbyz/pagent/internal/version"
	"github.com/ericbyz/pagent/web"
)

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
	srv := server.New(cfg, logger, web.Dist())

	// The TOS unit omits Restart= on purpose (the platform owns the service
	// lifecycle), so stop cleanly on the first signal.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return srv.Run(ctx)
}

func usage(w io.Writer) {
	fmt.Fprint(w, `Usage:
  pagent serve [--config <file>]   start the host (default command)
  pagent version                   print the version
`)
}
