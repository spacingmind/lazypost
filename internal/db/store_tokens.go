package db

import (
	"context"
	"database/sql"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// API token repositories. Only the SHA-256 hash of a token is ever stored;
// the plaintext is returned to the user exactly once at creation.

func scanAPIToken(sc interface{ Scan(...any) error }) (domain.APIToken, error) {
	var (
		t       domain.APIToken
		lastUse sql.NullInt64
		created int64
		revoked sql.NullInt64
	)
	err := sc.Scan(&t.ID, &t.WorkspaceID, &t.Name, &t.Prefix, &lastUse, &created, &revoked)
	if err != nil {
		return domain.APIToken{}, err
	}
	t.LastUsedAt = timePtr(lastUse)
	t.CreatedAt = timeFromUnix(created)
	t.RevokedAt = timePtr(revoked)
	return t, nil
}

const tokenCols = `id, workspace_id, name, token_prefix, last_used_at, created_at, revoked_at` //nolint:gosec // column list, not a credential

// InsertAPIToken stores a new token by hash (crypto.HashToken of the
// plaintext) with its display prefix (the first characters of the plaintext).
func (s *Store) InsertAPIToken(ctx context.Context, name, prefix, hash string) (domain.APIToken, error) {
	res, err := s.exec(ctx, `INSERT INTO api_tokens (workspace_id, name, token_prefix, token_hash, created_at)
		VALUES (?, ?, ?, ?, ?)`, DefaultWorkspaceID, name, prefix, hash, unix(nowUTC()))
	if err != nil {
		return domain.APIToken{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return domain.APIToken{}, err
	}
	t, err := scanAPIToken(s.queryRow(ctx, `SELECT `+tokenCols+` FROM api_tokens WHERE id = ?`, id))
	return t, err
}

// TokenByHash looks a token up by the hash of its plaintext.
func (s *Store) TokenByHash(ctx context.Context, hash string) (domain.APIToken, error) {
	t, err := scanAPIToken(s.queryRow(ctx, `SELECT `+tokenCols+` FROM api_tokens WHERE token_hash = ?`, hash))
	return t, notFound("token by hash", err)
}

// ListTokens returns all tokens of the workspace, newest first.
func (s *Store) ListTokens(ctx context.Context) ([]domain.APIToken, error) {
	rows, err := s.query(ctx, `SELECT `+tokenCols+` FROM api_tokens WHERE workspace_id = ? ORDER BY id DESC`, DefaultWorkspaceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []domain.APIToken
	for rows.Next() {
		t, err := scanAPIToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// TouchToken records a successful authentication (last_used_at).
func (s *Store) TouchToken(ctx context.Context, id int64, at time.Time) error {
	return s.execAffected(ctx, "touch token", `UPDATE api_tokens SET last_used_at = ? WHERE id = ?`, unix(at), id)
}

// RevokeToken marks a token revoked; it can no longer authenticate.
func (s *Store) RevokeToken(ctx context.Context, id int64, at time.Time) error {
	return s.execAffected(ctx, "revoke token", `UPDATE api_tokens SET revoked_at = ? WHERE id = ?`, unix(at), id)
}
