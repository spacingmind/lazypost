package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// DefaultWorkspaceID is the single workspace of v0.1; the schema seeds it.
// Store methods implicitly operate on it (multi-workspace comes later).
const DefaultWorkspaceID int64 = 1

// Store wraps the SQLite handle with lazypost's repositories. All methods
// are safe for concurrent use. A Store may be transaction-bound (see WithTx);
// every method then runs inside that transaction. Times are stored as INTEGER
// unix seconds UTC, ids are INTEGER (int64 in Go).
type Store struct {
	db *sql.DB
	tx *sql.Tx
}

// NewStore returns a pool-bound Store over d.
func NewStore(d *sql.DB) *Store { return &Store{db: d} }

// WithTx runs fn with a transaction-bound Store: every store call inside fn
// hits the same transaction, which commits when fn returns nil and rolls back
// on any error or panic. A nested WithTx on a transaction-bound Store reuses
// the surrounding transaction (one commit at the outermost level).
//
// The connection string opened by Open uses _txlock=immediate, so writers
// queue on the database lock instead of failing with SQLITE_BUSY.
func (s *Store) WithTx(ctx context.Context, fn func(tx *Store) error) error {
	if s.tx != nil {
		return fn(s) // already inside a transaction
	}
	dtx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(&Store{db: s.db, tx: dtx}); err != nil {
		_ = dtx.Rollback()
		return err
	}
	return dtx.Commit()
}

// The runner interface lets exported helpers accept an external *sql.Tx (the
// scheduler passes the transaction of its claim/result code).
type runner interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (s *Store) runner() runner {
	if s.tx != nil {
		return s.tx
	}
	return s.db
}

func (s *Store) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	return s.runner().ExecContext(ctx, q, args...)
}

func (s *Store) query(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	return s.runner().QueryContext(ctx, q, args...)
}

func (s *Store) queryRow(ctx context.Context, q string, args ...any) *sql.Row {
	return s.runner().QueryRowContext(ctx, q, args...)
}

// notFound maps sql.ErrNoRows to domain.ErrNotFound with context.
func notFound(what string, err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%s: %w", what, domain.ErrNotFound)
	}
	return err
}

// Time conversion helpers: unix seconds, nil-able through sql.NullInt64.

func unix(t time.Time) int64 { return t.UTC().Unix() }

// unixArg is a *time.Time as a nullable SQL argument.
func unixArg(t *time.Time) any {
	if t == nil {
		return nil
	}
	return unix(*t)
}

func timeFromUnix(v int64) time.Time { return time.Unix(v, 0).UTC() }

func timePtr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := timeFromUnix(v.Int64)
	return &t
}

// strArg is a *string as a nullable SQL argument.
func strArg(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func strPtr(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	s := v.String
	return &s
}

// nowUTC is the clock of every store write; a single seam for tests to reason
// about (values are still wall-clock; nothing in the store is injected).
func nowUTC() time.Time { return time.Now().UTC() }

// affected maps "0 rows changed" to domain.ErrNotFound.
func affected(res sql.Result, what string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%s: %w", what, domain.ErrNotFound)
	}
	return nil
}

// blobArg makes a nil []byte a NULL blob.
func blobArg(b []byte) any {
	if b == nil {
		return nil
	}
	return b
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
