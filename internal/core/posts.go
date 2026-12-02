package core

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/queue"
)

// Posts: create in draft/now/schedule/queue modes, update, list, cancel,
// delete, retry. Every write happens in one transaction; validation problems
// come back as *domain.ValidationError with field paths like
// "targets[0].text" or "scheduled_at".

// scheduleWindow is how far in the past a scheduled time is still accepted
// (clock skew between client and server).
const scheduleWindow = time.Minute

// CreatePost validates and creates a post. Mode now sets scheduled_at to the
// current instant; mode schedule requires a future-ish time (up to one minute
// in the past is tolerated); mode queue assigns, per target channel, the next
// free slot in the channel timezone (a channel without slots is a validation
// error). An idempotency key that already exists returns the earlier post
// unchanged. Depending on Source and review_required_for, a non-draft post may
// be held as pending_review (with its schedule already assigned): it then emits
// post.pending_review instead of post.scheduled. Otherwise it emits
// post.created and post.scheduled when scheduled, queued or published-now.
func (s *Engine) CreatePost(ctx context.Context, in CreatePostInput) (domain.Post, error) {
	mode := in.Mode
	if mode == "" {
		mode = ModeDraft
	}
	var (
		post       domain.Post
		idem       bool
		scheduling bool
		gated      bool
	)
	err := s.store.WithTx(ctx, func(tx *db.Store) error {
		if in.IdempotencyKey != "" {
			existing, found, err := tx.PostByIdempotencyKey(ctx, in.IdempotencyKey)
			if err != nil {
				return err
			}
			if found {
				post = existing
				idem = true
				return nil
			}
		}

		fields := map[string]string{}
		switch mode {
		case ModeDraft, ModeNow, ModeSchedule, ModeQueue:
		default:
			fields["mode"] = "unknown mode " + string(mode) + " (want draft, now, schedule or queue)"
			return validationErr(fields)
		}
		plans, _ := s.planTargets(ctx, tx, in.Targets, in.Text, in.MediaIDs, fields)
		checkLabels(ctx, tx, in.LabelIDs, fields)

		now := s.now().UTC()
		var scheduledAt *time.Time
		switch mode {
		case ModeDraft:
			// Targets stay pending; no scheduled_at.
		case ModeNow:
			t := now
			scheduledAt = &t
			for i := range plans {
				plans[i].nextAt = &t
			}
		case ModeSchedule:
			if in.ScheduledAt == nil {
				fields["scheduled_at"] = "required for mode \"schedule\""
				break
			}
			if in.ScheduledAt.Before(now.Add(-scheduleWindow)) {
				fields["scheduled_at"] = "must be in the future (up to one minute in the past is tolerated)"
				break
			}
			at := in.ScheduledAt.UTC()
			scheduledAt = &at
			for i := range plans {
				plans[i].nextAt = &at
			}
		case ModeQueue:
			s.schedulePlansFromSlots(ctx, tx, 0, plans, now, fields)
			for _, p := range plans {
				if p.nextAt != nil && (scheduledAt == nil || p.nextAt.Before(*scheduledAt)) {
					at := *p.nextAt
					scheduledAt = &at
				}
			}
		}
		if err := validationErr(fields); err != nil {
			return err
		}

		// Drafts are always saved as drafts; the other modes may be held for
		// review depending on the source and the review_required_for setting.
		if mode != ModeDraft {
			needReview, reviewErr := s.reviewRequired(ctx, tx, in.Source)
			if reviewErr != nil {
				return reviewErr
			}
			gated = needReview
		}

		post = domain.Post{
			WorkspaceID:    db.DefaultWorkspaceID,
			Status:         statusForMode(mode),
			BaseText:       in.Text,
			ScheduledAt:    scheduledAt,
			IdempotencyKey: in.IdempotencyKey,
		}
		if err := tx.InsertPost(ctx, &post); err != nil {
			return err
		}
		targets := plansToTargets(post.ID, plans)
		if err := tx.InsertTargets(ctx, post.ID, targets); err != nil {
			return err
		}
		if err := tx.ReplacePostMedia(ctx, post.ID, in.MediaIDs); err != nil {
			return err
		}
		if err := tx.SetPostLabels(ctx, post.ID, in.LabelIDs); err != nil {
			return err
		}
		if gated {
			// Keep the schedule and the occupied queue slots assigned above;
			// only the aggregate status and the requested mode change.
			if err := tx.SetPendingReview(ctx, post.ID, string(mode)); err != nil {
				return err
			}
		}
		scheduling = mode != ModeDraft
		full, err := tx.PostByID(ctx, post.ID)
		if err != nil {
			return err
		}
		post = full
		return nil
	})
	if err != nil {
		return domain.Post{}, err
	}
	if !idem {
		s.emit(ctx, domain.EventPostCreated, post.ID, map[string]any{"status": string(post.Status)})
		switch {
		case gated:
			s.emit(ctx, domain.EventPostPendingReview, post.ID, map[string]any{"status": string(post.Status)})
		case scheduling:
			s.emitScheduled(ctx, post)
		}
	}
	return post, nil
}

