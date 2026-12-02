package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// This file holds the queries the publishing scheduler uses to move
// post_targets through their life cycle. Every transition happens in a single
// transaction together with the recomputation of the post's aggregate status,
// and the claim is one atomic UPDATE, so two workers (goroutines or
// processes) can never take the same target.

// ClaimedTarget is a due target taken by a worker. Attempts already includes
// the attempt being made now.
type ClaimedTarget struct {
	TargetID     int64
	PostID       int64
	ChannelID    int64
	TextOverride *string
	Attempts     int
	PublishState string
}

// ClaimDueTargets atomically moves up to limit due targets from scheduled to
// publishing and returns them. A target is due when its status is scheduled,
// it has no external id yet (never re-send something already published) and
// next_attempt_at <= now. attempts is incremented at claim time so a crash
// during publishing still counts as an attempt.
func (s *Store) ClaimDueTargets(ctx context.Context, now time.Time, workerID string, limit int) ([]ClaimedTarget, error) {
	if limit <= 0 {
		return nil, nil
	}
	var out []ClaimedTarget
	err := s.WithTx(ctx, func(tx *Store) error {
		rows, err := tx.query(ctx, `
			UPDATE post_targets
			SET status = 'publishing', claimed_by = ?, claimed_at = ?, attempts = attempts + 1, updated_at = ?
			WHERE id IN (
				SELECT id FROM post_targets
				WHERE status = 'scheduled' AND external_id = ''
				  AND next_attempt_at IS NOT NULL AND next_attempt_at <= ?
				  AND post_id NOT IN (SELECT id FROM posts WHERE status IN ('pending_review','rejected'))
				ORDER BY next_attempt_at, id
				LIMIT ?)
			  AND status = 'scheduled'
			RETURNING id, post_id, channel_id, text_override, attempts, publish_state`,
			workerID, unix(now), unix(now), unix(now), limit)
		if err != nil {
			return fmt.Errorf("claim due targets: %w", err)
		}
		posts := map[int64]bool{}
		for rows.Next() {
			var c ClaimedTarget
			var override sql.NullString
			if err := rows.Scan(&c.TargetID, &c.PostID, &c.ChannelID, &override, &c.Attempts, &c.PublishState); err != nil {
				_ = rows.Close()
				return err
			}
			if override.Valid {
				v := override.String
				c.TextOverride = &v
			}
			out = append(out, c)
			posts[c.PostID] = true
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for id := range posts {
			if err := tx.RecomputePostStatus(ctx, nil, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// finishTarget runs one target transition and recomputes the post status in
// the same transaction. It returns the resulting post status.
func (s *Store) finishTarget(ctx context.Context, targetID int64, q string, args ...any) (postID int64, status domain.PostStatus, err error) {
	err = s.WithTx(ctx, func(tx *Store) error {
		res, err := tx.exec(ctx, q, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("target %d: %w", targetID, domain.ErrNotFound)
		}
		if err := tx.queryRow(ctx, `SELECT post_id FROM post_targets WHERE id = ?`, targetID).Scan(&postID); err != nil {
			return err
		}
		if err := tx.RecomputePostStatus(ctx, nil, postID); err != nil {
			return err
		}
		var st string
		if err := tx.queryRow(ctx, `SELECT status FROM posts WHERE id = ?`, postID).Scan(&st); err != nil {
			return err
		}
		status = domain.PostStatus(st)
		return nil
	})
	return postID, status, err
}

// CompleteTarget records a successful publication. It deliberately does not
// require the claim to still be held: if the lease expired but the network
// call succeeded, the external id must still be recorded so the target is
// never sent again.
func (s *Store) CompleteTarget(ctx context.Context, targetID int64, externalID, externalURL string, at time.Time) (int64, domain.PostStatus, error) {
	return s.finishTarget(ctx, targetID, `
		UPDATE post_targets
		SET status = 'published', external_id = ?, external_url = ?, published_at = ?, last_error = '',
		    next_attempt_at = NULL, claimed_by = '', claimed_at = NULL, publish_state = '', updated_at = ?
		WHERE id = ?`, externalID, externalURL, unix(at), unix(at), targetID)
}

// RetryTarget puts a publishing target back to scheduled for a later attempt
// and keeps the resumable state (an empty state leaves the stored one alone).
func (s *Store) RetryTarget(ctx context.Context, targetID int64, next, now time.Time, lastError, state string) (int64, domain.PostStatus, error) {
	return s.finishTarget(ctx, targetID, `
		UPDATE post_targets
		SET status = 'scheduled', next_attempt_at = ?, last_error = ?,
		    publish_state = CASE WHEN ? != '' THEN ? ELSE publish_state END,
		    claimed_by = '', claimed_at = NULL, updated_at = ?
		WHERE id = ? AND status = 'publishing'`, unix(next), lastError, state, state, unix(now), targetID)
}

// FailTarget marks a publishing target as failed for good.
func (s *Store) FailTarget(ctx context.Context, targetID int64, now time.Time, lastError, state string) (int64, domain.PostStatus, error) {
	return s.finishTarget(ctx, targetID, `
		UPDATE post_targets
		SET status = 'failed', next_attempt_at = NULL, last_error = ?,
		    publish_state = CASE WHEN ? != '' THEN ? ELSE publish_state END,
		    claimed_by = '', claimed_at = NULL, updated_at = ?
		WHERE id = ? AND status = 'publishing'`, lastError, state, state, unix(now), targetID)
}

// StaleTarget describes a target recovered from an expired claim.
type StaleTarget struct {
	TargetID int64
	PostID   int64
	Failed   bool // false = put back to scheduled (resumable)
}

// RecoverStaleTargets handles publishing targets whose claim is older than
// lease (the worker died). Re-sending is only safe when the network itself
// deduplicates it, so a target goes back to scheduled ONLY if it is an
// Instagram target with resumable container state (media_publish on an already
// published container is rejected by Meta, never duplicated) and it still has
// attempts left. Every other target is failed with an explicit message: for X
// and Facebook the state only records uploaded media, it says nothing about
// whether the final post call went through, so resuming could publish twice.
func (s *Store) RecoverStaleTargets(ctx context.Context, now time.Time, lease time.Duration, maxAttempts int) ([]StaleTarget, error) {
	var out []StaleTarget
	err := s.WithTx(ctx, func(tx *Store) error {
		rows, err := tx.query(ctx, `
			SELECT t.id, t.post_id, (t.publish_state != '' AND c.network IN ('instagram', 'threads') AND t.attempts < ?)
			FROM post_targets t JOIN channels c ON c.id = t.channel_id
			WHERE t.status = 'publishing' AND t.claimed_at IS NOT NULL AND t.claimed_at <= ?`,
			maxAttempts, unix(now.Add(-lease)))
		if err != nil {
			return err
		}
		for rows.Next() {
			var st StaleTarget
			var resumable bool
			if err := rows.Scan(&st.TargetID, &st.PostID, &resumable); err != nil {
				_ = rows.Close()
				return err
			}
			st.Failed = !resumable
			out = append(out, st)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, st := range out {
			if st.Failed {
				_, err = tx.exec(ctx, `UPDATE post_targets SET status = 'failed', next_attempt_at = NULL,
					last_error = 'interrupted while publishing; it may have been published, check the network before retrying',
					claimed_by = '', claimed_at = NULL, updated_at = ? WHERE id = ?`, unix(now), st.TargetID)
			} else {
				_, err = tx.exec(ctx, `UPDATE post_targets SET status = 'scheduled', next_attempt_at = ?,
					last_error = 'interrupted while publishing; resuming',
					claimed_by = '', claimed_at = NULL, updated_at = ? WHERE id = ?`, unix(now), unix(now), st.TargetID)
			}
			if err != nil {
				return err
			}
			if err := tx.RecomputePostStatus(ctx, nil, st.PostID); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

// InsertAuditEvent appends a small audit record (who/what/when).
func (s *Store) InsertAuditEvent(ctx context.Context, at time.Time, actor, action, subject, detail string) error {
	_, err := s.exec(ctx, `INSERT INTO audit_events (ts, actor, action, subject, detail) VALUES (?, ?, ?, ?, ?)`,
		unix(at), actor, action, subject, detail)
	return err
}

// PruneAuditEvents deletes audit records older than before so the table stays small.
func (s *Store) PruneAuditEvents(ctx context.Context, before time.Time) (int64, error) {
	res, err := s.exec(ctx, `DELETE FROM audit_events WHERE ts < ?`, unix(before))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// TargetState returns the persisted publish_state and claim owner of a target
// (used by tests and diagnostics).
func (s *Store) TargetState(ctx context.Context, targetID int64) (state, claimedBy string, err error) {
	err = s.queryRow(ctx, `SELECT publish_state, claimed_by FROM post_targets WHERE id = ?`, targetID).Scan(&state, &claimedBy)
	if errors.Is(err, sql.ErrNoRows) {
		err = domain.ErrNotFound
	}
	return state, claimedBy, err
}
