// Package core holds the application service layer shared by the web UI, the
// REST API and the MCP server. The interfaces below are the contract between
// those front ends and the implementation (built in the engine sub-task);
// front ends depend only on these interfaces and test against fakes.
package core

import (
	"context"
	"io"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// PostMode says what to do with a post when it is created or updated.
type PostMode string

const (
	ModeDraft    PostMode = "draft"    // save only
	ModeNow      PostMode = "now"      // publish as soon as the scheduler picks it up
	ModeSchedule PostMode = "schedule" // publish at ScheduledAt
	ModeQueue    PostMode = "queue"    // assign the next free slot of each target channel
)

// TargetInput selects a channel and an optional per-channel text.
type TargetInput struct {
	ChannelID    int64
	Text         *string // nil = use base text
	ReplyControl string  // Threads only: everyone | accounts_you_follow | mentioned_only; "" = omit
}

// CreatePostInput creates a post. Validation (network limits, media rules,
// channel status) happens in the service and returns *domain.ValidationError.
type CreatePostInput struct {
	Text           string
	Targets        []TargetInput
	MediaIDs       []int64 // ordered
	LabelIDs       []int64
	Mode           PostMode
	ScheduledAt    *time.Time // required for ModeSchedule, UTC or with offset
	IdempotencyKey string     // optional; same key returns the existing post
	Source         string     // web (empty), api or mcp; decides the review gate
}

// UpdatePostInput replaces the editable fields of a post that has not been
// published yet. Nil pointers leave a field unchanged; a non-nil Targets /
// MediaIDs / LabelIDs replaces the whole set. Mode re-applies scheduling.
type UpdatePostInput struct {
	Text        *string
	Targets     *[]TargetInput
	MediaIDs    *[]int64
	LabelIDs    *[]int64
	Mode        *PostMode
	ScheduledAt *time.Time
	Source      string // web (empty), api or mcp; decides the review gate when the post gets scheduled
}

type ListPostsFilter struct {
	Statuses  []domain.PostStatus
	ChannelID int64      // 0 = any
	LabelID   int64      // 0 = any
	From, To  *time.Time // scheduled_at range (calendar view)
	Limit     int        // default 50, max 200
	Cursor    string     // opaque; empty = first page
}

type PostPage struct {
	Posts      []domain.Post
	NextCursor string // empty = last page
}

type Posts interface {
	CreatePost(ctx context.Context, in CreatePostInput) (domain.Post, error)
	UpdatePost(ctx context.Context, id int64, in UpdatePostInput) (domain.Post, error)
	GetPost(ctx context.Context, id int64) (domain.Post, error)
	ListPosts(ctx context.Context, f ListPostsFilter) (PostPage, error)
	DeletePost(ctx context.Context, id int64) error
	// CancelPost cancels all not-yet-published targets (status -> canceled).
	CancelPost(ctx context.Context, id int64) (domain.Post, error)
	// RetryFailedTargets re-queues failed targets for immediate retry.
	RetryFailedTargets(ctx context.Context, id int64) (domain.Post, error)
}

type Channels interface {
	ListChannels(ctx context.Context) ([]domain.Channel, error)
	GetChannel(ctx context.Context, id int64) (domain.Channel, error)
	SetChannelTimezone(ctx context.Context, id int64, tz string) error
	DisconnectChannel(ctx context.Context, id int64) error
}

type Media interface {
	// UploadMedia stores an image after size limit, MIME sniffing and decode checks.
	UploadMedia(ctx context.Context, r io.Reader, filename string) (domain.Media, error)
	// ImportMediaFromURL downloads through the SSRF-safe client, then behaves like UploadMedia.
	ImportMediaFromURL(ctx context.Context, rawURL string) (domain.Media, error)
	GetMedia(ctx context.Context, id int64) (domain.Media, error)
	// OpenMedia returns the stored bytes.
	OpenMedia(ctx context.Context, id int64) (io.ReadCloser, domain.Media, error)
}

type Queue interface {
	GetQueue(ctx context.Context, channelID int64) ([]domain.QueueSlot, error)
	// SetQueue replaces all slots of the channel. Weekday/TimeOfDay are validated.
	SetQueue(ctx context.Context, channelID int64, slots []domain.QueueSlot) ([]domain.QueueSlot, error)
	// NextFreeSlot returns the next slot (UTC) with no queued target on that channel.
	NextFreeSlot(ctx context.Context, channelID int64) (time.Time, error)
}

type Labels interface {
	ListLabels(ctx context.Context) ([]domain.Label, error)
	CreateLabel(ctx context.Context, name, color string) (domain.Label, error)
	UpdateLabel(ctx context.Context, id int64, name, color string) (domain.Label, error)
	DeleteLabel(ctx context.Context, id int64) error
}

type CreateWebhookInput struct {
	URL    string   // validated through the SSRF guard
	Events []string // subset of domain.AllEvents; empty = all
	Secret string   // optional; generated when empty
}

type Webhooks interface {
	ListWebhooks(ctx context.Context) ([]domain.Webhook, error)
	// CreateWebhook returns the plaintext secret once (it is stored encrypted).
	CreateWebhook(ctx context.Context, in CreateWebhookInput) (wh domain.Webhook, secret string, err error)
	UpdateWebhook(ctx context.Context, id int64, url string, events []string, active bool) (domain.Webhook, error)
	DeleteWebhook(ctx context.Context, id int64) error
}

type Tokens interface {
	// CreateToken returns the plaintext token once; only its hash is stored.
	CreateToken(ctx context.Context, name string) (tok domain.APIToken, plaintext string, err error)
	ListTokens(ctx context.Context) ([]domain.APIToken, error)
	RevokeToken(ctx context.Context, id int64) error
	// AuthenticateToken validates a bearer token and records last_used_at.
	// It returns domain.ErrUnauthorized for unknown or revoked tokens.
	AuthenticateToken(ctx context.Context, plaintext string) (domain.APIToken, error)
}

// ReviewSettings is the review gate's part of the service contract: approve
// and reject held posts, and read/write the settings that control the gate.
type ReviewSettings interface {
	ApprovePost(ctx context.Context, id int64) (domain.Post, error)
	RejectPost(ctx context.Context, id int64, note string) (domain.Post, error)
	GetSetting(ctx context.Context, key string) (string, bool, error)
	SetSetting(ctx context.Context, key, value string) error
}

// Service is everything the front ends need.
type Service interface {
	Posts
	ReviewSettings
	Channels
	Media
	Queue
	Labels
	Webhooks
	Tokens
}

// EventSink receives domain events (post.created, ...). The webhook
// dispatcher implements it. Emit must not block on network I/O.
type EventSink interface {
	Emit(ctx context.Context, ev domain.Event)
}

// NopSink discards events.
type NopSink struct{}

func (NopSink) Emit(context.Context, domain.Event) {}
