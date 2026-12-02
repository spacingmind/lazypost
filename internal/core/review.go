package core

import (
	"context"
	"fmt"

	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/domain"
)

// Setting keys stored in the settings table. review_required_for decides which
// sources need human approval. agent_can_approve allows REST and MCP callers
// to approve and reject held posts (off by default).
const (
	SettingReviewRequiredFor = "review_required_for"
	SettingAgentCanApprove   = "agent_can_approve"
)

// Values of review_required_for.
const (
	ReviewNone = "none" // nobody needs review
	ReviewAPI  = "api"  // default: REST API and MCP posts
	ReviewAll  = "all"  // every source, including the web UI
)

// Sources reported by the callers of CreatePost. An empty source means web.
const (
	SourceWeb = "web"
	SourceAPI = "api"
	SourceMCP = "mcp"
)

// reviewRequired reports whether a post from source must wait for approval.
// Missing keys and unknown values fall back to the default policy (api).
func (s *Engine) reviewRequired(ctx context.Context, tx *db.Store, source string) (bool, error) {
	value, _, err := tx.GetSetting(ctx, SettingReviewRequiredFor)
	if err != nil {
		return false, err
	}
	switch value {
	case ReviewNone:
		return false, nil
	case ReviewAll:
		return true, nil
	default: // "api", empty or unknown: the documented default
		if source == "" {
			source = SourceWeb
		}
		return source == SourceAPI || source == SourceMCP, nil
	}
}

// AgentCanApprove reports whether REST and MCP callers can review held posts.
// A missing or malformed setting leaves agent approval disabled.
func AgentCanApprove(ctx context.Context, settings ReviewSettings) (bool, error) {
	value, found, err := settings.GetSetting(ctx, SettingAgentCanApprove)
	return err == nil && found && value == "true", err
}

// GetSetting returns a stored setting. found is false for an unknown key.
func (s *Engine) GetSetting(ctx context.Context, key string) (string, bool, error) {
	return s.store.GetSetting(ctx, key)
}

// SetSetting inserts or replaces a stored setting. Known keys are validated so
// a typo cannot silently disable the review gate.
func (s *Engine) SetSetting(ctx context.Context, key, value string) error {
	switch key {
	case SettingReviewRequiredFor:
		if value != ReviewNone && value != ReviewAPI && value != ReviewAll {
			return domain.NewValidationError("value", "review_required_for must be none, api or all")
		}
	case SettingAgentCanApprove:
		if value != "true" && value != "false" {
			return domain.NewValidationError("value", "agent_can_approve must be true or false")
		}
	}
	return s.store.SetSetting(ctx, key, value)
}

// ApprovePost releases a post held for review. Only a pending_review post can
// be approved; the requested mode decides whether it becomes queued or
// scheduled again. The original scheduled_at and every target next_attempt_at
// are kept, so a "publish now" post is due immediately and a queue post keeps
// its slot. Emits post.approved and post.scheduled; audits post.approved.
func (s *Engine) ApprovePost(ctx context.Context, id int64) (domain.Post, error) {
	var post domain.Post
	err := s.store.WithTx(ctx, func(tx *db.Store) error {
		status, mode, _, err := tx.ReviewState(ctx, id)
		if err != nil {
			return err
		}
		if status != domain.PostPendingReview {
			return fmt.Errorf("post %d is %s, not pending_review: %w", id, status, domain.ErrConflict)
		}
		approved := domain.PostScheduled
		if mode == string(ModeQueue) {
			approved = domain.PostQueued
		}
		if err := tx.SetApprovedStatus(ctx, id, approved); err != nil {
			return err
		}
		// The status is no longer pending_review, so recomputation can safely
		// confirm the scheduled targets without undoing the approval.
		if err := tx.RecomputePostStatus(ctx, nil, id); err != nil {
			return err
		}
		if err := tx.InsertAuditEvent(ctx, s.now().UTC(), "core", "post.approved",
			fmt.Sprintf("post:%d", id), ""); err != nil {
			return err
		}
		post, err = tx.PostByID(ctx, id)
		return err
	})
	if err != nil {
		return domain.Post{}, err
	}
	s.emit(ctx, domain.EventPostApproved, post.ID, map[string]any{"status": string(post.Status)})
	s.emitScheduled(ctx, post)
	return post, nil
}

// RejectPost rejects a post held for review and frees the queue slot it took:
// its scheduled targets go back to pending with no next_attempt_at. Only a
// pending_review post can be rejected. Emits post.rejected and audits it.
func (s *Engine) RejectPost(ctx context.Context, id int64, note string) (domain.Post, error) {
	var post domain.Post
	err := s.store.WithTx(ctx, func(tx *db.Store) error {
		status, _, _, err := tx.ReviewState(ctx, id)
		if err != nil {
			return err
		}
		if status != domain.PostPendingReview {
			return fmt.Errorf("post %d is %s, not pending_review: %w", id, status, domain.ErrConflict)
		}
		if err := tx.SetRejected(ctx, id, note); err != nil {
			return err
		}
		if _, err := tx.ReleaseReviewTargets(ctx, id); err != nil {
			return err
		}
		if err := tx.InsertAuditEvent(ctx, s.now().UTC(), "core", "post.rejected",
			fmt.Sprintf("post:%d", id), note); err != nil {
			return err
		}
		post, err = tx.PostByID(ctx, id)
		return err
	})
	if err != nil {
		return domain.Post{}, err
	}
	s.emit(ctx, domain.EventPostRejected, post.ID, map[string]any{"status": string(post.Status), "note": note})
	return post, nil
}
