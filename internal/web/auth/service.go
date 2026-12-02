package auth

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"time"

	"github.com/spacingmind/lazypost/internal/config"
	lazypostcrypto "github.com/spacingmind/lazypost/internal/crypto"
)

const (
	// SessionTTL is the lifetime of a browser session.
	SessionTTL = 12 * time.Hour
	// sessionRefreshInterval is the minimum time between two sliding
	// extensions of a session's expiry.
	sessionRefreshInterval = time.Minute
	// adminUsername is the single admin account in v0.1.
	adminUsername = "admin"
	// defaultWorkspaceID is the workspace every v0.1 row belongs to.
	defaultWorkspaceID = 1
)

var (
	// ErrInvalidCredentials is returned for both unknown users and wrong
	// passwords so callers cannot distinguish the two.
	ErrInvalidCredentials = errors.New("invalid username or password")
	// ErrNoSession is returned when a session token is unknown, expired or
	// empty. Middleware treats every case the same way.
	ErrNoSession = errors.New("no valid session")
	// ErrSessionExpired is a kind of ErrNoSession for an expired session.
	ErrSessionExpired = fmt.Errorf("%w: expired", ErrNoSession)
)

// Session is the authenticated state attached to a request context.
type Session struct {
	UserID    int64
	Username  string
	CSRFToken string
	ExpiresAt time.Time
	// Refreshed is set by Lookup when it slid the expiry forward, so the
	// caller can re-issue the cookie with a fresh Max-Age.
	Refreshed bool
}

// Options configures a Service. Now and Logger are optional; HashParams may
// be shrunk in tests (production uses DefaultHashParams).
type Options struct {
	Now        func() time.Time
	HashParams HashParams
	Logger     *slog.Logger
}

// Service owns the admin password and browser sessions. It is safe for
// concurrent use: all state lives in SQLite.
type Service struct {
	db         *sql.DB
	cfg        *config.Config
	now        func() time.Time
	hashParams HashParams
	logger     *slog.Logger
	// verify is a seam that lets tests prove both known and unknown users
	// go through a password hash comparison. It is VerifyPassword in
	// production.
	verify func(encoded, password string) (bool, error)
	// hash is HashPassword in production; tests count calls to prove that
	// nothing is hashed at startup.
	hash func(password string, p HashParams) (string, error)

	dummyOnce sync.Once
	dummyHash string
}

