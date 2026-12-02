package db

import (
	"context"
	"strings"

	"github.com/spacingmind/lazypost/internal/domain"
)

// Webhook repositories. The secret is stored as an AES-256-GCM blob the
// service seals with associated data "webhook" before passing it in here;
// the dispatcher reads the blob back through WebhookSecret and opens it with
// the same associated data. Events are stored comma-separated, '*' = all.

func scanWebhook(sc interface{ Scan(...any) error }) (domain.Webhook, error) {
	var (
		wh      domain.Webhook
		events  string
		active  int
		created int64
	)
	err := sc.Scan(&wh.ID, &wh.WorkspaceID, &wh.URL, &events, &active, &created)
	if err != nil {
		return domain.Webhook{}, err
	}
	if events == "*" {
		wh.Events = []string{"*"}
	} else if events != "" {
		wh.Events = strings.Split(events, ",")
	}
	wh.Active = active != 0
	wh.CreatedAt = timeFromUnix(created)
	return wh, nil
}

const webhookCols = `id, workspace_id, url, events, active, created_at`

// InsertWebhook stores a webhook with its already-encrypted secret blob.
func (s *Store) InsertWebhook(ctx context.Context, url string, secretEnc []byte, events string, active bool) (domain.Webhook, error) {
	res, err := s.exec(ctx, `INSERT INTO webhooks (workspace_id, url, secret_enc, events, active, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`, DefaultWorkspaceID, url, secretEnc, events, b2i(active), unix(nowUTC()))
	if err != nil {
		return domain.Webhook{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return domain.Webhook{}, err
	}
	wh, err := scanWebhook(s.queryRow(ctx, `SELECT `+webhookCols+` FROM webhooks WHERE id = ?`, id))
	return wh, err
}

// ListWebhooks returns all webhooks of the workspace ordered by id.
func (s *Store) ListWebhooks(ctx context.Context) ([]domain.Webhook, error) {
	rows, err := s.query(ctx, `SELECT `+webhookCols+` FROM webhooks WHERE workspace_id = ? ORDER BY id`, DefaultWorkspaceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []domain.Webhook
	for rows.Next() {
		wh, err := scanWebhook(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, wh)
	}
	return out, rows.Err()
}

// WebhookByID returns one webhook or domain.ErrNotFound.
func (s *Store) WebhookByID(ctx context.Context, id int64) (domain.Webhook, error) {
	wh, err := scanWebhook(s.queryRow(ctx, `SELECT `+webhookCols+` FROM webhooks WHERE id = ?`, id))
	return wh, notFound("get webhook", err)
}

// WebhookSecret returns the encrypted secret blob of a webhook (the
// dispatcher opens it with associated data "webhook").
func (s *Store) WebhookSecret(ctx context.Context, id int64) ([]byte, error) {
	var sec []byte
	err := s.queryRow(ctx, `SELECT secret_enc FROM webhooks WHERE id = ?`, id).Scan(&sec)
	if err != nil {
		return nil, notFound("webhook secret", err)
	}
	return sec, nil
}

// UpdateWebhook changes a webhook's url, event filter or active flag.
func (s *Store) UpdateWebhook(ctx context.Context, id int64, url, events string, active bool) (domain.Webhook, error) {
	if err := s.execAffected(ctx, "update webhook",
		`UPDATE webhooks SET url = ?, events = ?, active = ? WHERE id = ?`, url, events, b2i(active), id); err != nil {
		return domain.Webhook{}, err
	}
	return s.WebhookByID(ctx, id)
}

// DeleteWebhook removes the webhook; deliveries cascade.
func (s *Store) DeleteWebhook(ctx context.Context, id int64) error {
	return s.execAffected(ctx, "delete webhook", `DELETE FROM webhooks WHERE id = ?`, id)
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
