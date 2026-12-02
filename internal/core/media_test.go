package core

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/ssrf"
)

func TestUploadMediaStoresAndDedupes(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := newEngine(t)
	data := pngBytes(t, 3, 2)

	m := upload(t, ctx, e, data)
	if m.Mime != "image/png" || m.Width != 3 || m.Height != 2 || m.Size != int64(len(data)) {
		t.Fatalf("stored: %+v", m)
	}
	// Content-addressed path with the checksum as the name, no user input.
	if !strings.HasPrefix(m.Path, "2026/03/") || !strings.Contains(m.Path, m.Checksum+".png") {
		t.Fatalf("path: %q", m.Path)
	}
	// The file exists with tight permissions, inside the media dir.
	abs := filepath.Join(e.cfg.MediaDir, filepath.FromSlash(m.Path))
	info, err := os.Stat(abs)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode: %v", info.Mode().Perm())
	}

	// Re-uploading the same bytes dedupes to the same row and does not error.
	m2 := upload(t, ctx, e, data)
	if m2.ID != m.ID {
		t.Fatalf("dedupe: %d vs %d", m2.ID, m.ID)
	}

	// OpenMedia returns the bytes.
	rc, meta, err := e.OpenMedia(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	got := new(bytes.Buffer)
	if _, err := got.ReadFrom(rc); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), data) || meta.ID != m.ID {
		t.Fatalf("open: %d bytes, meta %+v", got.Len(), meta)
	}
}

func TestUploadMediaRejectsNonImage(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := newEngine(t)

	cases := []struct {
		name string
		data []byte
	}{
		{"plain text", []byte("hello world, definitely not an image")},
		{"jpeg magic bytes with garbage body", append([]byte{0xFF, 0xD8, 0xFF, 0xE0}, []byte("garbage that will not decode")...)},
		{"empty", nil},
	}
	for _, tc := range cases {
		_, err := e.UploadMedia(ctx, bytes.NewReader(tc.data), "look.png")
		var ve *domain.ValidationError
		if !errors.As(err, &ve) || ve.Fields["media"] == "" {
			t.Errorf("%s: expected validation error, got %v", tc.name, err)
		}
	}

	// A real PNG whose content disagrees with its .jpg name is stored by
	// what it actually is.
	m, err := e.UploadMedia(ctx, bytes.NewReader(pngBytes(t, 1, 1)), "misnamed.jpg")
	if err != nil || m.Mime != "image/png" {
		t.Fatalf("sniffed type must win over the filename: %+v %v", m, err)
	}
	if m.OriginalName != "misnamed.jpg" {
		t.Fatalf("original name kept: %q", m.OriginalName)
	}
}

func TestUploadMediaSizeLimit(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := newEngine(t)
	e.cfg.MaxUploadBytes = 128 // tiny limit for the test

	// Over the limit: rejected while reading.
	big := bytes.Repeat([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10}, 64) // 384 bytes
	_, err := e.UploadMedia(ctx, bytes.NewReader(big), "big.jpg")
	var ve *domain.ValidationError
	if !errors.As(err, &ve) || ve.Fields["media"] == "" {
		t.Fatalf("size limit: %v", err)
	}

	// Under the limit: fine.
	small := pngBytes(t, 1, 1)
	if int64(len(small)) >= 128 {
		t.Skipf("generated png is %d bytes; adjust the limit", len(small))
	}
	if _, err := e.UploadMedia(ctx, bytes.NewReader(small), "small.png"); err != nil {
		t.Fatalf("small upload: %v", err)
	}
}

func TestImportMediaFromURL(t *testing.T) {
	ctx := context.Background()
	e, _, _, fetcher := newEngine(t)
	fetcher.body = pngBytes(t, 2, 2)
	fetcher.ctype = "image/png"

	m, err := e.ImportMediaFromURL(ctx, "https://cdn.example.com/pic.png?size=2")
	if err != nil {
		t.Fatal(err)
	}
	if m.SourceURL != "https://cdn.example.com/pic.png?size=2" {
		t.Fatalf("source url: %q", m.SourceURL)
	}
	if fetcher.gotMax != e.cfg.MaxUploadBytes {
		t.Fatalf("fetch max bytes: %d", fetcher.gotMax)
	}

	// Scheme validation happens before any fetch.
	fetcher.gotCalled = 0
	for _, bad := range []string{"", "ftp://example.com/x.png", "file:///etc/passwd", "not a url"} {
		if _, err := e.ImportMediaFromURL(ctx, bad); err == nil {
			t.Fatalf("%q must be rejected", bad)
		}
	}
	if fetcher.gotCalled != 0 {
		t.Fatal("invalid URLs must not be fetched")
	}

	// The injected URLValidator (the SSRF guard in production) is consulted.
	e.URLValidator = func(raw string) error {
		return errors.New("blocked address range")
	}
	_, err = e.ImportMediaFromURL(ctx, "http://169.254.169.254/latest/meta-data")
	var ve *domain.ValidationError
	if !errors.As(err, &ve) || ve.Fields["url"] == "" {
		t.Fatalf("ssrf rejection: %v", err)
	}
	e.URLValidator = nil
}

// TestImportMediaFetchErrorsAreValidationErrors: SSRF blocks, redirect limits
// and size limits are the caller's problem (422), not a 500, and raw network
// errors are never echoed back (they can name internal hosts).
func TestImportMediaFetchErrorsAreValidationErrors(t *testing.T) {
	ctx := context.Background()
	cases := map[string]error{
		"blocked":   fmt.Errorf("ssrf: fetch: %w", fmt.Errorf("%w: 10.0.0.5 resolves to 10.0.0.5", ssrf.ErrBlocked)),
		"redirects": fmt.Errorf("ssrf: fetch: %w", ssrf.ErrTooManyRedirects),
		"too large": ssrf.ErrBodyTooLarge,
		"invalid":   fmt.Errorf("%w: userinfo is not allowed", ssrf.ErrInvalidURL),
		"network":   errors.New(`ssrf: fetch: Get "http://203.0.113.9:6379/x": dial tcp 203.0.113.9:6379: connect: connection refused`),
	}
	for name, fetchErr := range cases {
		e, _, _, f := newEngine(t)
		f.err = fetchErr
		_, err := e.ImportMediaFromURL(ctx, "https://example.com/a.png")
		var ve *domain.ValidationError
		if !errors.As(err, &ve) || ve.Fields["url"] == "" {
			t.Errorf("%s: want a validation error on url, got %v", name, err)
			continue
		}
		if strings.Contains(ve.Fields["url"], "203.0.113.9") || strings.Contains(ve.Fields["url"], "6379") || strings.Contains(ve.Fields["url"], "10.0.0.5") {
			t.Errorf("%s: internal details leaked: %q", name, ve.Fields["url"])
		}
	}
}
