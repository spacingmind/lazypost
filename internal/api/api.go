// Package api implements lazypost's REST API under /api/v1.
//
// It depends only on the core.Service interface and is mounted at the root by
// the application, so every route below includes the /api/v1 prefix. Requests
// authenticate with a bearer token (lzp_...) through Tokens.AuthenticateToken;
// all JSON uses snake_case, timestamps are ISO-8601 UTC and ids are int64 JSON
// numbers. Errors follow {"error":{"code","message","fields"}}.
package api

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

// Defaults applied when an Options field is left at zero.
const (
	DefaultMaxBodyBytes   int64 = 1 << 20  // 1 MiB
	DefaultMaxUploadBytes int64 = 10 << 20 // 10 MiB
	// DefaultRateLimitPerMinute is the per-token limit the application passes
	// when it wants the default. A zero RateLimitPerMinute disables limiting.
	DefaultRateLimitPerMinute = 120
)

// Options configures the API handler. The zero value is usable: body and
// upload limits fall back to the defaults, rate limiting is disabled, the wall
// clock is time.Now and the logger is slog.Default.
type Options struct {
	MaxBodyBytes       int64
	MaxUploadBytes     int64
	RateLimitPerMinute int // <= 0 disables the limiter
	Now                func() time.Time
	Logger             *slog.Logger
}

// handler carries the dependencies shared by every route.
type handler struct {
	svc       core.Service
	mux       *http.ServeMux
	maxBody   int64
	maxUpload int64
	limiter   *rateLimiter
	now       func() time.Time
	logger    *slog.Logger
}

// authInfo is filled in by the auth step so the outer logger can report the
// token id without re-reading the request.
type authInfo struct {
	tokenID int64
}

type contextKey int

const (
	authInfoContextKey contextKey = iota
	tokenContextKey
)

// route is one entry in the route table. The same table registers the mux and
// is checked against the embedded OpenAPI document by TestOpenAPIDocCoversAllRoutes.
type route struct {
	Method  string
	Pattern string
	Auth    bool
	Handler func(*handler, http.ResponseWriter, *http.Request)
}

const openAPIPath = "/api/v1/openapi.json"

// routeTable is the single source of truth for the served routes.
var routeTable = []route{
	{http.MethodGet, openAPIPath, false, (*handler).handleOpenAPI},

	{http.MethodGet, "/api/v1/channels", true, (*handler).handleListChannels},
	{http.MethodGet, "/api/v1/channels/{id}", true, (*handler).handleGetChannel},
	{http.MethodGet, "/api/v1/channels/{id}/queue", true, (*handler).handleGetQueue},
	{http.MethodPut, "/api/v1/channels/{id}/queue", true, (*handler).handlePutQueue},
	{http.MethodGet, "/api/v1/channels/{id}/queue/next", true, (*handler).handleNextSlot},

	{http.MethodPost, "/api/v1/posts", true, (*handler).handleCreatePost},
	{http.MethodGet, "/api/v1/posts", true, (*handler).handleListPosts},
	{http.MethodGet, "/api/v1/posts/{id}", true, (*handler).handleGetPost},
	{http.MethodPatch, "/api/v1/posts/{id}", true, (*handler).handleUpdatePost},
	{http.MethodDelete, "/api/v1/posts/{id}", true, (*handler).handleDeletePost},
	{http.MethodPost, "/api/v1/posts/{id}/cancel", true, (*handler).handleCancelPost},
	{http.MethodPost, "/api/v1/posts/{id}/retry", true, (*handler).handleRetryPost},
	{http.MethodPost, "/api/v1/posts/{id}/approve", true, (*handler).handleApprovePost},
	{http.MethodPost, "/api/v1/posts/{id}/reject", true, (*handler).handleRejectPost},

	{http.MethodPost, "/api/v1/media", true, (*handler).handleUploadMedia},
	{http.MethodPost, "/api/v1/media/import", true, (*handler).handleImportMedia},
	{http.MethodGet, "/api/v1/media/{id}", true, (*handler).handleGetMedia},

	{http.MethodGet, "/api/v1/labels", true, (*handler).handleListLabels},
	{http.MethodPost, "/api/v1/labels", true, (*handler).handleCreateLabel},
	{http.MethodPatch, "/api/v1/labels/{id}", true, (*handler).handleUpdateLabel},
	{http.MethodDelete, "/api/v1/labels/{id}", true, (*handler).handleDeleteLabel},

	{http.MethodGet, "/api/v1/webhooks", true, (*handler).handleListWebhooks},
	{http.MethodPost, "/api/v1/webhooks", true, (*handler).handleCreateWebhook},
	{http.MethodPatch, "/api/v1/webhooks/{id}", true, (*handler).handleUpdateWebhook},
	{http.MethodDelete, "/api/v1/webhooks/{id}", true, (*handler).handleDeleteWebhook},
}

