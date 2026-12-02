-- v0.1.1 review gate. Recreate posts with two new statuses and review metadata.
-- The runner disables foreign keys for this migration (the pragma below is the
-- marker) so dropping the old posts table does not cascade-delete the rows of
-- post_targets, post_media and post_labels.
PRAGMA foreign_keys = OFF;

CREATE TABLE posts_new (
    id              INTEGER PRIMARY KEY,
    workspace_id    INTEGER NOT NULL REFERENCES workspaces(id),
    status          TEXT    NOT NULL DEFAULT 'draft'
                    CHECK (status IN ('draft', 'scheduled', 'queued', 'publishing', 'published',
                                      'partially_failed', 'failed', 'canceled',
                                      'pending_review', 'rejected')),
    base_text       TEXT    NOT NULL DEFAULT '',
    scheduled_at    INTEGER,          -- UTC; set for scheduled/queued/now
    idempotency_key TEXT,             -- optional client supplied key, unique per workspace
    review_note     TEXT    NOT NULL DEFAULT '',
    requested_mode  TEXT    NOT NULL DEFAULT '',
    created_at      INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
INSERT INTO posts_new (id, workspace_id, status, base_text, scheduled_at, idempotency_key, created_at, updated_at)
    SELECT id, workspace_id, status, base_text, scheduled_at, idempotency_key, created_at, updated_at FROM posts;
DROP TABLE posts;
ALTER TABLE posts_new RENAME TO posts;
CREATE UNIQUE INDEX posts_idempotency_idx ON posts (workspace_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX posts_list_idx ON posts (workspace_id, status, scheduled_at);

CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
INSERT INTO settings (key, value) VALUES ('review_required_for', 'api'), ('mcp_can_approve', 'false');
