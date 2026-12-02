// Package networks defines the interfaces every social network client
// implements, plus the error taxonomy the publishing engine relies on.
// Concrete clients live in networks/x and networks/meta; networks/dryrun and
// test fakes implement the same interfaces. No code here calls a real API.
package networks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// Tokens are the decrypted credentials of a channel. Never log or persist these in plaintext.
type Tokens struct {
	Access    string
	Refresh   string
	ExpiresAt *time.Time // nil = does not expire
}

// MediaItem is an image attached to a publish request.
type MediaItem struct {
	LocalPath string // absolute path of the stored file
	PublicURL string // https URL Meta can fetch (LAZYPOST_PUBLIC_MEDIA_BASE_URL + path); may be empty
	Mime      string
	Size      int64
	Width     int
	Height    int
}

// PublishRequest is one target to publish. Text is already the effective text for the channel.
type PublishRequest struct {
	Channel domain.Channel
	Tokens  Tokens
	Text    string
	Media   []MediaItem
	// ReplyControl restricts who can reply to a published post. Empty means
	// omit the parameter and use the network's default.
	ReplyControl string
	// State is opaque, client-owned resume state from a previous attempt (e.g. Instagram
	// container ids). Clients return an updated State in PublishResult or in *Error.State
	// so a retry continues instead of duplicating work.
	State json.RawMessage
}

// PublishResult is a successful publication.
type PublishResult struct {
	ExternalID string
	URL        string
}

// Publisher publishes to one network. Implementations must be safe for
// concurrent use and must return *Error for every failure.
type Publisher interface {
	Publish(ctx context.Context, req PublishRequest) (PublishResult, error)
}

// TokenRefresher is implemented by publishers whose tokens expire (X).
// The engine calls it before publishing when ExpiresAt is near and persists
// the new tokens (encrypted).
type TokenRefresher interface {
	RefreshTokens(ctx context.Context, t Tokens) (Tokens, error)
}

// ProactiveRefresher is implemented by publishers whose tokens live for weeks
// (Threads, ~60 days): the scheduler refreshes them in the background once
// they are within RefreshWindow of expiry, instead of waiting for a publish
// that happens to land in the last minutes of the token's life.
type ProactiveRefresher interface {
	TokenRefresher
	RefreshWindow() time.Duration
}

// Account is one connectable account returned by an OAuth exchange. Meta
// returns several (each Page plus its linked Instagram professional account).
type Account struct {
	Network     domain.Network
	ExternalID  string
	DisplayName string
	Handle      string
	AvatarURL   string
	Tokens      Tokens
	MetaJSON    string // e.g. {"page_id":"123"} for an Instagram account
}

// Connector implements a network's official OAuth flow.
type Connector interface {
	// AuthURL builds the provider authorization URL. codeChallenge is the PKCE S256
	// challenge (empty if the network does not use PKCE).
	AuthURL(state, redirectURI, codeChallenge string) string
	// UsesPKCE tells the web layer whether to generate and store a verifier.
	UsesPKCE() bool
	// Exchange trades the callback code for accounts.
	Exchange(ctx context.Context, code, redirectURI, codeVerifier string) ([]Account, error)
}

// ErrKind classifies a failure so the engine can decide what to do.
type ErrKind int

const (
	// KindTransient: network error, 5xx, timeout. Retry with backoff.
	KindTransient ErrKind = iota
	// KindRateLimited: 429 or provider rate limit. Retry after RetryAfter (or backoff).
	KindRateLimited
	// KindAuthRevoked: token invalid/revoked/expired and not refreshable. Fail the target and mark the channel needs_reauth.
	KindAuthRevoked
	// KindPermanent: validation / policy rejection. Fail fast, no retry.
	KindPermanent
)

func (k ErrKind) String() string {
	switch k {
	case KindTransient:
		return "transient"
	case KindRateLimited:
		return "rate_limited"
	case KindAuthRevoked:
		return "auth_revoked"
	default:
		return "permanent"
	}
}

// Error is the only error type clients return from Publish, Exchange and Refresh.
type Error struct {
	Kind       ErrKind
	Msg        string          // safe to show to users and store in last_error; never contains tokens
	RetryAfter time.Duration   // for KindRateLimited, 0 = unknown
	State      json.RawMessage // resume state to persist even though the attempt failed
	Err        error           // underlying cause for logs
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s", e.Kind, e.Msg) }
func (e *Error) Unwrap() error { return e.Err }

// Retryable reports whether the engine should schedule another attempt.
func (e *Error) Retryable() bool { return e.Kind == KindTransient || e.Kind == KindRateLimited }

// AsError extracts an *Error; any other error is treated as transient.
func AsError(err error) *Error {
	var ne *Error
	if errors.As(err, &ne) {
		return ne
	}
	return &Error{Kind: KindTransient, Msg: err.Error(), Err: err}
}

// Registry maps a network to its Publisher (and Connector, when connectable).
type Registry struct {
	Publishers map[domain.Network]Publisher
	Connectors map[domain.Network]Connector
}

// Publisher returns the publisher for n or an error.
func (r Registry) Publisher(n domain.Network) (Publisher, error) {
	p, ok := r.Publishers[n]
	if !ok {
		return nil, fmt.Errorf("no publisher registered for network %q", n)
	}
	return p, nil
}
