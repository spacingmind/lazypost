package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestVersionAndUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if err := run(context.Background(), []string{"version"}, func(string) string { return "" }, &out, &errb); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "lazypost") {
		t.Fatalf("unexpected output %q", out.String())
	}
	if err := run(context.Background(), []string{"bogus"}, func(string) string { return "" }, &out, &errb); err == nil {
		t.Fatal("unknown command must fail")
	}
	if err := run(context.Background(), nil, func(string) string { return "" }, &out, &errb); err == nil {
		t.Fatal("missing command must fail")
	}
}

func TestMigrateCommand(t *testing.T) {
	dir := t.TempDir()
	env := func(k string) string {
		if k == "LAZYPOST_DB_PATH" {
			return filepath.Join(dir, "x.db")
		}
		return ""
	}
	var out, errb bytes.Buffer
	for i := 0; i < 2; i++ { // second run must be a no-op
		out.Reset()
		if err := run(context.Background(), []string{"migrate"}, env, &out, &errb); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(out.String(), "applied 0 migration(s)") {
		t.Fatalf("second migrate should apply nothing: %q", out.String())
	}
}

func tokenEnv(t *testing.T) func(string) string {
	t.Helper()
	dir := t.TempDir()
	return func(k string) string {
		switch k {
		case "LAZYPOST_DB_PATH":
			return filepath.Join(dir, "x.db")
		case "LAZYPOST_MASTER_KEY":
			return "BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc=" // 32 x 0x07
		}
		return ""
	}
}

func TestTokenCLICreateShowsOnce(t *testing.T) {
	env := tokenEnv(t)
	var out, errb bytes.Buffer
	if err := run(context.Background(), []string{"token", "create", "my", "agent"}, env, &out, &errb); err != nil {
		t.Fatal(err)
	}
	plaintext := ""
	for _, f := range strings.Fields(out.String()) {
		if strings.HasPrefix(f, "lzp_") {
			plaintext = f
		}
	}
	if plaintext == "" || !strings.Contains(out.String(), "shown only once") {
		t.Fatalf("create output: %q", out.String())
	}
	out.Reset()
	if err := run(context.Background(), []string{"token", "list"}, env, &out, &errb); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), plaintext) || !strings.Contains(out.String(), "my agent") || !strings.Contains(out.String(), "active") {
		t.Fatalf("list must show the name but never the token: %q", out.String())
	}
	out.Reset()
	if err := run(context.Background(), []string{"token", "revoke", "1"}, env, &out, &errb); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run(context.Background(), []string{"token", "list"}, env, &out, &errb); err != nil || !strings.Contains(out.String(), "revoked") {
		t.Fatalf("after revoke: %q %v", out.String(), err)
	}
	if err := run(context.Background(), []string{"token", "bogus"}, env, &out, &errb); err == nil {
		t.Fatal("unknown subcommand must fail")
	}
}

func TestTokenCLIRequiresMasterKey(t *testing.T) {
	var out, errb bytes.Buffer
	err := run(context.Background(), []string{"token", "list"}, func(k string) string {
		if k == "LAZYPOST_DB_PATH" {
			return filepath.Join(t.TempDir(), "x.db")
		}
		return ""
	}, &out, &errb)
	if err == nil || !strings.Contains(err.Error(), "LAZYPOST_MASTER_KEY") {
		t.Fatalf("got %v", err)
	}
}

func TestHealthcheckCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	var out, errb bytes.Buffer
	env := func(k string) string {
		if k == "LAZYPOST_LISTEN" {
			return ":" + port
		}
		return ""
	}
	if err := run(context.Background(), []string{"healthcheck"}, env, &out, &errb); err != nil {
		t.Fatalf("healthy server: %v", err)
	}
	srv.Close()
	if err := run(context.Background(), []string{"healthcheck"}, env, &out, &errb); err == nil {
		t.Fatal("a dead server must fail the healthcheck")
	}
}
