package auth

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/db"
)

var testStart = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type testEnv struct {
	svc *Service
	db  *sql.DB
	cfg *config.Config
	clk *fakeClock
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	ctx := context.Background()
	if _, err := db.Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{BaseURL: "http://localhost:8080"}
	clk := &fakeClock{t: testStart}
	svc := New(d, cfg, Options{Now: clk.Now, HashParams: testHashParams})
	return &testEnv{svc: svc, db: d, cfg: cfg, clk: clk}
}

func TestPasswordTooShortRejected(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	if err := e.svc.SetPassword(ctx, "short"); !errors.Is(err, ErrPasswordTooShort) {
		t.Fatalf("short password must be rejected: %v", err)
	}
	has, err := e.svc.HasPassword(ctx)
	if err != nil || has {
		t.Fatalf("no password should have been stored: has=%v err=%v", has, err)
	}
	if err := e.svc.SetPassword(ctx, "twelve chars!"); err != nil {
		t.Fatalf("exactly-minimum password must be accepted: %v", err)
	}
	has, err = e.svc.HasPassword(ctx)
	if err != nil || !has {
		t.Fatalf("password should have been stored: has=%v err=%v", has, err)
	}
}

func TestBootstrapFromConfigOnlyOnce(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	const first = "first-bootstrap-password"
	e.cfg.AdminPassword = first
	if err := e.svc.BootstrapFromConfig(ctx); err != nil {
		t.Fatal(err)
	}
	// A second bootstrap with a different value must not overwrite it.
	e.cfg.AdminPassword = "second-bootstrap-password"
	if err := e.svc.BootstrapFromConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.svc.Login(ctx, adminUsername, first); err != nil {
		t.Fatalf("original bootstrapped password must still work: %v", err)
	}
	if _, _, err := e.svc.Login(ctx, adminUsername, "second-bootstrap-password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("bootstrap must never overwrite an existing password: %v", err)
	}
	// No password in config is a no-op even when no user exists.
	other := newTestEnv(t)
	if err := other.svc.BootstrapFromConfig(ctx); err != nil {
		t.Fatal(err)
	}
	has, err := other.svc.HasPassword(ctx)
	if err != nil || has {
		t.Fatalf("empty config password must not create a user: has=%v err=%v", has, err)
	}
}

func TestLoginDoesNotEnumerateUsers(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	if err := e.svc.SetPassword(ctx, "a-long-enough-password"); err != nil {
		t.Fatal(err)
	}
	// Replace the hash comparison with a counting stub so the test is
	// deterministic: both paths must perform exactly one comparison.
	type call struct{ hash, password string }
	var calls []call
	e.svc.verify = func(hash, password string) (bool, error) {
		calls = append(calls, call{hash, password})
		return false, nil
	}
	_, _, errUnknown := e.svc.Login(ctx, "does-not-exist", "whatever password")
	_, _, errKnown := e.svc.Login(ctx, adminUsername, "whatever password")
	if len(calls) != 2 {
		t.Fatalf("both logins must run a hash comparison, got %d calls", len(calls))
	}
	unknownParams, _, _, errUnknownHash := parseHash(calls[0].hash)
	knownParams, _, _, errKnownHash := parseHash(calls[1].hash)
	if errUnknownHash != nil || errKnownHash != nil || unknownParams != knownParams {
		t.Fatalf("unknown user must compare against a dummy hash with identical work factors: %+v", calls)
	}
	if !errors.Is(errUnknown, ErrInvalidCredentials) || !errors.Is(errKnown, ErrInvalidCredentials) {
		t.Fatalf("errors must be indistinguishable: unknown=%v known=%v", errUnknown, errKnown)
	}
}

func TestSessionExpiryAndSliding(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	if err := e.svc.SetPassword(ctx, "a-long-enough-password"); err != nil {
		t.Fatal(err)
	}
	token, sess, err := e.svc.Login(ctx, adminUsername, "a-long-enough-password")
	if err != nil {
		t.Fatal(err)
	}
	want := testStart.Add(SessionTTL)
	if !sess.ExpiresAt.Equal(want) {
		t.Fatalf("initial expiry = %v, want %v", sess.ExpiresAt, want)
	}
	// Within a minute: no extension.
	e.clk.Advance(30 * time.Second)
	sess, err = e.svc.Lookup(ctx, token)
	if err != nil || !sess.ExpiresAt.Equal(want) {
		t.Fatalf("early lookup must not extend: exp=%v err=%v", sess.ExpiresAt, err)
	}
	// Past a minute: one extension to now+TTL.
	e.clk.Advance(60 * time.Second)
	sess, err = e.svc.Lookup(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	want = testStart.Add(90 * time.Second).Add(SessionTTL)
	if !sess.ExpiresAt.Equal(want) {
		t.Fatalf("sliding expiry = %v, want %v", sess.ExpiresAt, want)
	}
	// A second lookup soon after must not extend again.
	e.clk.Advance(30 * time.Second)
	sess, err = e.svc.Lookup(ctx, token)
	if err != nil || !sess.ExpiresAt.Equal(want) {
		t.Fatalf("second early lookup must not extend: exp=%v err=%v", sess.ExpiresAt, err)
	}
	// At expiry the session is gone (and the row is deleted).
	e.clk.Advance(SessionTTL)
	if _, err := e.svc.Lookup(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Fatalf("expired session must be rejected: %v", err)
	}
	if _, err := e.svc.Lookup(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Fatalf("expired session must be deleted: %v", err)
	}
	n, err := e.svc.PurgeExpired(ctx)
	if err != nil || n != 0 {
		t.Fatalf("purge after expiry: n=%d err=%v", n, err)
	}
}

func TestSetPasswordInvalidatesSessions(t *testing.T) {
	e := newTestEnv(t)
	ctx := context.Background()
	const oldPassword = "original-long-password"
	if err := e.svc.SetPassword(ctx, oldPassword); err != nil {
		t.Fatal(err)
	}
	token, _, err := e.svc.Login(ctx, adminUsername, oldPassword)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Lookup(ctx, token); err != nil {
		t.Fatalf("session should be valid before password change: %v", err)
	}
	const newPassword = "brand-new-long-password"
	if err := e.svc.SetPassword(ctx, newPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Lookup(ctx, token); !errors.Is(err, ErrNoSession) {
		t.Fatalf("password change must invalidate sessions: %v", err)
	}
	if _, _, err := e.svc.Login(ctx, adminUsername, oldPassword); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("old password must stop working: %v", err)
	}
	if _, _, err := e.svc.Login(ctx, adminUsername, newPassword); err != nil {
		t.Fatalf("new password must work: %v", err)
	}
	var count int
	if err := e.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("SetPassword must keep a single admin user: count=%d err=%v", count, err)
	}
}