// New builds the /api/v1 handler. It is mounted at the root of the application
// server; every pattern already includes the /api/v1 prefix.
func New(svc core.Service, opts Options) http.Handler {
	h := &handler{
		svc:       svc,
		mux:       http.NewServeMux(),
		maxBody:   opts.MaxBodyBytes,
		maxUpload: opts.MaxUploadBytes,
		now:       opts.Now,
		logger:    opts.Logger,
	}
	if h.maxBody <= 0 {
		h.maxBody = DefaultMaxBodyBytes
	}
	if h.maxUpload <= 0 {
		h.maxUpload = DefaultMaxUploadBytes
	}
	if h.now == nil {
		h.now = time.Now
	}
	if h.logger == nil {
		h.logger = slog.Default()
	}
	if opts.RateLimitPerMinute > 0 {
		h.limiter = newRateLimiter(float64(opts.RateLimitPerMinute) / 60)
	}
	for _, rt := range routeTable {
		rt := rt
		h.mux.HandleFunc(rt.Method+" "+rt.Pattern, func(w http.ResponseWriter, r *http.Request) {
			rt.Handler(h, w, r)
		})
	}
	return h
}

// ServeHTTP applies logging, panic recovery, authentication and per-token rate
// limiting before dispatching to the mux.
func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	info := &authInfo{}
	r = r.WithContext(context.WithValue(r.Context(), authInfoContextKey, info))

	start := time.Now()
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	defer func() {
		if rec := recover(); rec != nil {
			h.logger.Error("api panic", "error", rec, "method", r.Method, "path", r.URL.Path)
			if !sw.wrote {
				h.writeError(sw, r, errInternal)
			}
		}
		h.logger.Info("api request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", sw.status,
			"duration_ms", time.Since(start).Milliseconds(),
			"token_id", info.tokenID,
		)
	}()

	if r.URL.Path == openAPIPath {
		h.mux.ServeHTTP(sw, r)
		return
	}

	tok, err := h.authenticate(r)
	if err != nil {
		w.Header().Set("WWW-Authenticate", "Bearer")
		h.writeError(sw, r, errUnauthorized)
		return
	}
	info.tokenID = tok.ID
	r = r.WithContext(context.WithValue(r.Context(), tokenContextKey, tok))

	if h.limiter != nil {
		if ok, retryAfter := h.limiter.allow(tok.ID, h.now()); !ok {
			seconds := int64((retryAfter + time.Second - 1) / time.Second)
			if seconds < 1 {
				seconds = 1
			}
			w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
			h.writeError(sw, r, errRateLimited)
			return
		}
	}

	h.mux.ServeHTTP(sw, r)
}

// authenticate extracts and validates a bearer token. Any validation failure is
// reported as unauthorized; the plaintext token is never logged.
func (h *handler) authenticate(r *http.Request) (domain.APIToken, error) {
	header := r.Header.Get("Authorization")
	const scheme = "Bearer "
	if len(header) <= len(scheme) || !strings.EqualFold(header[:len(scheme)], scheme) {
		return domain.APIToken{}, errUnauthorized
	}
	plaintext := strings.TrimSpace(header[len(scheme):])
	if plaintext == "" {
		return domain.APIToken{}, errUnauthorized
	}
	tok, err := h.svc.AuthenticateToken(r.Context(), plaintext)
	if err != nil {
		return domain.APIToken{}, err
	}
	return tok, nil
}

// statusWriter records the response status for request logging.
type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (w *statusWriter) WriteHeader(status int) {
	if w.wrote {
		return
	}
	w.status = status
	w.wrote = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.wrote {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}