// New builds a Service. Construction is cheap: no password is hashed here.
// The throwaway hash that Login compares against for unknown users (so that
// login timing does not reveal whether an account exists) is computed lazily,
// with the same parameters as real passwords, the first time it is needed.
func New(db *sql.DB, cfg *config.Config, opts Options) *Service {
	p := opts.HashParams
	if p == (HashParams{}) {
		p = DefaultHashParams
	}
	if p.KeyLen == 0 {
		p.KeyLen = 32
	}
	if validateParams(p) != nil {
		p = DefaultHashParams
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Service{
		db:         db,
		cfg:        cfg,
		now:        now,
		hashParams: p,
		logger:     logger,
		verify:     VerifyPassword,
		hash:       HashPassword,
	}
}

// dummy returns the hash used to equalize timing for unknown users.
func (s *Service) dummy() string {
	s.dummyOnce.Do(func() {
		h, err := s.hash("timing-equalization-placeholder", s.hashParams)
		if err != nil { // parameters were validated in New; unreachable in practice
			h = "$argon2id$v=19$m=32,t=1,p=1$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
		}
		s.dummyHash = h
	})
	return s.dummyHash
}

// SetPassword creates or updates the single admin user and invalidates every
// existing session. Passwords shorter than MinPasswordLength are rejected.
func (s *Service) SetPassword(ctx context.Context, password string) error {
	if len(password) < MinPasswordLength {
		return ErrPasswordTooShort
	}
	hash, err := s.hash(password, s.hashParams)
	if err != nil {
		return fmt.Errorf("auth: hash password: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("auth: begin set password: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var userID int64
	err = tx.QueryRowContext(ctx, `
		INSERT INTO users (workspace_id, username, password_hash)
		VALUES (?, ?, ?)
		ON CONFLICT(workspace_id, username) DO UPDATE SET password_hash = excluded.password_hash
		RETURNING id`, defaultWorkspaceID, adminUsername, hash).Scan(&userID)
	if err != nil {
		return fmt.Errorf("auth: save admin user: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sessions`); err != nil {
		return fmt.Errorf("auth: invalidate sessions: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("auth: commit set password: %w", err)
	}
	s.logger.Info("admin password set; all sessions invalidated", "user_id", userID)
	return nil
}

// HasPassword reports whether an admin password has been configured. The
// login page shows a setup notice until this returns true.
func (s *Service) HasPassword(ctx context.Context) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM users WHERE workspace_id=? AND username=?`,
		defaultWorkspaceID, adminUsername).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("auth: check password: %w", err)
	}
	return true, nil
}

// BootstrapFromConfig installs cfg.AdminPassword only when no admin user
// exists yet. It never overwrites a password and never logs the value.
func (s *Service) BootstrapFromConfig(ctx context.Context) error {
	if s.cfg == nil || s.cfg.AdminPassword == "" {
		return nil
	}
	has, err := s.HasPassword(ctx)
	if err != nil {
		return err
	}
	if has {
		return nil
	}
	if err := s.SetPassword(ctx, s.cfg.AdminPassword); err != nil {
		return fmt.Errorf("auth: bootstrap admin password: %w", err)
	}
	s.logger.Info("admin password initialized from LAZYPOST_ADMIN_PASSWORD")
	return nil
}

// Login verifies the credentials and starts a new session. The returned
// token is the raw cookie value; only its SHA-256 hash is stored.
func (s *Service) Login(ctx context.Context, username, password string) (string, Session, error) {
	var userID int64
	var stored string
	err := s.db.QueryRowContext(ctx, `SELECT id, password_hash FROM users
		WHERE workspace_id=? AND username=?`, defaultWorkspaceID, username).Scan(&userID, &stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", Session{}, fmt.Errorf("auth: lookup user: %w", err)
	}
	// Always run the same (expensive) verification even for unknown users.
	if errors.Is(err, sql.ErrNoRows) {
		stored = s.dummy()
	}
	ok, err := s.verify(stored, password)
	if err != nil {
		return "", Session{}, fmt.Errorf("auth: verify password: %w", err)
	}
	if !ok {
		return "", Session{}, ErrInvalidCredentials
	}

	token, err := NewRandomToken()
	if err != nil {
		return "", Session{}, fmt.Errorf("auth: generate session token: %w", err)
	}
	csrf, err := NewRandomToken()
	if err != nil {
		return "", Session{}, fmt.Errorf("auth: generate csrf token: %w", err)
	}
	now := s.now().UTC()
	expires := now.Add(SessionTTL)
	_, err = s.db.ExecContext(ctx, `INSERT INTO sessions (id, user_id, csrf_token, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)`, lazypostcrypto.HashToken(token), userID, csrf, now.Unix(), expires.Unix())
	if err != nil {
		return "", Session{}, fmt.Errorf("auth: create session: %w", err)
	}
	return token, Session{
		UserID:    userID,
		Username:  username,
		CSRFToken: csrf,
		ExpiresAt: expires,
	}, nil
}

// Lookup resolves a raw session token. Expired sessions are deleted. A
// session is extended to now+SessionTTL at most once per minute; the last
// extension point is recovered from expires_at-SessionTTL, so no extra
// schema column is needed.
func (s *Service) Lookup(ctx context.Context, token string) (Session, error) {
	if token == "" {
		return Session{}, ErrNoSession
	}
	id := lazypostcrypto.HashToken(token)
	var sess Session
	var expires int64
	err := s.db.QueryRowContext(ctx, `SELECT s.user_id, u.username, s.csrf_token, s.expires_at
		FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.id = ?`, id).
		Scan(&sess.UserID, &sess.Username, &sess.CSRFToken, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNoSession
	}
	if err != nil {
		return Session{}, fmt.Errorf("auth: lookup session: %w", err)
	}
	now := s.now().Unix()
	if now >= expires {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
		return Session{}, ErrSessionExpired
	}
	refreshAfter := expires - int64(SessionTTL/time.Second) + int64(sessionRefreshInterval/time.Second)
	if now >= refreshAfter {
		expires = now + int64(SessionTTL/time.Second)
		if _, err := s.db.ExecContext(ctx, `UPDATE sessions SET expires_at = ? WHERE id = ?`, expires, id); err != nil {
			return Session{}, fmt.Errorf("auth: refresh session: %w", err)
		}
		sess.Refreshed = true
	}
	sess.ExpiresAt = time.Unix(expires, 0).UTC()
	return sess, nil
}

// Logout deletes the session identified by its raw token. Unknown tokens are
// a no-op.
func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, lazypostcrypto.HashToken(token)); err != nil {
		return fmt.Errorf("auth: logout: %w", err)
	}
	return nil
}

// PurgeExpired removes expired sessions and returns the number deleted.
func (s *Service) PurgeExpired(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, s.now().Unix())
	if err != nil {
		return 0, fmt.Errorf("auth: purge sessions: %w", err)
	}
	return res.RowsAffected()
}

// NewRandomToken returns 32 random bytes encoded as unpadded base64url. It is
// used for session ids, CSRF tokens and the login double-submit cookie.
func NewRandomToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