// UpdatePost replaces editable fields of a post that has nothing published or
// publishing (else domain.ErrConflict). Nil pointers keep a field; non-nil
// Targets/MediaIDs/LabelIDs replace the whole set. A Mode re-applies
// scheduling; without one, passing ScheduledAt reschedules the kept targets.
func (s *Engine) UpdatePost(ctx context.Context, id int64, in UpdatePostInput) (domain.Post, error) {
	var (
		post        domain.Post
		rescheduled bool
		gated       bool
	)
	err := s.store.WithTx(ctx, func(tx *db.Store) error {
		cur, err := tx.PostByID(ctx, id)
		if err != nil {
			return err
		}
		for _, t := range cur.Targets {
			if t.Status == domain.TargetPublishing || t.Status == domain.TargetPublished {
				return fmt.Errorf("post %d has a published or publishing target: %w", id, domain.ErrConflict)
			}
		}

		text := cur.BaseText
		if in.Text != nil {
			text = *in.Text
		}
		inputs := make([]TargetInput, len(cur.Targets))
		for i, t := range cur.Targets {
			inputs[i] = TargetInput{ChannelID: t.ChannelID, Text: t.TextOverride, ReplyControl: t.ReplyControl}
		}
		if in.Targets != nil {
			inputs = *in.Targets
		}
		mediaIDs := make([]int64, len(cur.Media))
		for i, m := range cur.Media {
			mediaIDs[i] = m.ID
		}
		if in.MediaIDs != nil {
			mediaIDs = *in.MediaIDs
		}
		labelIDs := make([]int64, len(cur.Labels))
		for i, l := range cur.Labels {
			labelIDs[i] = l.ID
		}
		if in.LabelIDs != nil {
			labelIDs = *in.LabelIDs
		}

		fields := map[string]string{}
		plans, _ := s.planTargets(ctx, tx, inputs, text, mediaIDs, fields)
		checkLabels(ctx, tx, labelIDs, fields)

		now := s.now().UTC()
		scheduledAt := cur.ScheduledAt
		if in.ScheduledAt != nil {
			scheduledAt = in.ScheduledAt
		}

		if in.Mode != nil {
			switch *in.Mode {
			case ModeDraft:
				scheduledAt = nil
			case ModeNow:
				at := now
				scheduledAt = &at
				for i := range plans {
					plans[i].nextAt = &at
				}
			case ModeSchedule:
				if scheduledAt == nil {
					fields["scheduled_at"] = "required for mode \"schedule\""
					break
				}
				if in.ScheduledAt != nil && in.ScheduledAt.Before(now.Add(-scheduleWindow)) {
					fields["scheduled_at"] = "must be in the future (up to one minute in the past is tolerated)"
					break
				}
				at := scheduledAt.UTC()
				scheduledAt = &at
				for i := range plans {
					plans[i].nextAt = &at
				}
			case ModeQueue:
				s.schedulePlansFromSlots(ctx, tx, id, plans, now, fields)
				scheduledAt = earliest(plans)
			default:
				fields["mode"] = "unknown mode " + string(*in.Mode) + " (want draft, now, schedule or queue)"
			}
		} else if in.ScheduledAt != nil {
			// Rescheduling the post as-is at a new time: the post stops
			// being queue-assigned and becomes an ordinary scheduled post.
			if in.ScheduledAt.Before(now.Add(-scheduleWindow)) {
				fields["scheduled_at"] = "must be in the future (up to one minute in the past is tolerated)"
			} else {
				at := in.ScheduledAt.UTC()
				scheduledAt = &at
				for i := range plans {
					plans[i].nextAt = &at
				}
			}
		} else if in.Targets != nil {
			// New target set inherits the post's current scheduling.
			switch cur.Status {
			case domain.PostScheduled:
				if scheduledAt != nil {
					at := scheduledAt.UTC()
					for i := range plans {
						plans[i].nextAt = &at
					}
				}
			case domain.PostQueued:
				s.schedulePlansFromSlots(ctx, tx, id, plans, now, fields)
				scheduledAt = earliest(plans)
			case domain.PostPendingReview:
				// A held post keeps its requested mode: the new targets take
				// the same time or queue slot so approval still works.
				_, requested, _, rerr := tx.ReviewState(ctx, id)
				if rerr != nil {
					return rerr
				}
				if requested == string(ModeQueue) {
					s.schedulePlansFromSlots(ctx, tx, id, plans, now, fields)
					scheduledAt = earliest(plans)
				} else if scheduledAt != nil {
					at := scheduledAt.UTC()
					for i := range plans {
						plans[i].nextAt = &at
					}
				}
			case domain.PostDraft, domain.PostFailed:
				// Content edits on a draft or failed post leave targets pending;
				// the user re-schedules explicitly.
			case domain.PostCanceled:
				for i := range plans {
					st := domain.TargetCanceled
					plans[i].status = &st
				}
			}
		}
		if err := validationErr(fields); err != nil {
			return err
		}

		if err := tx.UpdatePostText(ctx, id, text); err != nil {
			return err
		}
		if err := tx.SetPostScheduledAt(ctx, id, scheduledAt); err != nil {
			return err
		}
		if in.Targets != nil || in.Mode != nil || in.ScheduledAt != nil {
			if err := tx.ReplaceTargets(ctx, id, plansToTargets(id, plans)); err != nil {
				return err
			}
		}
		if in.MediaIDs != nil {
			if err := tx.ReplacePostMedia(ctx, id, mediaIDs); err != nil {
				return err
			}
		}
		if in.LabelIDs != nil {
			if err := tx.SetPostLabels(ctx, id, labelIDs); err != nil {
				return err
			}
		}
		// The scheduling modes set the aggregate directly; an explicit
		// ScheduledAt turns the post into an ordinary scheduled post;
		// target-level edits recompute it.
		switch {
		case in.Mode != nil:
			if err := tx.SetPostStatus(ctx, id, statusForMode(*in.Mode)); err != nil {
				return err
			}
		case in.ScheduledAt != nil && scheduledAt != nil:
			if err := tx.SetPostStatus(ctx, id, domain.PostScheduled); err != nil {
				return err
			}
		default:
			if err := tx.RecomputePostStatus(ctx, nil, id); err != nil {
				return err
			}
		}
		rescheduled = in.Mode != nil && *in.Mode != ModeDraft || in.ScheduledAt != nil
		// A draft (or any post) that API/MCP puts on the schedule goes through
		// the same review gate as a post created already scheduled.
		// Editing the content of a post that is already live (approved or
		// created without review) must not let new, unreviewed text reach the
		// network, so such an edit goes back to review as well.
		contentEdit := in.Text != nil || in.Targets != nil || in.MediaIDs != nil
		wasLive := cur.Status == domain.PostScheduled || cur.Status == domain.PostQueued
		reEdit := in.Mode == nil && in.ScheduledAt == nil && contentEdit && wasLive
		if in.Mode != nil && *in.Mode != ModeDraft || in.Mode == nil && in.ScheduledAt != nil && scheduledAt != nil || reEdit {
			needReview, reviewErr := s.reviewRequired(ctx, tx, in.Source)
			if reviewErr != nil {
				return reviewErr
			}
			if needReview {
				requested := string(ModeSchedule)
				if in.Mode != nil {
					requested = string(*in.Mode)
				} else if reEdit && cur.Status == domain.PostQueued {
					requested = string(ModeQueue)
				}
				if err := tx.SetPendingReview(ctx, id, requested); err != nil {
					return err
				}
				gated = true
			}
		}
		full, err := tx.PostByID(ctx, id)
		if err != nil {
			return err
		}
		post = full
		return nil
	})
	if err != nil {
		return domain.Post{}, err
	}
	switch {
	case gated:
		s.emit(ctx, domain.EventPostPendingReview, post.ID, map[string]any{"status": string(post.Status)})
	case rescheduled && post.ScheduledAt != nil:
		s.emitScheduled(ctx, post)
	}
	return post, nil
}

