-- v0.1.1: allow the Threads network on channels.
-- SQLite cannot ALTER a CHECK constraint, so recreate channels and copy its
-- rows. Every column from 0001 is repeated verbatim below, including the
-- UNIQUE constraint (channels has no explicit indexes in 0001).
-- posts and post_targets are deliberately left untouched.

PRAGMA foreign_keys=OFF;

CREATE TABLE channels_new (
    id                INTEGER PRIMARY KEY,
    workspace_id      INTEGER NOT NULL REFERENCES workspaces(id),
    network           TEXT    NOT NULL CHECK (network IN ('x', 'facebook_page', 'instagram', 'threads')),
    display_name      TEXT    NOT NULL,
    handle            TEXT    NOT NULL DEFAULT '',
    external_id       TEXT    NOT NULL,
    avatar_url        TEXT    NOT NULL DEFAULT '',
    access_token_enc  BLOB,            -- AES-256-GCM, see internal/crypto
    refresh_token_enc BLOB,
    token_expires_at  INTEGER,         -- NULL = does not expire
    status            TEXT    NOT NULL DEFAULT 'connected'
                      CHECK (status IN ('connected', 'needs_reauth', 'disconnected')),
    timezone          TEXT    NOT NULL DEFAULT 'UTC',
    meta_json         TEXT    NOT NULL DEFAULT '{}', -- network specific, never secrets (e.g. linked Page id)
    created_at        INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at        INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (workspace_id, network, external_id)
);

INSERT INTO channels_new (id, workspace_id, network, display_name, handle, external_id,
    avatar_url, access_token_enc, refresh_token_enc, token_expires_at, status, timezone,
    meta_json, created_at, updated_at)
SELECT id, workspace_id, network, display_name, handle, external_id,
    avatar_url, access_token_enc, refresh_token_enc, token_expires_at, status, timezone,
    meta_json, created_at, updated_at
FROM channels;

DROP TABLE channels;
ALTER TABLE channels_new RENAME TO channels;

PRAGMA foreign_keys=ON;
