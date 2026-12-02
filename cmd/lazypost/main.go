// Command lazypost is the single binary: server, migrations and admin CLI.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/db"

	// Embed the IANA timezone database (about 450 KB) so channel timezones and
	// queue slots work in minimal images and hosts without system zoneinfo.
	_ "time/tzdata"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

const usage = `lazypost - self-hosted social media scheduler for AI agents

Usage:
  lazypost serve                       run the web UI, REST API, MCP server and scheduler
  lazypost migrate                     apply database migrations and exit
  lazypost admin set-password          set the admin password (reads LAZYPOST_ADMIN_PASSWORD or prompts)
  lazypost token create <name>         create an API token (shown once)
  lazypost token list                  list API tokens
  lazypost token revoke <id>           revoke an API token
  lazypost healthcheck                 probe /healthz (used by the Docker HEALTHCHECK)
  lazypost version                     print the version
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// run is the testable entrypoint.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usage)
		return errors.New("missing command")
	}
	switch args[0] {
	case "version", "--version", "-v":
		_, _ = fmt.Fprintln(stdout, "lazypost", version)
		return nil
	case "help", "--help", "-h":
		_, _ = fmt.Fprint(stdout, usage)
		return nil
	case "migrate":
		return runMigrate(ctx, getenv, stdout)
	case "serve":
		return runServe(ctx, getenv)
	case "healthcheck":
		return runHealthcheck(ctx, getenv, stdout)
	case "token":
		return runToken(ctx, args[1:], getenv, stdout)
	case "admin":
		return runAdmin(ctx, args[1:], getenv, os.Stdin, stdout, stderr)
	default:
		_, _ = fmt.Fprint(stderr, usage)
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func runMigrate(ctx context.Context, getenv func(string) string, stdout io.Writer) error {
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	d, err := db.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	n, err := db.Migrate(ctx, d)
	if err != nil {
		return err
	}
	v, err := db.SchemaVersion(ctx, d)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(stdout, "applied %d migration(s); schema version %d\n", n, v)
	return nil
}
