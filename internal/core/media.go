package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/ssrf"

	// Decoder registration for the image formats lazypost accepts.
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
)

// Fetcher retrieves remote media. The SSRF-safe HTTP client implements it in
// the wiring sub-task; it must reject blocked address ranges itself, cap the
// response at maxBytes and report the Content-Type it saw on the wire.
type Fetcher interface {
	Fetch(ctx context.Context, rawURL string, maxBytes int64) (body io.ReadCloser, contentType string, err error)
}

// Media: upload with size limit, MIME sniffing and a real decode check;
// import by URL through the injected Fetcher; content-addressed storage.

// UploadMedia stores an image: at most cfg.MaxUploadBytes bytes are read,
// the type must be sniffed as an image (http.DetectContentType) and the bytes
// must decode (image.DecodeConfig validates the header and yields the
// dimensions). Files are content-addressed by SHA-256, deduped per workspace
// and stored at MediaDir/<yyyy>/<mm>/<checksum>.<ext> with 0o750/0o600
// permissions. The user-supplied filename never reaches the path, so path
// traversal is impossible by construction.
//
// WebP: http.DetectContentType recognizes it, but validating it needs
// golang.org/x/image/webp (outside the standard library); v0.1 rejects WebP
// uploads to stay dependency-free — the network limits still accept stored
// webp rows for networks that allow them. Adding support later is one import
// plus one case in sniffedImage.
func (s *Engine) UploadMedia(ctx context.Context, r io.Reader, filename string) (domain.Media, error) {
	return s.storeMedia(ctx, r, filename, "")
}

// ImportMediaFromURL downloads rawURL through the Fetcher (the SSRF guard is
// injected there) and stores it like UploadMedia.
func (s *Engine) ImportMediaFromURL(ctx context.Context, rawURL string) (domain.Media, error) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return domain.Media{}, domain.NewValidationError("url", "must be an absolute http(s) URL")
	}
	if s.URLValidator != nil {
		if err := s.URLValidator(rawURL); err != nil {
			return domain.Media{}, domain.NewValidationError("url", err.Error())
		}
	}
	if s.fetcher == nil {
		return domain.Media{}, fmt.Errorf("media import from URL is not configured (no fetcher)")
	}
	body, _, err := s.fetcher.Fetch(ctx, rawURL, s.cfg.MaxUploadBytes)
	if err != nil {
		return domain.Media{}, importError(err)
	}
	defer func() { _ = body.Close() }()
	name := path.Base(u.Path)
	return s.storeMedia(ctx, body, name, rawURL)
}

// importError turns fetch failures into a validation error on "url" (the
// caller's input is the problem), with fixed messages: raw dial/DNS errors can
// name internal hosts and ports, so they are never echoed back.
func importError(err error) error {
	switch {
	case errors.Is(err, ssrf.ErrBlocked):
		return domain.NewValidationError("url", "this address is not allowed (private, loopback and internal addresses are blocked)")
	case errors.Is(err, ssrf.ErrInvalidURL):
		return domain.NewValidationError("url", "must be a public http(s) URL without credentials")
	case errors.Is(err, ssrf.ErrTooManyRedirects):
		return domain.NewValidationError("url", "too many redirects")
	case errors.Is(err, ssrf.ErrBodyTooLarge):
		return domain.NewValidationError("url", "the file is larger than the upload limit")
	default:
		return domain.NewValidationError("url", "the file could not be downloaded from that URL")
	}
}

// GetMedia returns the stored metadata of one media item.
func (s *Engine) GetMedia(ctx context.Context, id int64) (domain.Media, error) {
	return s.store.MediaByID(ctx, id)
}

