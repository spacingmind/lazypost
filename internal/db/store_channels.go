package db

import (
	"context"
	"database/sql"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// Channel repositories.
//
// Token blobs are AES-256-GCM ciphertexts; the Store never decrypts them.
// The associated data convention (documented here because the channel id is
// not known at insert time, so it cannot be part of the associated data):
//   - access token  -> associated data "channel-token"
//   - refresh token -> associated data "channel-refresh"
// Callers (OAuth connect, token refresh) seal with crypto.Box before saving
// and open with the same associated data after reading.

const channelCols = `id, workspace_id, network, display_name, handle, external_id, avatar_url,
	status, timezone, token_expires_at, meta_json, created_at, updated_at`

func scanChannel(sc interface{ Scan(...any) error }) (domain.Channel, error) {
	var (
		ch      domain.Channel
		network string
		status  string
		expires sql.NullInt64
		created int64
		updated int64
	)
	err := sc.Scan(&ch.ID, &ch.WorkspaceID, &network, &ch.DisplayName, &ch.Handle,
		&ch.ExternalID, &ch.AvatarURL, &status, &ch.Timezone, &expires, &ch.MetaJSON, &created, &updated)
	if err != nil {
		return domain.Channel{}, err
	}
	ch.Network = domain.Network(network)
	ch.Status = domain.ChannelStatus(status)
	ch.TokenExpiresAt = timePtr(expires)
	ch.CreatedAt = timeFromUnix(created)
	ch.UpdatedAt = timeFromUnix(updated)
	return ch, nil
}

// ListChannels returns all channels of the workspace, ordered by id.
func (s *Store) ListChannels(ctx context.Context) ([]domain.Channel, error) {
	rows, err := s.query(ctx, `SELECT `+channelCols+` FROM channels WHERE workspace_id = ? ORDER BY id`, DefaultWorkspaceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []domain.Channel
	for rows.Next() {
		ch, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, rows.Err()
}

// GetChannel returns one channel or domain.ErrNotFound.
func (s *Store) GetChannel(ctx context.Context, id int64) (domain.Channel, error) {
	ch, err := scanChannel(s.queryRow(ctx, `SELECT `+channelCols+` FROM channels WHERE id = ?`, id))
	return ch, notFound("get channel", err)
}

// SetChannelTimezone updates the channel's IANA timezone name.
func (s *Store) SetChannelTimezone(ctx context.Context, id int64, tz string) error {
	res, err := s.exec(ctx, `UPDATE channels SET timezone = ?, updated_at = ? WHERE id = ?`,
		tz, unix(nowUTC()), id)
	if err != nil {
		return err
	}
	return affected(res, "set channel timezone")
}

// SetChannelStatus updates the connection state (connected, needs_reauth, disconnected).
func (s *Store) SetChannelStatus(ctx context.Context, id int64, st domain.ChannelStatus) error {
	res, err := s.exec(ctx, `UPDATE channels SET status = ?, updated_at = ? WHERE id = ?`,
		string(st), unix(nowUTC()), id)
	if err != nil {
		return err
	}
	return affected(res, "set channel status")
}

// DisconnectChannel marks the channel disconnected and erases its stored
// credentials (both encrypted token blobs and the expiry), so nothing usable
// stays in the database or its backups after the user disconnects an account.
func (s *Store) DisconnectChannel(ctx context.Context, id int64) error {
	res, err := s.exec(ctx, `UPDATE channels SET status = 'disconnected',
		access_token_enc = NULL, refresh_token_enc = NULL, token_expires_at = NULL, updated_at = ?
		WHERE id = ?`, unix(nowUTC()), id)
	if err != nil {
		return err
	}
	return affected(res, "disconnect channel")
}

// UpsertChannel inserts or updates the channel identified by
// (workspace, network, external_id) — the key an OAuth exchange returns —
// with already-encrypted token blobs (see the package comment for the
// associated data convention) and returns the stored row. Reconnecting an
// existing channel resets it to status "connected".
func (s *Store) UpsertChannel(ctx context.Context, ch domain.Channel, accessEnc, refreshEnc []byte) (domain.Channel, error) {
	now := nowUTC()
	_, err := s.exec(ctx, `INSERT INTO channels
		(workspace_id, network, display_name, handle, external_id, avatar_url, status, timezone,
		 meta_json, access_token_enc, refresh_token_enc, token_expires_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (workspace_id, network, external_id) DO UPDATE SET
			display_name = excluded.display_name,
			handle = excluded.handle,
			avatar_url = excluded.avatar_url,
			status = 'connected',
			timezone = excluded.timezone,
			meta_json = excluded.meta_json,
			access_token_enc = excluded.access_token_enc,
			refresh_token_enc = excluded.refresh_token_enc,
			token_expires_at = excluded.token_expires_at,
			updated_at = excluded.updated_at`,
		DefaultWorkspaceID, string(ch.Network), ch.DisplayName, ch.Handle, ch.ExternalID, ch.AvatarURL,
		string(domain.ChannelConnected), orDefault(ch.Timezone, "UTC"), ch.MetaJSON,
		blobArg(accessEnc), blobArg(refreshEnc), unixArg(ch.TokenExpiresAt), unix(now), unix(now))
	if err != nil {
		return domain.Channel{}, err
	}
	return s.GetChannelByExternalID(ctx, string(ch.Network), ch.ExternalID)
}

// GetChannelByExternalID returns the channel for an OAuth external id.
func (s *Store) GetChannelByExternalID(ctx context.Context, network, externalID string) (domain.Channel, error) {
	ch, err := scanChannel(s.queryRow(ctx,
		`SELECT `+channelCols+` FROM channels WHERE workspace_id = ? AND network = ? AND external_id = ?`,
		DefaultWorkspaceID, network, externalID))
	return ch, notFound("get channel by external id", err)
}

// ChannelTokens returns the encrypted access and refresh token blobs and the
// token expiry (nil = does not expire) of one channel. The blobs are
// AES-256-GCM ciphertexts (see the package comment); the caller owns
// decryption with the crypto Box.
func (s *Store) ChannelTokens(ctx context.Context, id int64) (access, refresh []byte, expires *time.Time, err error) {
	var (
		accB, refB []byte
		expiresN   sql.NullInt64
	)
	err = s.queryRow(ctx, `SELECT access_token_enc, refresh_token_enc, token_expires_at FROM channels WHERE id = ?`, id).
		Scan(&accB, &refB, &expiresN)
	if err != nil {
		return nil, nil, nil, notFound("channel tokens", err)
	}
	return accB, refB, timePtr(expiresN), nil
}

// SaveChannelTokens replaces the encrypted token blobs (and expiry) of a channel.
func (s *Store) SaveChannelTokens(ctx context.Context, id int64, access, refresh []byte, expires *time.Time) error {
	res, err := s.exec(ctx,
		`UPDATE channels SET access_token_enc = ?, refresh_token_enc = ?, token_expires_at = ?, updated_at = ? WHERE id = ?`,
		blobArg(access), blobArg(refresh), unixArg(expires), unix(nowUTC()), id)
	if err != nil {
		return err
	}
	return affected(res, "save channel tokens")
}
