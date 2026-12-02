// Package domain defines lazypost's core types, enumerations and errors.
// It has no dependencies on storage, HTTP or network clients.
package domain

import (
	"errors"
	"fmt"
	"time"
)

// Network identifies a social network account type.
type Network string

const (
	NetworkX            Network = "x"
	NetworkFacebookPage Network = "facebook_page"
	NetworkInstagram    Network = "instagram"
	NetworkThreads      Network = "threads"
)

func (n Network) Valid() bool {
	return n == NetworkX || n == NetworkFacebookPage || n == NetworkInstagram || n == NetworkThreads
}

// ChannelStatus is the connection state of a channel.
type ChannelStatus string

const (
	ChannelConnected    ChannelStatus = "connected"
	ChannelNeedsReauth  ChannelStatus = "needs_reauth"
	ChannelDisconnected ChannelStatus = "disconnected"
)

// PostStatus is the aggregate state of a post, derived from its targets.
type PostStatus string

const (
	PostDraft           PostStatus = "draft"
	PostScheduled       PostStatus = "scheduled"
	PostQueued          PostStatus = "queued"
	PostPublishing      PostStatus = "publishing"
	PostPublished       PostStatus = "published"
	PostPartiallyFailed PostStatus = "partially_failed"
	PostFailed          PostStatus = "failed"
	PostCanceled        PostStatus = "canceled"
	PostPendingReview   PostStatus = "pending_review"
	PostRejected        PostStatus = "rejected"
)

// TargetStatus is the state of one (post, channel) publication.
type TargetStatus string

const (
	TargetPending    TargetStatus = "pending" // post is a draft
	TargetScheduled  TargetStatus = "scheduled"
	TargetPublishing TargetStatus = "publishing"
	TargetPublished  TargetStatus = "published"
	TargetFailed     TargetStatus = "failed"
	TargetCanceled   TargetStatus = "canceled"
)

// Event names emitted to outbound webhooks.
const (
	EventPostCreated       = "post.created"
	EventPostScheduled     = "post.scheduled"
	EventPostPublished     = "post.published"
	EventPostFailed        = "post.failed"
	EventPostDeleted       = "post.deleted"
	EventPostPendingReview = "post.pending_review"
	EventPostApproved      = "post.approved"
	EventPostRejected      = "post.rejected"
)

var AllEvents = []string{EventPostCreated, EventPostScheduled, EventPostPublished, EventPostFailed, EventPostDeleted, EventPostPendingReview, EventPostApproved, EventPostRejected}

// Channel is a connected social account. Tokens are never part of this struct;
// the store exposes them through a separate, explicit method.
type Channel struct {
	ID             int64
	WorkspaceID    int64
	Network        Network
	DisplayName    string
	Handle         string
	ExternalID     string
	AvatarURL      string
	Status         ChannelStatus
	Timezone       string // IANA name
	TokenExpiresAt *time.Time
	MetaJSON       string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Post is a piece of content with one target per channel.
type Post struct {
	ID             int64
	WorkspaceID    int64
	Status         PostStatus
	BaseText       string
	ScheduledAt    *time.Time
	IdempotencyKey string
	Targets        []Target
	Media          []Media // ordered
	Labels         []Label
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Target is one post on one channel.
type Target struct {
	ID            int64
	PostID        int64
	ChannelID     int64
	TextOverride  *string
	ReplyControl  string // Threads only: everyone | accounts_you_follow | mentioned_only; "" = network default
	Status        TargetStatus
	ExternalID    string
	ExternalURL   string
	Attempts      int
	LastError     string
	NextAttemptAt *time.Time
	PublishedAt   *time.Time
}

// EffectiveText returns the per-channel text, falling back to the base text.
func (t Target) EffectiveText(base string) string {
	if t.TextOverride != nil {
		return *t.TextOverride
	}
	return base
}

type Media struct {
	ID           int64
	WorkspaceID  int64
	Path         string // relative to the media dir
	OriginalName string
	Mime         string
	Size         int64
	Width        int
	Height       int
	Checksum     string
	SourceURL    string
	CreatedAt    time.Time
}

// QueueSlot is a weekly recurring slot in the channel's timezone.
type QueueSlot struct {
	ID        int64
	ChannelID int64
	Weekday   time.Weekday // 0 = Sunday
	TimeOfDay string       // "HH:MM", 24h
}

type Label struct {
	ID          int64
	WorkspaceID int64
	Name        string
	Color       string
}

// APIToken is the stored form; the plaintext token is only returned on creation.
type APIToken struct {
	ID          int64
	WorkspaceID int64
	Name        string
	Prefix      string
	LastUsedAt  *time.Time
	CreatedAt   time.Time
	RevokedAt   *time.Time
}

type Webhook struct {
	ID          int64
	WorkspaceID int64
	URL         string
	Events      []string // empty or ["*"] = all
	Active      bool
	CreatedAt   time.Time
}

// Event is something that happened to a post; fanned out to webhooks.
type Event struct {
	Type   string
	PostID int64
	At     time.Time
	Data   map[string]any // small JSON-able detail (status, errors); no secrets
}

// Sentinel errors. Wrap with fmt.Errorf("...: %w", err) to add context.
var (
	ErrNotFound     = errors.New("not found")
	ErrConflict     = errors.New("conflict")
	ErrUnauthorized = errors.New("unauthorized")
)

// ValidationError reports user-correctable problems, one message per field.
// API layers map it to HTTP 422 / MCP tool errors.
type ValidationError struct {
	Fields map[string]string // field path -> message, e.g. "targets[0].text"
}

func (e *ValidationError) Error() string {
	if len(e.Fields) == 0 {
		return "validation failed"
	}
	for k, v := range e.Fields { // one is enough for the Error() string
		return fmt.Sprintf("validation failed: %s: %s", k, v)
	}
	return "validation failed"
}

// NewValidationError builds a single-field ValidationError.
func NewValidationError(field, msg string) *ValidationError {
	return &ValidationError{Fields: map[string]string{field: msg}}
}