// OpenMedia opens the stored file for reading. The stored path is
// content-addressed, but the media root is still enforced as a sandbox.
func (s *Engine) OpenMedia(ctx context.Context, id int64) (io.ReadCloser, domain.Media, error) {
	m, err := s.store.MediaByID(ctx, id)
	if err != nil {
		return nil, domain.Media{}, err
	}
	root := filepath.Clean(s.cfg.MediaDir)
	abs := filepath.Clean(filepath.Join(root, filepath.FromSlash(m.Path)))
	if abs != root && !strings.HasPrefix(abs, root+string(filepath.Separator)) {
		return nil, domain.Media{}, fmt.Errorf("media %d: stored path escapes the media dir", id)
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, domain.Media{}, fmt.Errorf("open media %d: %w", id, err)
	}
	return f, m, nil
}

// storeMedia is the shared upload pipeline (also used for imports).
func (s *Engine) storeMedia(ctx context.Context, r io.Reader, filename, sourceURL string) (domain.Media, error) {
	// Enforce the size limit while reading, not after.
	lr := io.LimitReader(r, s.cfg.MaxUploadBytes+1)
	data, err := io.ReadAll(lr)
	if err != nil {
		if errors.Is(err, ssrf.ErrBodyTooLarge) {
			return domain.Media{}, importError(err)
		}
		return domain.Media{}, fmt.Errorf("read upload: %w", err)
	}
	if int64(len(data)) > s.cfg.MaxUploadBytes {
		return domain.Media{}, domain.NewValidationError("media",
			fmt.Sprintf("file is %d bytes; the limit is %d bytes", len(data), s.cfg.MaxUploadBytes))
	}

	head := data
	if len(head) > 512 {
		head = head[:512]
	}
	mime := http.DetectContentType(head)
	ext, ok := sniffedImage(mime)
	if !ok {
		if mime == "image/webp" {
			return domain.Media{}, domain.NewValidationError("media",
				"WebP images are not supported yet (use JPEG, PNG or GIF)")
		}
		return domain.Media{}, domain.NewValidationError("media",
			fmt.Sprintf("%q is not a supported image type (JPEG, PNG or GIF)", mime))
	}

	// A real decode check: the header must parse and yield dimensions.
	cfgImg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return domain.Media{}, domain.NewValidationError("media", "not a valid image file")
	}
	if cfgImg.Width <= 0 || cfgImg.Height <= 0 {
		return domain.Media{}, domain.NewValidationError("media", "image has no usable dimensions")
	}

	sum := sha256.Sum256(data)
	checksum := hex.EncodeToString(sum[:])

	var out domain.Media
	err = s.store.WithTx(ctx, func(tx *db.Store) error {
		if existing, found, err := tx.MediaByChecksum(ctx, checksum); err != nil {
			return err
		} else if found {
			out = existing
			return nil
		}
		now := s.now().UTC()
		rel := path.Join(strconv.Itoa(now.Year()), fmt.Sprintf("%02d", int(now.Month())), checksum+ext)
		abs := filepath.Join(s.cfg.MediaDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o750); err != nil {
			return fmt.Errorf("create media dir: %w", err)
		}
		if err := os.WriteFile(abs, data, 0o600); err != nil {
			return fmt.Errorf("write media file: %w", err)
		}
		m := domain.Media{
			Path:         rel,
			OriginalName: path.Base(filename),
			Mime:         mime,
			Size:         int64(len(data)),
			Width:        cfgImg.Width,
			Height:       cfgImg.Height,
			Checksum:     checksum,
			SourceURL:    sourceURL,
		}
		if err := tx.InsertMedia(ctx, &m); err != nil {
			return err
		}
		out = m
		return nil
	})
	if err != nil {
		return domain.Media{}, err
	}
	return out, nil
}

// sniffedImage maps a sniffed MIME type to the storage extension; anything
// else is rejected.
func sniffedImage(mime string) (string, bool) {
	switch mime {
	case "image/jpeg":
		return ".jpg", true
	case "image/png":
		return ".png", true
	case "image/gif":
		return ".gif", true
	default:
		return "", false
	}
}
