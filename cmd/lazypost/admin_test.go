package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/web/auth"
)

const cliPassword = "a-strong-cli-password"

func adminEnv(dbPath, password string) func(string) string {
	return func(k string) string {
		switch k {
		case "LAZYPOST_DB_PATH":
			return dbPath
		case "LAZYPOST_ADMIN_PASSWORD":
			return password
		}
		return ""
	}
}

func TestAdminSetPasswordCommand(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "admin.db")
	var out, errb bytes.Buffer
	if err := run(ctx, []string{"admin", "set-password"}, adminEnv(dbPath, cliPassword), &out, &errb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "admin password set") {
		t.Fatalf("unexpected output %q / %q", out.String(), errb.String())
	}
	if strings.Contains(out.String()+errb.String(), cliPassword) {
		t.Fatal("the command must never print the password")
	}

	d, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	svc := auth.New(d, &config.Config{BaseURL: "http://localhost:8080"}, auth.Options{
		HashParams: auth.HashParams{MemoryKiB: 32, Time: 1, Threads: 1, KeyLen: 32},
	})
	has, err := svc.HasPassword(ctx)
	if err != nil || !has {
		t.Fatalf("password not stored: has=%v err=%v", has, err)
	}
	if _, _, err := svc.Login(ctx, "admin", cliPassword); err != nil {
		t.Fatalf("CLI password must work: %v", err)
	}
	if _, _, err := svc.Login(ctx, "admin", "a-different-password"); err == nil {
		t.Fatal("a wrong password must not log in")
	}

	// Re-running with a different env value replaces the password.
	if err := run(ctx, []string{"admin", "set-password"}, adminEnv(dbPath, "another-strong-password"), &out, &errb); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Login(ctx, "admin", "another-strong-password"); err != nil {
		t.Fatalf("updated password must work: %v", err)
	}

	// Unknown admin subcommands fail without touching the database.
	if err := run(ctx, []string{"admin", "bogus"}, adminEnv(dbPath, cliPassword), &out, &errb); err == nil {
		t.Fatal("unknown admin subcommand must fail")
	}
}

func TestAdminSetPasswordFromStdin(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "stdin.db")
	var out, errb bytes.Buffer
	input := strings.NewReader(cliPassword + "\n" + cliPassword + "\n")
	if err := runAdmin(ctx, []string{"set-password"}, adminEnv(dbPath, ""), input, &out, &errb); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(errb.String(), cliPassword) {
		t.Fatal("prompt output must not echo the password")
	}

	// Mismatched confirmation is rejected and no password is stored from it.
	otherPath := filepath.Join(t.TempDir(), "mismatch.db")
	mismatch := strings.NewReader(cliPassword + "\n" + "different-long-password" + "\n")
	errb.Reset()
	if err := runAdmin(ctx, []string{"set-password"}, adminEnv(otherPath, ""), mismatch, &out, &errb); err == nil {
		t.Fatal("mismatched passwords must fail")
	}
}