func (s *Engine) emitScheduled(ctx context.Context, p domain.Post) {
	data := map[string]any{"status": string(p.Status)}
	if p.ScheduledAt != nil {
		data["scheduled_at"] = p.ScheduledAt.Unix()
	}
	s.emit(ctx, domain.EventPostScheduled, p.ID, data)
}

// GetPost returns the post with targets, media and labels.
func (s *Engine) GetPost(ctx context.Context, id int64) (domain.Post, error) {
	return s.store.PostByID(ctx, id)
}

// ListPosts returns one page of posts. Limit defaults to 50 (max 200); a
// calendar From/To range switches the order to scheduled_at ascending.
func (s *Engine) ListPosts(ctx context.Context, f ListPostsFilter) (PostPage, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	pf := db.PostFilter{
		Statuses:  f.Statuses,
		ChannelID: f.ChannelID,
		LabelID:   f.LabelID,
		From:      f.From,
		To:        f.To,
		Limit:     limit,
		Calendar:  f.From != nil || f.To != nil,
	}
	if f.Cursor != "" {
		c, err := db.DecodePostCursor(f.Cursor)
		if err != nil {
			return PostPage{}, domain.NewValidationError("cursor", "invalid list cursor")
		}
		pf.Cursor = &c
	}
	posts, next, err := s.store.ListPosts(ctx, pf)
	if err != nil {
		return PostPage{}, err
	}
	return PostPage{Posts: posts, NextCursor: next}, nil
}

