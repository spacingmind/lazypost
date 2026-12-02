package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/app"
	"github.com/spacingmind/lazypost/internal/config"
)

// runServe starts the server and blocks until ctx is canceled.
func runServe(ctx context.Context, getenv func(string) string) error {
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	a, err := app.New(ctx, cfg, app.Options{Version: version})
	if err != nil {
		return err
	}
	defer func() { _ = a.Close() }()
	return a.Run(ctx)
}

// runHealthcheck probes the local /healthz endpoint; it is the Docker
// HEALTHCHECK command (the final image has no shell or curl).
func runHealthcheck(ctx context.Context, getenv func(string) string, stdout io.Writer) error {
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	host, port, err := net.SplitHostPort(cfg.Listen)
	if err != nil {
		return fmt.Errorf("LAZYPOST_LISTEN %q: %w", cfg.Listen, err)
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/healthz", nil)
	if err != nil {
		return err
	}
	// Never go through HTTP(S)_PROXY from the environment: this probes loopback.
	client := &http.Client{Transport: &http.Transport{Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz returned %s", resp.Status)
	}
	_, _ = fmt.Fprintln(stdout, "ok")
	return nil
}

var errUsageToken = errors.New("usage: lazypost token create <name> | list | revoke <id>")

// runToken implements `lazypost token create|list|revoke`.
func runToken(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) error {
	if len(args) == 0 {
		return errUsageToken
	}
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	svc, closeFn, err := app.OpenService(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { _ = closeFn() }()

	switch args[0] {
	case "create":
		name := strings.TrimSpace(strings.Join(args[1:], " "))
		if name == "" {
			return errUsageToken
		}
		tok, plaintext, err := svc.CreateToken(ctx, name)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "Created token %d (%s)\n\n%s\n\nCopy it now: it is shown only once and only its hash is stored.\n", tok.ID, tok.Name, plaintext)
		return nil
	case "list":
		toks, err := svc.ListTokens(ctx)
		if err != nil {
			return err
		}
		if len(toks) == 0 {
			_, _ = fmt.Fprintln(stdout, "no tokens")
			return nil
		}
		for _, t := range toks {
			state := "active"
			if t.RevokedAt != nil {
				state = "revoked"
			}
			last := "never"
			if t.LastUsedAt != nil {
				last = t.LastUsedAt.UTC().Format(time.RFC3339)
			}
			_, _ = fmt.Fprintf(stdout, "%d\t%s\t%s...\t%s\tlast used: %s\n", t.ID, t.Name, t.Prefix, state, last)
		}
		return nil
	case "revoke":
		if len(args) != 2 {
			return errUsageToken
		}
		var id int64
		if _, err := fmt.Sscanf(args[1], "%d", &id); err != nil || id <= 0 {
			return errUsageToken
		}
		if err := svc.RevokeToken(ctx, id); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "Revoked token %d\n", id)
		return nil
	default:
		return errUsageToken
	}
}
