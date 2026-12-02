package db

import (
	"context"
	"database/sql"
	"time"
)

// Pending OAuth authorizations. The verifier blob is AES-256-GCM ciphertext
// sealed by the web layer with associated data "oauth-verifier"; the Store
// never decrypts it. States are short lived and single use: the callback
// consumes one with an atomic DELETE ... RETURNING so a replay cannot succeed.

// OAuthState is a consumed, still-valid authorization attempt.
type OAuthState struct {
	State       string
	Network     string
	VerifierEnc []byte // nil when the connector does not use PKCE
	ExpiresAt   time.Time
}

// InsertOAuthState stores a new state (and optional encrypted PKCE verifier).
func (s *Store) InsertOAuthState(ctx context.Context, state, network string, verifierEnc []byte, expires time.Time) error {
	_, err := s.exec(ctx, `INSERT INTO oauth_states
		(state, workspace_id, network, code_verifier_enc, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		state, DefaultWorkspaceID, network, blobArg(verifierEnc), unix(nowUTC()), unix(expires))
	return err
}

// ConsumeOAuthState deletes the row in one statement and returns it only if
// it was still valid at now. Expired rows are deleted too, so replaying or
// using a stale link can never succeed. Missing, expired and already-consumed
// states all map to domain.ErrNotFound.
func (s *Store) ConsumeOAuthState(ctx context.Context, state string, now time.Time) (OAuthState, error) {
	var (
		st      OAuthState
		blob    []byte
		expires int64
		live    bool
	)
	err := s.queryRow(ctx, `DELETE FROM oauth_states
		WHERE state = ?
		RETURNING state, network, code_verifier_enc, expires_at, expires_at > ?`, state, unix(now)).
		Scan(&st.State, &st.Network, &blob, &expires, &live)
	if err != nil {
		return OAuthState{}, notFound("consume oauth state", err)
	}
	if !live {
		return OAuthState{}, notFound("consume oauth state", sql.ErrNoRows)
	}
	st.VerifierEnc = blob
	st.ExpiresAt = timeFromUnix(expires)
	return st, nil
}

// PurgeExpiredOAuthStates removes states that can no longer be used. The web
// layer calls it opportunistically when starting a new authorization.
func (s *Store) PurgeExpiredOAuthStates(ctx context.Context, now time.Time) error {
	_, err := s.exec(ctx, `DELETE FROM oauth_states WHERE expires_at <= ?`, unix(now))
	return err
}