// DeletePost removes a post that is not being published (targets cascade).
// Emits post.deleted.
func (s *Engine) DeletePost(ctx context.Context, id int64) error {
	err := s.store.WithTx(ctx, func(tx *db.Store) error {
		cur, err := tx.PostByID(ctx, id)
		if err != nil {
			return err
		}
		for _, t := range cur.Targets {
			if t.Status == domain.TargetPublishing {
				return fmt.Errorf("post %d is being published: %w", id, domain.ErrConflict)
			}
		}
		return tx.DeletePost(ctx, id)
	})
	if err != nil {
		return err
	}
	s.emit(ctx, domain.EventPostDeleted, id, map[string]any{})
	return nil
}

// CancelPost cancels every pending or scheduled target; published and
// publishing targets are untouched, and failed targets keep their state.
func (s *Engine) CancelPost(ctx context.Context, id int64) (domain.Post, error) {
	err := s.store.WithTx(ctx, func(tx *db.Store) error {
		if _, err := tx.PostByID(ctx, id); err != nil {
			return err
		}
		if _, err := tx.CancelNotPublishedTargets(ctx, id); err != nil {
			return err
		}
		// A post held for review is canceled for good: leaving it in
		// pending_review would let a later approval schedule canceled targets.
		if status, _, _, err := tx.ReviewState(ctx, id); err != nil {
			return err
		} else if status == domain.PostPendingReview {
			if err := tx.SetPostStatus(ctx, id, domain.PostCanceled); err != nil {
				return err
			}
		}
		return tx.RecomputePostStatus(ctx, nil, id)
	})
	if err != nil {
		return domain.Post{}, err
	}
	return s.GetPost(ctx, id)
}

