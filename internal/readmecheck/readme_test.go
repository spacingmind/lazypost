// Package readmecheck keeps the README and container manifests in sync with
// the implementation. It runs from the module root discovered by walking up
// from the test's working directory, so it works with `go test ./...`.
package readmecheck

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/webhooks"
)

const (
	snippetStart  = "<!-- webhook-example:start -->"
	snippetEnd    = "<!-- webhook-example:end -->"
	masterKeyLine = "LAZYPOST_MASTER_KEY: ${LAZYPOST_MASTER_KEY:?set LAZYPOST_MASTER_KEY}"
)

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("get working directory: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found walking up from %s", dir)
		}
		dir = parent
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

// readmeSnippet returns the Go code between the webhook-example markers.
func readmeSnippet(readme string) (string, bool) {
	_, snippet, ok := strings.Cut(readme, snippetStart)
	if !ok {
		return "", false
	}
	snippet, _, ok = strings.Cut(snippet, snippetEnd)
	if !ok {
		return "", false
	}
	lines := strings.Split(strings.TrimSpace(snippet), "\n")
	if len(lines) < 3 || !strings.HasPrefix(strings.TrimSpace(lines[0]), "```go") ||
		strings.TrimSpace(lines[len(lines)-1]) != "```" {
		return "", false
	}
	return strings.Join(lines[1:len(lines)-1], "\n") + "\n", true
}

// harness exercises the README's verify function with vectors produced by the
// real implementation (webhooks.Sign), including negative cases.
const harness = `package main

import (
	"testing"
	"time"
)

func TestVerifyMatchesImplementation(t *testing.T) {
	secret := []byte("whsec_test")
	body := []byte(` + "`" + `{"event":"post.published"}` + "`" + `)
	now := time.Unix(1700000000, 0)
	const ts = "1700000000"
	const sig = "%s"

	if err := verify(secret, ts, sig, body, now); err != nil {
		t.Fatalf("valid delivery rejected: %%v", err)
	}
	if err := verify(secret, ts, sig, body, now.Add(4*time.Minute)); err != nil {
		t.Fatalf("delivery inside the tolerance rejected: %%v", err)
	}
	if verify(secret, ts, sig, body, now.Add(6*time.Minute)) == nil {
		t.Fatal("stale timestamp accepted")
	}
	if verify(secret, ts, sig, body, now.Add(-6*time.Minute)) == nil {
		t.Fatal("future timestamp accepted")
	}
	if verify(secret, ts, sig, []byte("{}"), now) == nil {
		t.Fatal("tampered body accepted")
	}
	if verify([]byte("other"), ts, sig, body, now) == nil {
		t.Fatal("wrong secret accepted")
	}
	if verify(secret, "1700000001", sig, body, now) == nil {
		t.Fatal("changed timestamp accepted")
	}
	if verify(secret, ts, sig[len("sha256="):], body, now) == nil {
		t.Fatal("signature without the sha256= prefix accepted")
	}
	if verify(secret, ts, "sha256=zz", body, now) == nil {
		t.Fatal("malformed hex accepted")
	}
}
`

// TestREADMEWebhookExampleMatches compiles the README's verification snippet
// in a throwaway module and runs it against signatures produced by
// webhooks.Sign, and re-derives the documented scheme with crypto/hmac.
func TestREADMEWebhookExampleMatches(t *testing.T) {
	root := moduleRoot(t)
	snippet, ok := readmeSnippet(readFile(t, filepath.Join(root, "README.md")))
	if !ok {
		t.Fatal("README.md: Go block missing between the webhook-example markers")
	}

	secret := []byte("whsec_test")
	body := []byte(`{"event":"post.published"}`)
	ts := time.Unix(1700000000, 0)
	tsHeader := strconv.FormatInt(ts.Unix(), 10)

	// The documented scheme, derived independently of webhooks.Sign.
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(tsHeader + "."))
	_, _ = mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	got := webhooks.Sign(secret, ts.Unix(), body)
	if got != want {
		t.Fatalf("webhooks.Sign = %q, README scheme gives %q", got, want)
	}
	if err := webhooks.Verify(secret, tsHeader, got, body, ts, 5*time.Minute); err != nil {
		t.Fatalf("webhooks.Verify rejected a valid signature: %v", err)
	}

	if testing.Short() {
		t.Skip("skipping the compile-and-run check in -short mode")
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":         "module readmesnippet\n\ngo 1.22\n",
		"verify.go":      snippet,
		"verify_test.go": fmt.Sprintf(harness, got),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.CommandContext(context.Background(), "go", "test", "-count=1", "./...")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=mod", "GOTOOLCHAIN=local")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("README snippet failed to compile or pass its checks: %v\n%s", err, out)
	}
}

