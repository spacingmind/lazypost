// Package mcp serves lazypost's MCP (Model Context Protocol) endpoint over
// Streamable HTTP at /mcp. It talks only to the core.Service interface and is
// tested against a fake, so it carries no database or network dependencies.
package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

// Options configures the MCP handler.
type Options struct {
	// BaseURL is the public origin of the server (for example
	// https://lazypost.example). Its origin is accepted in the Origin header
	// for DNS-rebinding protection; it may be empty.
	BaseURL string
	// AllowedOrigins are additional origins accepted in the Origin header.
	AllowedOrigins []string
	// Logger receives internal errors. Tokens are never logged.
	Logger *slog.Logger
	// Now is the clock used for session expiry. Defaults to time.Now.
	Now func() time.Time
	// MaxBodyBytes caps the request body. Defaults to 1 MiB.
	MaxBodyBytes int64
	// RateLimitPerMinute is the per-token limit on JSON-RPC messages (a batch
	// counts once per message). 0 means 120; a negative value disables it.
	RateLimitPerMinute int
	// ServerName and ServerVersion are reported in initialize.
	ServerName    string
	ServerVersion string
}

const (
	defaultMaxBodyBytes    = 1 << 20
	defaultServerName      = "lazypost"
	defaultServerVersion   = "0.1.0"
	defaultSessionMax      = 1000
	defaultSessionIdleTime = time.Hour
)

type handler struct {
	svc      core.Service
	opts     Options
	logger   *slog.Logger
	sessions *sessionStore
	limiter  *limiter
}

// New returns the MCP HTTP handler. It serves exactly the /mcp path and is
// meant to be mounted at the root of the application's mux.
func New(svc core.Service, opts Options) http.Handler {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.MaxBodyBytes <= 0 {
		opts.MaxBodyBytes = defaultMaxBodyBytes
	}
	if opts.ServerName == "" {
		opts.ServerName = defaultServerName
	}
	if opts.ServerVersion == "" {
		opts.ServerVersion = defaultServerVersion
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &handler{
		svc:      svc,
		opts:     opts,
		logger:   logger,
		sessions: newSessionStore(defaultSessionMax, defaultSessionIdleTime, opts.Now),
		limiter:  newLimiter(rateLimit(opts.RateLimitPerMinute)),
	}
}

func rateLimit(v int) int {
	if v == 0 {
		return defaultRateLimitPerMinute
	}
	return v
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/mcp" {
		http.NotFound(w, r)
		return
	}
	if !h.originAllowed(r.Header.Get("Origin")) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden origin"})
		return
	}
	tok, ok := h.authorize(r)
	if !ok {
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	if !h.charge(w, tok.ID, 1) {
		return
	}

	switch r.Method {
	case http.MethodPost:
		h.handlePost(w, r, tok.ID)
	case http.MethodGet:
		w.Header().Set("Allow", "POST, DELETE")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	case http.MethodDelete:
		h.handleDelete(w, r)
	default:
		w.Header().Set("Allow", "POST, DELETE")
		writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
	}
}

func (h *handler) authorize(r *http.Request) (domain.APIToken, bool) {
	token := bearerToken(r)
	if token == "" {
		return domain.APIToken{}, false
	}
	tok, err := h.svc.AuthenticateToken(r.Context(), token)
	if err != nil {
		return domain.APIToken{}, false
	}
	return tok, true
}

// charge takes n messages from the token's budget; when it is exhausted it
// answers 429 with Retry-After and returns false.
func (h *handler) charge(w http.ResponseWriter, tokenID int64, n int) bool {
	ok, wait := h.limiter.allow(tokenID, n, h.opts.Now())
	if ok {
		return true
	}
	w.Header().Set("Retry-After", strconv.Itoa(int((wait+time.Second-1)/time.Second)))
	writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate limit exceeded"})
	return false
}

func bearerToken(r *http.Request) string {
	const prefix = "Bearer "
	raw := r.Header.Get("Authorization")
	if len(raw) <= len(prefix) || !strings.EqualFold(raw[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(raw[len(prefix):])
}

func (h *handler) originAllowed(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return true
	}
	got := canonicalOrigin(origin)
	if got == "" {
		return false
	}
	if base := canonicalOrigin(h.opts.BaseURL); base != "" && got == base {
		return true
	}
	for _, allowed := range h.opts.AllowedOrigins {
		if allowed == "*" {
			return true
		}
		if canonicalOrigin(allowed) == got {
			return true
		}
	}
	return false
}

func canonicalOrigin(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func (h *handler) handleDelete(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.Header.Get("Mcp-Session-Id"))
	if id == "" || !h.sessions.remove(id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}
	w.WriteHeader(http.StatusOK)
}

func (h *handler) handlePost(w http.ResponseWriter, r *http.Request, tokenID int64) {
	if sid := strings.TrimSpace(r.Header.Get("Mcp-Session-Id")); sid != "" && !h.sessions.touch(sid) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not found"})
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, h.opts.MaxBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "cannot read request body"})
		return
	}

	raw := bytes.TrimSpace(body)
	if len(raw) == 0 || !json.Valid(raw) {
		h.writeRPC(w, errorResponse(nil, codeParseError, "parse error"), "")
		return
	}

	if raw[0] == '[' {
		h.handleBatch(w, r, raw, tokenID)
		return
	}
	resp, sessionID := h.processMessage(r.Context(), raw)
	if resp == nil {
		h.writeAccepted(w, sessionID)
		return
	}
	h.writeRPC(w, resp, sessionID)
}

func (h *handler) handleBatch(w http.ResponseWriter, r *http.Request, raw []byte, tokenID int64) {
	var batch []json.RawMessage
	if err := json.Unmarshal(raw, &batch); err != nil {
		h.writeRPC(w, errorResponse(nil, codeParseError, "parse error"), "")
		return
	}
	if len(batch) == 0 {
		h.writeRPC(w, errorResponse(nil, codeInvalidRequest, "invalid request"), "")
		return
	}
	if len(batch) > maxBatch {
		h.writeRPC(w, errorResponse(nil, codeInvalidRequest, "batch too large (max "+strconv.Itoa(maxBatch)+" messages per request)"), "")
		return
	}
	if !h.charge(w, tokenID, len(batch)-1) { // one message was charged on entry
		return
	}
	responses := make([]*rpcResponse, 0, len(batch))
	var sessionID string
	for _, element := range batch {
		resp, sid := h.processMessage(r.Context(), element)
		if sid != "" {
			sessionID = sid
		}
		if resp != nil {
			responses = append(responses, resp)
		}
	}
	if len(responses) == 0 {
		h.writeAccepted(w, sessionID)
		return
	}
	h.writeRPC(w, responses, sessionID)
}

// writeRPC writes a single response or an array of responses. A non-empty
// session id is advertised exactly once, in the response to initialize.
func (h *handler) writeRPC(w http.ResponseWriter, value any, sessionID string) {
	if sessionID != "" {
		w.Header().Set("Mcp-Session-Id", sessionID)
	}
	writeJSON(w, http.StatusOK, value)
}

// writeAccepted replies 202 with an empty body, the JSON-RPC answer for
// notifications and client responses.
func (h *handler) writeAccepted(w http.ResponseWriter, sessionID string) {
	if sessionID != "" {
		w.Header().Set("Mcp-Session-Id", sessionID)
	}
	w.WriteHeader(http.StatusAccepted)
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
