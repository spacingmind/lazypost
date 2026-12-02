// Package readmecheck keeps the README and container manifests in sync with
// the implementation. It runs from the module root discovered by walking up
// from the test's working directory, so it works with `go test ./...`.
package readmecheck

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/webhooks"
)

const (
	exampleHeader = "func ExampleVerify() {"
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

// functionBody extracts the body of the first function starting with header.
// It skips quoted strings and comments so braces inside the JSON example do
// not terminate the count early.
func functionBody(src, header string) (string, bool) {
	start := strings.Index(src, header)
	if start < 0 {
		return "", false
	}
	open := start + len(header) - 1
	depth := 0
	for i := open; i < len(src); i++ {
		switch src[i] {
		case '"', '\'', '`':
			quote := src[i]
			i++
			for ; i < len(src); i++ {
				if src[i] == '\\' && quote != '`' {
					i++
					continue
				}
				if src[i] == quote {
					break
				}
			}
		case '/':
			if i+1 < len(src) && src[i+1] == '/' {
				for i < len(src) && src[i] != '\n' {
					i++
				}
			}
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return src[open+1 : i], true
			}
		}
	}
	return "", false
}

// normalize ignores indentation and blank lines; code and comments must match.
func normalize(src string) string {
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	kept := make([]string, 0, len(lines))
	for _, line := range lines {
		if line = strings.TrimSpace(line); line != "" {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func readmeExampleBody(readme string) (string, bool) {
	_, snippet, ok := strings.Cut(readme, snippetStart)
	if !ok {
		return "", false
	}
	snippet, _, ok = strings.Cut(snippet, snippetEnd)
	if !ok {
		return "", false
	}
	lines := strings.Split(strings.TrimSpace(snippet), "\n")
	if len(lines) == 0 || !strings.HasPrefix(strings.TrimSpace(lines[0]), "```") {
		return "", false
	}
	lines = lines[1:]
	if len(lines) == 0 || strings.TrimSpace(lines[len(lines)-1]) != "```" {
		return "", false
	}
	lines = lines[:len(lines)-1]
	return functionBody(strings.Join(lines, "\n"), exampleHeader)
}

func TestREADMEWebhookExampleMatches(t *testing.T) {
	root := moduleRoot(t)
	readme := readFile(t, filepath.Join(root, "README.md"))
	example, ok := readmeExampleBody(readme)
	if !ok {
		t.Fatal("README.md: fenced ExampleVerify block missing between webhook-example markers")
	}

	// ExampleVerify lives in signature_test.go today; example_test.go is also
	// accepted so the check survives a later file rename.
	var source string
	for _, rel := range []string{
		filepath.Join("internal", "webhooks", "example_test.go"),
		filepath.Join("internal", "webhooks", "signature_test.go"),
	} {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			continue
		}
		if strings.Contains(string(b), exampleHeader) {
			source = string(b)
			break
		}
	}
	if source == "" {
		t.Fatal("ExampleVerify not found under internal/webhooks")
	}
	want, ok := functionBody(source, exampleHeader)
	if !ok {
		t.Fatal("could not extract the ExampleVerify function body")
	}
	if got := normalize(example); got != normalize(want) {
		t.Fatalf("README webhook example differs from ExampleVerify:\nREADME:\n%s\n\nimplementation example:\n%s", got, normalize(want))
	}

	// Independently recompute the signature scheme documented in the README.
	secret := []byte("whsec_test")
	body := []byte(`{"event":"post.published"}`)
	ts := time.Unix(1700000000, 0)
	tsHeader := strconv.FormatInt(ts.Unix(), 10)
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte(tsHeader))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(body)
	wantSignature := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	if got := webhooks.Sign(secret, ts.Unix(), body); got != wantSignature {
		t.Errorf("Sign = %q, want %q", got, wantSignature)
	}
	if err := webhooks.Verify(secret, tsHeader, wantSignature, body, ts, 5*time.Minute); err != nil {
		t.Errorf("Verify rejected a valid signature: %v", err)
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
