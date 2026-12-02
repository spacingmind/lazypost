package webhooks

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// SQLStore is the SQLite implementation of Store over the webhooks and
// webhook_deliveries tables.
type SQLStore struct {
	db *sql.DB
}

// NewSQLStore wraps an open database handle. The schema must include
// webhooks and webhook_deliveries (see db migrations).
func NewSQLStore(db *sql.DB) *SQLStore { return &SQLStore{db: db} }

// ListActiveWebhooksForEvent implements Store.
func (s *SQLStore) ListActiveWebhooksForEvent(ctx context.Context, event string) ([]WebhookRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, url, secret_enc
		FROM webhooks
		WHERE active = 1
		  AND (events = '*'
		       OR instr(',' || events || ',', ',' || ? || ',') > 0)
		ORDER BY id`, event)
	if err != nil {
		return nil, fmt.Errorf("webhooks: list active: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []WebhookRecord
	for rows.Next() {
		var rec WebhookRecord
		if err := rows.Scan(&rec.ID, &rec.URL, &rec.SecretEnc); err != nil {
			return nil, fmt.Errorf("webhooks: scan active: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("webhooks: list active: %w", err)
	}
	return out, nil
}

// InsertDelivery implements Store. The delivery is pending and due now.
func (s *SQLStore) InsertDelivery(ctx context.Context, webhookID int64, event string, payload []byte) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO webhook_deliveries (webhook_id, event, payload)
		VALUES (?, ?, ?)
		RETURNING id`, webhookID, event, string(payload)).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("webhooks: insert delivery: %w", err)
	}
	return id, nil
}

const claimLease = 2 * time.Minute

// ClaimDueDeliveries implements Store with a single atomic UPDATE ... RETURNING
// and a two minute lease expressed through next_attempt_at.
func (s *SQLStore) ClaimDueDeliveries(ctx context.Context, now time.Time, limit int) ([]Delivery, error) {
	if limit <= 0 {
		return nil, nil
	}
	nowUnix := now.Unix()
	leaseUntil := now.Add(claimLease).Unix()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("webhooks: claim begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
		UPDATE webhook_deliveries
		SET next_attempt_at = ?
		WHERE id IN (
			SELECT d.id
			FROM webhook_deliveries d
			JOIN webhooks w ON w.id = d.webhook_id
			WHERE d.status = 'pending'
			  AND d.next_attempt_at <= ?
			  AND w.active = 1
			ORDER BY d.next_attempt_at, d.id
			LIMIT ?
		)
		AND status = 'pending'
		AND next_attempt_at <= ?
		RETURNING id`, leaseUntil, nowUnix, limit, nowUnix)
	if err != nil {
		return nil, fmt.Errorf("webhooks: claim: %w", err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("webhooks: claim scan: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("webhooks: claim: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("webhooks: claim close: %w", err)
	}
	if len(ids) == 0 {
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("webhooks: claim commit: %w", err)
		}
		return nil, nil
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	query := "SELECT d.id, d.webhook_id, d.event, d.payload, d.attempts, w.url, w.secret_enc FROM webhook_deliveries d JOIN webhooks w ON w.id = d.webhook_id WHERE d.id IN (" + placeholders + ") ORDER BY d.id" //nolint:gosec // placeholders is a generated list of "?" markers, not user input.
	detailRows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("webhooks: claim details: %w", err)
	}
	var out []Delivery
	for detailRows.Next() {
		var d Delivery
		if err := detailRows.Scan(&d.ID, &d.WebhookID, &d.Event, &d.Payload, &d.Attempts, &d.URL, &d.SecretEnc); err != nil {
			_ = detailRows.Close()
			return nil, fmt.Errorf("webhooks: claim detail scan: %w", err)
		}
		out = append(out, d)
	}
	if err := detailRows.Err(); err != nil {
		_ = detailRows.Close()
		return nil, fmt.Errorf("webhooks: claim details: %w", err)
	}
	if err := detailRows.Close(); err != nil {
		return nil, fmt.Errorf("webhooks: claim detail close: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("webhooks: claim commit: %w", err)
	}
	return out, nil
}

// MarkDelivered implements Store.
func (s *SQLStore) MarkDelivered(ctx context.Context, id int64, statusCode int, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE webhook_deliveries
		SET status = 'delivered',
		    attempts = attempts + 1,
		    last_status_code = ?,
		    last_error = '',
		    delivered_at = ?,
		    next_attempt_at = ?
		WHERE id = ?`, statusCode, at.Unix(), at.Unix(), id)
	if err != nil {
		return fmt.Errorf("webhooks: mark delivered: %w", err)
	}
	return nil
}

// MarkRetry implements Store.
func (s *SQLStore) MarkRetry(ctx context.Context, id int64, attempts int, next time.Time, statusCode int, errMsg string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE webhook_deliveries
		SET status = 'pending',
		    attempts = ?,
		    next_attempt_at = ?,
		    last_status_code = ?,
		    last_error = ?
		WHERE id = ?`, attempts, next.Unix(), statusCode, errMsg, id)
	if err != nil {
		return fmt.Errorf("webhooks: mark retry: %w", err)
	}
	return nil
}

// MarkFailed implements Store.
func (s *SQLStore) MarkFailed(ctx context.Context, id int64, attempts int, statusCode int, errMsg string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE webhook_deliveries
		SET status = 'failed',
		    attempts = ?,
		    last_status_code = ?,
		    last_error = ?
		WHERE id = ?`, attempts, statusCode, errMsg, id)
	if err != nil {
		return fmt.Errorf("webhooks: mark failed: %w", err)
	}
	return nil
}
