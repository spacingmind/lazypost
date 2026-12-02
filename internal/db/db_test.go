package db

import (
	"context"
	"path/filepath"
	"testing"
)

// tempDB returns a context and a database path in a per-test temp dir.
func tempDB(t *testing.T) (context.Context, string) {
	t.Helper()
	return context.Background(), filepath.Join(t.TempDir(), "t.db")
}

func TestMigrateFreshAndIdempotent(t *testing.T) {
	ctx, path := tempDB(t)
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	n, err := Migrate(ctx, d)
	if err != nil || n < 1 {
		t.Fatalf("first Migrate = %d, %v", n, err)
	}
	n2, err := Migrate(ctx, d)
	if err != nil || n2 != 0 {
		t.Fatalf("second Migrate = %d, %v (want 0 applied)", n2, err)
	}
	v, err := SchemaVersion(ctx, d)
	if err != nil || v < 1 {
		t.Fatalf("SchemaVersion = %d, %v", v, err)
	}
	var name string
	if err := d.QueryRow(`SELECT name FROM workspaces WHERE id = 1`).Scan(&name); err != nil || name != "Default" {
		t.Fatalf("default workspace missing: %q %v", name, err)
	}
}

func TestPragmas(t *testing.T) {
	ctx, path := tempDB(t)
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	var mode string
	if err := d.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q %v", mode, err)
	}
	var fk int
	if err := d.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d %v", fk, err)
	}
}

func TestSchemaConstraints(t *testing.T) {
	ctx, path := tempDB(t)
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO channels (workspace_id, network, display_name, external_id) VALUES (1, 'myspace', 'x', '1')`); err == nil {
		t.Fatal("unknown network must violate CHECK")
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO channels (workspace_id, network, display_name, external_id) VALUES (1, 'x', 'me', '1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO channels (workspace_id, network, display_name, external_id) VALUES (1, 'x', 'me2', '1')`); err == nil {
		t.Fatal("duplicate (workspace, network, external_id) must fail")
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO post_targets (post_id, channel_id) VALUES (999, 1)`); err == nil {
		t.Fatal("foreign key to missing post must fail")
	}
	if _, err := d.ExecContext(ctx, `INSERT INTO queue_slots (channel_id, day_of_week, time_of_day) VALUES (1, 9, '09:00')`); err == nil {
		t.Fatal("day_of_week 9 must fail")
	}
}

func TestMigrationsAreWellFormed(t *testing.T) {
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range migs {
		if m.version != i+1 {
			t.Fatalf("migration versions must be contiguous from 1: got %d at index %d", m.version, i)
		}
	}
}
