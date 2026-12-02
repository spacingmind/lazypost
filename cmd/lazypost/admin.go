package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spacingmind/lazypost/internal/config"
	lazypostcrypto "github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/web/auth"
	"golang.org/x/term"
)

const adminUsage = `Usage:
  lazypost admin set-password
`

// runAdmin implements `lazypost admin ...`. The password is taken from
// LAZYPOST_ADMIN_PASSWORD when set, otherwise from a no-echo terminal prompt
// or, when stdin is not a terminal, from two lines on stdin.
func runAdmin(ctx context.Context, args []string, getenv func(string) string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] != "set-password" {
		_, _ = fmt.Fprint(stderr, adminUsage)
		return errors.New("admin: expected 'set-password'")
	}
	cfg, err := config.Load(getenv)
	if err != nil {
		return err
	}
	password := getenv("LAZYPOST_ADMIN_PASSWORD")
	if password == "" {
		password, err = readPassword(stdin, stderr)
		if err != nil {
			return fmt.Errorf("admin: read password: %w", err)
		}
	}
	d, err := db.Open(cfg.DBPath)
	if err != nil {
		return fmt.Errorf("admin: open database: %w", err)
	}
	defer func() { _ = d.Close() }()
	if _, err := db.Migrate(ctx, d); err != nil {
		return fmt.Errorf("admin: migrate: %w", err)
	}
	svc := auth.New(d, cfg, auth.Options{})
	if err := svc.SetPassword(ctx, password); err != nil {
		return fmt.Errorf("admin: set password: %w", err)
	}
	_, _ = fmt.Fprintln(stdout, "admin password set")
	return nil
}

// readPassword never echoes the entered value. x/term is used because the
// standard library has no cross-platform way to disable terminal echo.
func readPassword(stdin io.Reader, stderr io.Writer) (string, error) {
	if f, ok := stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		_, _ = fmt.Fprint(stderr, "New password: ")
		first, err := term.ReadPassword(int(f.Fd()))
		_, _ = fmt.Fprintln(stderr)
		if err != nil {
			return "", err
		}
		_, _ = fmt.Fprint(stderr, "Repeat password: ")
		second, err := term.ReadPassword(int(f.Fd()))
		_, _ = fmt.Fprintln(stderr)
		if err != nil {
			return "", err
		}
		return confirmPassword(string(first), string(second))
	}
	r := bufio.NewReader(stdin)
	_, _ = fmt.Fprint(stderr, "New password: ")
	first, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	_, _ = fmt.Fprint(stderr, "Repeat password: ")
	second, err := r.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	return confirmPassword(strings.TrimRight(first, "\r\n"), strings.TrimRight(second, "\r\n"))
}

func confirmPassword(first, second string) (string, error) {
	if first == "" {
		return "", errors.New("password must not be empty")
	}
	if !lazypostcrypto.Equal(first, second) {
		return "", errors.New("passwords do not match")
	}
	return first, nil
}
