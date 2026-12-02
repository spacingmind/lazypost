// Package dbtest opens fresh, migrated, temp-file SQLite databases for tests.
// It exists so packages outside internal/db (core, scheduler, api, ...) can
// test against the real store without duplicating setup.
package dbtest

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/spacingmind/lazypost/internal/db"
)

// Open returns a pool-bound Store over a fresh migrated temp-file database,
// closed automatically at test cleanup.
func Open(t *testing.T) *db.Store {
	t.Helper()
	st, _ := OpenDB(t)
	return st
}

// OpenDB additionally returns the underlying *sql.DB for tests that must
// assert on raw column values (e.g. secrets at rest).
func OpenDB(t *testing.T) (*db.Store, *sql.DB) {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatalf("dbtest: open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := db.Migrate(context.Background(), d); err != nil {
		t.Fatalf("dbtest: migrate: %v", err)
	}
	return db.NewStore(d), d
}
