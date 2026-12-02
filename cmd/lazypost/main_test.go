package main

import (
	"bytes"
	"context"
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
