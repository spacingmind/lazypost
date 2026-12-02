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
	// Versions must be unique and increasing; gaps are allowed because
	// migrations land on parallel branches (for example 0002 and 0003).
	for i, m := range migs {
		if m.version < 1 {
			t.Fatalf("migration version must be positive: got %d", m.version)
		}
		if i > 0 && m.version <= migs[i-1].version {
			t.Fatalf("migration versions must be strictly increasing: got %d after %d", m.version, migs[i-1].version)
		}
	}
}

// TestMigrationsKeepChildRows upgrades a database that already holds a
// post with a target, a label link and a media link: recreating the posts table
// (0002 recreates channels, 0003 recreates posts) must not cascade-delete them
// whatever the spelling of the pragma marker, and the foreign-key pragma is restored.
func TestMigrationsKeepChildRows(t *testing.T) {
	ctx, path := tempDB(t)
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	migs, err := loadMigrations()
	if err != nil || len(migs) < 2 {
		t.Fatalf("migrations: %d %v", len(migs), err)
	}
	if _, err := d.ExecContext(ctx, `CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL DEFAULT (unixepoch()))`); err != nil {
		t.Fatal(err)
	}
	if err := applyOne(ctx, d, migs[0]); err != nil { // 0001 only
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO channels (id, workspace_id, network, display_name, external_id, timezone) VALUES (1, 1, 'x', 'c', 'e1', 'UTC')`,
		`INSERT INTO posts (id, workspace_id, status, base_text) VALUES (7, 1, 'scheduled', 'old post')`,
		`INSERT INTO post_targets (id, post_id, channel_id, status) VALUES (3, 7, 1, 'scheduled')`,
		`INSERT INTO queue_slots (channel_id, day_of_week, time_of_day) VALUES (1, 1, '09:00')`,
		`INSERT INTO labels (id, workspace_id, name) VALUES (2, 1, 'l')`,
		`INSERT INTO post_labels (post_id, label_id) VALUES (7, 2)`,
	} {
		if _, err := d.ExecContext(ctx, q); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}

	if n, err := Migrate(ctx, d); err != nil || n != len(migs)-1 {
		t.Fatalf("Migrate applied %d, err=%v", n, err)
	}
	for table, want := range map[string]int{"channels": 1, "queue_slots": 1, "posts": 1, "post_targets": 1, "post_labels": 1} {
		var got int
		if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+table).Scan(&got); err != nil || got != want {
			t.Fatalf("%s rows after migration = %d (err %v), want %d", table, got, err, want)
		}
	}
	var status, mode string
	if err := d.QueryRowContext(ctx, `SELECT status, requested_mode FROM posts WHERE id = 7`).Scan(&status, &mode); err != nil || status != "scheduled" || mode != "" {
		t.Fatalf("migrated post: %q %q %v", status, mode, err)
	}
	var replyControl string
	if err := d.QueryRowContext(ctx, `SELECT reply_control FROM post_targets WHERE id = 3`).Scan(&replyControl); err != nil || replyControl != "" {
		t.Fatalf("an existing target must get reply_control '' (omit): %q %v", replyControl, err)
	}
	var bad int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&bad); err != nil || bad != 0 {
		t.Fatalf("foreign_key_check reports %d violations (err %v)", bad, err)
	}
	var fk int
	if err := d.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d after migration (err %v), want 1", fk, err)
	}
	if _, err := d.ExecContext(ctx, `UPDATE posts SET status = 'pending_review' WHERE id = 7`); err != nil {
		t.Fatalf("pending_review must be an allowed status: %v", err)
	}
	var v string
	if err := d.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'review_required_for'`).Scan(&v); err != nil || v != "api" {
		t.Fatalf("default review_required_for = %q %v", v, err)
	}
}

func TestMigrateAgentCanApprove(t *testing.T) {
	ctx, path := tempDB(t)
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	migs, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecContext(ctx, `CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at INTEGER NOT NULL DEFAULT (unixepoch()))`); err != nil {
		t.Fatal(err)
	}
	for _, m := range migs {
		if m.version > 4 {
			break
		}
		if err := applyOne(ctx, d, m); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.ExecContext(ctx, `UPDATE settings SET value = 'true' WHERE key = 'mcp_can_approve'`); err != nil {
		t.Fatal(err)
	}
	if _, err := Migrate(ctx, d); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := d.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'agent_can_approve'`).Scan(&value); err != nil || value != "true" {
		t.Fatalf("agent_can_approve = %q, err=%v, want true", value, err)
	}
	var oldRows int
	if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings WHERE key = 'mcp_can_approve'`).Scan(&oldRows); err != nil || oldRows != 0 {
		t.Fatalf("old setting rows = %d, err=%v, want 0", oldRows, err)
	}
}