// RetryFailedTargets re-queues failed targets for an immediate retry
// (next_attempt_at = now, attempts and last_error kept). The aggregate
// status stays as-is until the scheduler picks the targets up again —
// RecomputePostStatus keeps a scheduled remainder untouched by design.
func (s *Engine) RetryFailedTargets(ctx context.Context, id int64) (domain.Post, error) {
	err := s.store.WithTx(ctx, func(tx *db.Store) error {
		if _, err := tx.PostByID(ctx, id); err != nil {
			return err
		}
		if _, err := tx.RetryFailedTargets(ctx, id, s.now().UTC()); err != nil {
			return err
		}
		return tx.RecomputePostStatus(ctx, nil, id)
	})
	if err != nil {
		return domain.Post{}, err
	}
	return s.GetPost(ctx, id)
}

// schedulePlansFromSlots assigns each plan the next free queue slot of its
// channel (in the channel timezone); a channel without slots (or without a
// free one) is a validation error on that target. ownPostID (0 = none) is a
// post being edited: its own scheduled slots do not count as taken.
func (s *Engine) schedulePlansFromSlots(ctx context.Context, tx *db.Store, ownPostID int64, plans []targetPlan, after time.Time, fields map[string]string) {
	for i := range plans {
		f := targetField(i) + ".channel_id"
		slots, err := tx.ListQueueSlots(ctx, plans[i].channel.ID)
		if err != nil {
			fields[f] = "queue slots could not be read"
			continue
		}
		if len(slots) == 0 {
			fields[f] = "channel has no queue slots configured"
			continue
		}
		loc := s.channelLoc(plans[i].channel.Timezone)
		channelID := plans[i].channel.ID
		t, ok := queue.NextSlot(slots, loc, after, func(t time.Time) bool {
			taken, err := tx.HasScheduledTargetAtExcept(ctx, channelID, t, ownPostID)
			return err == nil && taken
		})
		if !ok {
			fields[f] = "no free queue slot within 366 days"
			continue
		}
		at := t.UTC()
		plans[i].nextAt = &at
	}
}

func plansToTargets(postID int64, plans []targetPlan) []domain.Target {
	targets := make([]domain.Target, len(plans))
	for i, p := range plans {
		st := domain.TargetPending
		if p.nextAt != nil {
			st = domain.TargetScheduled
		}
		if p.status != nil {
			st = *p.status
		}
		targets[i] = domain.Target{
			PostID:        postID,
			ChannelID:     p.channel.ID,
			TextOverride:  p.textOverride,
			ReplyControl:  p.replyControl,
			Status:        st,
			NextAttemptAt: p.nextAt,
		}
	}
	return targets
}

func statusForMode(mode PostMode) domain.PostStatus {
	switch mode {
	case ModeDraft:
		return domain.PostDraft
	case ModeQueue:
		return domain.PostQueued
	default:
		// now and schedule both hand the post to the scheduler.
		return domain.PostScheduled
	}
}

func earliest(plans []targetPlan) *time.Time {
	var best *time.Time
	for i := range plans {
		if plans[i].nextAt == nil {
			continue
		}
		if best == nil || plans[i].nextAt.Before(*best) {
			at := *plans[i].nextAt
			best = &at
		}
	}
	return best
}

// IsConflict reports whether err is the domain conflict sentinel.
func IsConflict(err error) bool { return errors.Is(err, domain.ErrConflict) }