func TestREADMEEnvTableCoversConfig(t *testing.T) {
	root := moduleRoot(t)
	config := readFile(t, filepath.Join(root, "internal", "config", "config.go"))
	readme := readFile(t, filepath.Join(root, "README.md"))

	seen := make(map[string]bool)
	for _, name := range regexp.MustCompile(`LAZYPOST_[A-Z0-9_]+`).FindAllString(config, -1) {
		if seen[name] {
			continue
		}
		seen[name] = true
		if !strings.Contains(readme, name) {
			t.Errorf("README.md does not document %s from internal/config/config.go", name)
		}
	}
	if len(seen) == 0 {
		t.Fatal("no LAZYPOST_* variables found in internal/config/config.go")
	}
}

func TestDockerfileHasHealthcheckAndNonRoot(t *testing.T) {
	dockerfile := readFile(t, filepath.Join(moduleRoot(t), "Dockerfile"))
	for _, want := range []string{
		"FROM golang:1.26 AS builder",
		"CGO_ENABLED=0",
		"gcr.io/distroless/static-debian12:nonroot",
		"--chown=65532:65532 /data /data",
		"ENV LAZYPOST_DATA_DIR=/data LAZYPOST_LISTEN=:8080",
		"VOLUME /data",
		"EXPOSE 8080",
		"USER nonroot",
		"HEALTHCHECK",
		`ENTRYPOINT ["/lazypost"]`,
		`CMD ["serve"]`,
	} {
		if !strings.Contains(dockerfile, want) {
			t.Errorf("Dockerfile is missing %q", want)
		}
	}
}

func TestComposeRequiresMasterKey(t *testing.T) {
	compose := readFile(t, filepath.Join(moduleRoot(t), "compose.yaml"))
	if !strings.Contains(compose, masterKeyLine) {
		t.Errorf("compose.yaml is missing %q", masterKeyLine)
	}
	for _, want := range []string{"lazypost-data:/data", "8080:8080", "read_only: true", "restart: unless-stopped"} {
		if !strings.Contains(compose, want) {
			t.Errorf("compose.yaml is missing %q", want)
		}
	}
}

// TestREADMEListsThreads checks that the README and docs/threads-app.md
// describe Threads: the network, its callback, its docs, and the review-gate
// settings, with the facts that must not drift (scopes, limit, reply_control).
func TestREADMEListsThreads(t *testing.T) {
	root := moduleRoot(t)
	readme := readFile(t, filepath.Join(root, "README.md"))

	for _, want := range []string{
		"X, Meta (Facebook Pages, Instagram professional accounts) and Threads",
		"Status: v0.1.1",
		"docs/threads-app.md",
		"${LAZYPOST_BASE_URL}/oauth/threads/callback",
		"${LAZYPOST_BASE_URL}/oauth/meta/callback",
		"${LAZYPOST_BASE_URL}/oauth/x/callback",
		"`review_required_for`",
		"`agent_can_approve`",
		"`none`, `api`, `all`",
		"`approve_post` and `reject_post`",
	} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md is missing %q", want)
		}
	}
	if strings.Contains(readme, "full list of 13 tools") {
		t.Error("README.md still claims a fixed 13-tool list")
	}
	// The documented defaults are the real ones.
	defaults := regexp.MustCompile("(?m)^\\| `(review_required_for|agent_can_approve)` \\|[^|]*\\| `([a-z]+)` \\|")
	got := map[string]string{}
	for _, m := range defaults.FindAllStringSubmatch(readme, -1) {
		got[m[1]] = m[2]
	}
	if got["review_required_for"] != "api" || got["agent_can_approve"] != "false" {
		t.Errorf("README settings defaults = %v, want review_required_for=api and agent_can_approve=false", got)
	}

	threads := readFile(t, filepath.Join(root, "docs", "threads-app.md"))
	for _, want := range []string{
		"${LAZYPOST_BASE_URL}/oauth/threads/callback",
		"threads_basic", "threads_content_publish",
		"LAZYPOST_META_APP_ID", "LAZYPOST_META_APP_SECRET",
		"60 days", "500 characters", "UTF-8 bytes", "no URL shortening",
		"2 to 20", "JPEG or PNG", "public HTTPS URL", "250 API-published posts per rolling 24 hours",
		"`everyone`", "`accounts_you_follow`", "`mentioned_only`", "per_channel_reply_control",
		"Verify in the Meta dashboard", "Video",
	} {
		if !strings.Contains(threads, want) {
			t.Errorf("docs/threads-app.md is missing %q", want)
		}
	}
	// Only the two scopes lazypost uses.
	for _, banned := range []string{"threads_manage_replies", "threads_read_replies", "threads_manage_insights"} {
		if strings.Contains(threads, banned) {
			t.Errorf("docs/threads-app.md must not ask for %s", banned)
		}
	}
}
