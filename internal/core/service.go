package core

import (
	"context"
	"strconv"
	"time"

	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/domain"
)

// Engine implements the full core.Service contract on top of the SQLite
// store: posts with network-limit validation and the four scheduling modes,
// channels, media uploads, queue slots, labels, API tokens and webhooks.
type Engine struct {
	store   *db.Store
	box     *crypto.Box
	cfg     *config.Config
	sink    EventSink
	fetcher Fetcher

	// URLValidator, when set, additionally vetoes webhook targets and
	// imported media URLs before anything is fetched; it is wired to the
	// SSRF guard in the wiring sub-task. The basic http(s) scheme check
	// always runs.
	URLValidator func(string) error

	// now is the service clock, swappable in tests.
	now func() time.Time
}

// New builds the service. sink may be nil (events are discarded); fetcher
// may be nil (media import from URL returns an error until the SSRF client
// is wired in).
func New(store *db.Store, box *crypto.Box, cfg *config.Config, sink EventSink, fetcher Fetcher) *Engine {
	if sink == nil {
		sink = NopSink{}
	}
	return &Engine{store: store, box: box, cfg: cfg, sink: sink, fetcher: fetcher, now: time.Now}
}

// Compile-time contract check.
var _ Service = (*Engine)(nil)

func (s *Engine) emit(ctx context.Context, typ string, postID int64, data map[string]any) {
	s.sink.Emit(ctx, domain.Event{Type: typ, PostID: postID, At: s.now().UTC(), Data: data})
}

// validationErr builds a *domain.ValidationError from collected fields.
func validationErr(fields map[string]string) error {
	if len(fields) == 0 {
		return nil
	}
	return &domain.ValidationError{Fields: fields}
}

// channelLoc resolves a channel timezone, falling back to UTC when the
// stored name cannot be loaded (a broken clock is better than no posts).
func (s *Engine) channelLoc(tz string) *time.Location {
	if tz == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

// targetPlan is one validated (channel, effective text) pair plus the slot
// or instant the target is due at (nil = pending, for drafts).
type targetPlan struct {
	channel      domain.Channel
	text         string
	textOverride *string
	replyControl string
	nextAt       *time.Time
	// status, when set, overrides the pending/scheduled derivation (canceled
	// targets must stay canceled when a canceled post's target set changes).
	status *domain.TargetStatus
}

// planTargets is the validation half of post creation/update: it loads the
// channels and media, rejects unusable channels (missing, duplicate,
// disconnected or needs_reauth) and runs the per-network limits on every
// target's effective text. Violations land in fields under paths like
// "targets[0].text" and "media_ids[1]"; plans come back only when fields is
// empty (the caller checks).
func (s *Engine) planTargets(ctx context.Context, tx *db.Store, inputs []TargetInput, baseText string, mediaIDs []int64, fields map[string]string) ([]targetPlan, []domain.Media) {
	if len(inputs) == 0 {
		fields["targets"] = "at least one target channel is required"
		return nil, nil
	}

	// Media rows: every id must exist.
	var media []domain.Media
	seenMedia := map[int64]bool{}
	for i, id := range mediaIDs {
		if seenMedia[id] {
			fields[mediaField(i)] = "duplicate media id"
			continue
		}
		seenMedia[id] = true
		m, err := tx.MediaByID(ctx, id)
		if err != nil {
			fields[mediaField(i)] = "media not found"
			continue
		}
		media = append(media, m)
	}

	var plans []targetPlan
	seenChannel := map[int64]bool{}
	for i, in := range inputs {
		f := targetField(i)
		if in.ChannelID <= 0 {
			fields[f+".channel_id"] = "a valid channel id is required"
			continue
		}
		if seenChannel[in.ChannelID] {
			fields[f+".channel_id"] = "channel appears more than once in targets"
			continue
		}
		seenChannel[in.ChannelID] = true
		ch, err := tx.GetChannel(ctx, in.ChannelID)
		if err != nil {
			fields[f+".channel_id"] = "channel not found"
			continue
		}
		if ch.Status != domain.ChannelConnected {
			fields[f+".channel_id"] = "channel is " + string(ch.Status) + "; reconnect it before posting"
			continue
		}
		text := baseText
		if in.Text != nil {
			text = *in.Text
		}
		for k, msg := range domain.ValidateForNetwork(ch.Network, text, media) {
			fields[f+"."+k] = msg
		}
		if in.ReplyControl != "" {
			switch {
			case ch.Network != domain.NetworkThreads:
				fields[f+".reply_control"] = "reply_control is only supported on Threads channels"
			case !domain.ValidReplyControl(in.ReplyControl):
				fields[f+".reply_control"] = "reply_control must be everyone, accounts_you_follow or mentioned_only"
			}
		}
		plans = append(plans, targetPlan{channel: ch, text: text, textOverride: in.Text, replyControl: in.ReplyControl})
	}
	return plans, media
}

// checkLabels validates that every label id exists; duplicates are rejected.
func checkLabels(ctx context.Context, tx *db.Store, labelIDs []int64, fields map[string]string) {
	seen := map[int64]bool{}
	for i, id := range labelIDs {
		if seen[id] {
			fields[labelField(i)] = "duplicate label id"
			continue
		}
		seen[id] = true
		if _, err := tx.LabelByID(ctx, id); err != nil {
			fields[labelField(i)] = "label not found"
		}
	}
}

func targetField(i int) string { return "targets[" + itoa(i) + "]" }
func mediaField(i int) string  { return "media_ids[" + itoa(i) + "]" }
func labelField(i int) string  { return "label_ids[" + itoa(i) + "]" }
func itoa(i int) string        { return strconv.Itoa(i) }
