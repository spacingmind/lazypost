-- lazypost v0.1 schema. All timestamps are INTEGER unix seconds (UTC).
-- Booleans are INTEGER 0/1. Enumerations are TEXT guarded by CHECK constraints.

CREATE TABLE workspaces (
    id         INTEGER PRIMARY KEY,
    name       TEXT    NOT NULL,
    timezone   TEXT    NOT NULL DEFAULT 'UTC',
    created_at INTEGER NOT NULL DEFAULT (unixepoch())
);
INSERT INTO workspaces (id, name) VALUES (1, 'Default');

CREATE TABLE users (
    id            INTEGER PRIMARY KEY,
    workspace_id  INTEGER NOT NULL REFERENCES workspaces(id),
    username      TEXT    NOT NULL,
    password_hash TEXT    NOT NULL,
    created_at    INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (workspace_id, username)
);

-- Browser sessions. id is the SHA-256 hex of the cookie value.
CREATE TABLE sessions (
    id         TEXT    PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    csrf_token TEXT    NOT NULL,
    created_at INTEGER NOT NULL DEFAULT (unixepoch()),
    expires_at INTEGER NOT NULL
);
CREATE INDEX sessions_expires_idx ON sessions (expires_at);

CREATE TABLE channels (
    id                INTEGER PRIMARY KEY,
    workspace_id      INTEGER NOT NULL REFERENCES workspaces(id),
    network           TEXT    NOT NULL CHECK (network IN ('x', 'facebook_page', 'instagram')),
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

-- Pending OAuth authorizations (state + PKCE verifier). Short lived.
CREATE TABLE oauth_states (
    state             TEXT    PRIMARY KEY,
    workspace_id      INTEGER NOT NULL REFERENCES workspaces(id),
    network           TEXT    NOT NULL,
    code_verifier_enc BLOB,
    created_at        INTEGER NOT NULL DEFAULT (unixepoch()),
    expires_at        INTEGER NOT NULL
);

CREATE TABLE media (
    id            INTEGER PRIMARY KEY,
    workspace_id  INTEGER NOT NULL REFERENCES workspaces(id),
    path          TEXT    NOT NULL,   -- relative to LAZYPOST_MEDIA_DIR
    original_name TEXT    NOT NULL DEFAULT '',
    mime          TEXT    NOT NULL,
    size          INTEGER NOT NULL,
    width         INTEGER NOT NULL DEFAULT 0,
    height        INTEGER NOT NULL DEFAULT 0,
    checksum      TEXT    NOT NULL,   -- hex SHA-256 of the stored bytes
    source_url    TEXT    NOT NULL DEFAULT '',
    created_at    INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE INDEX media_checksum_idx ON media (workspace_id, checksum);

CREATE TABLE posts (
    id              INTEGER PRIMARY KEY,
    workspace_id    INTEGER NOT NULL REFERENCES workspaces(id),
    status          TEXT    NOT NULL DEFAULT 'draft'
                    CHECK (status IN ('draft', 'scheduled', 'queued', 'publishing', 'published',
                                      'partially_failed', 'failed', 'canceled')),
    base_text       TEXT    NOT NULL DEFAULT '',
    scheduled_at    INTEGER,          -- UTC; set for scheduled/queued/now
    idempotency_key TEXT,             -- optional client supplied key, unique per workspace
    created_at      INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at      INTEGER NOT NULL DEFAULT (unixepoch())
);
CREATE UNIQUE INDEX posts_idempotency_idx ON posts (workspace_id, idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX posts_list_idx ON posts (workspace_id, status, scheduled_at);

CREATE TABLE post_targets (
    id              INTEGER PRIMARY KEY,
    post_id         INTEGER NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    channel_id      INTEGER NOT NULL REFERENCES channels(id),
    text_override   TEXT,             -- NULL = use posts.base_text
    status          TEXT    NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending', 'scheduled', 'publishing', 'published', 'failed', 'canceled')),
    external_id     TEXT    NOT NULL DEFAULT '',  -- set => never publish again (idempotency)
    external_url    TEXT    NOT NULL DEFAULT '',
    publish_state   TEXT    NOT NULL DEFAULT '',  -- JSON, resumable multi-step state (Instagram container ids)
    attempts        INTEGER NOT NULL DEFAULT 0,
    last_error      TEXT    NOT NULL DEFAULT '',
    next_attempt_at INTEGER,          -- when a 'scheduled' target becomes due (initial or backoff)
    claimed_by      TEXT    NOT NULL DEFAULT '',  -- worker id while 'publishing'
    claimed_at      INTEGER,
    published_at    INTEGER,
    created_at      INTEGER NOT NULL DEFAULT (unixepoch()),
    updated_at      INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (post_id, channel_id)
);
CREATE INDEX post_targets_due_idx ON post_targets (status, next_attempt_at);
CREATE INDEX post_targets_channel_idx ON post_targets (channel_id, status);

CREATE TABLE post_media (
    post_id  INTEGER NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    media_id INTEGER NOT NULL REFERENCES media(id),
    position INTEGER NOT NULL,
    PRIMARY KEY (post_id, media_id)
);
CREATE UNIQUE INDEX post_media_position_idx ON post_media (post_id, position);

-- Weekly publishing slots per channel, in the channel timezone.
CREATE TABLE queue_slots (
    id          INTEGER PRIMARY KEY,
    channel_id  INTEGER NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
    day_of_week INTEGER NOT NULL CHECK (day_of_week BETWEEN 0 AND 6), -- 0 = Sunday (time.Weekday)
    time_of_day TEXT    NOT NULL CHECK (time_of_day GLOB '[0-2][0-9]:[0-5][0-9]'),
    UNIQUE (channel_id, day_of_week, time_of_day)
);

CREATE TABLE labels (
    id           INTEGER PRIMARY KEY,
    workspace_id INTEGER NOT NULL REFERENCES workspaces(id),
    name         TEXT    NOT NULL,
    color        TEXT    NOT NULL DEFAULT '',
    created_at   INTEGER NOT NULL DEFAULT (unixepoch()),
    UNIQUE (workspace_id, name)
);
CREATE TABLE post_labels (
    post_id  INTEGER NOT NULL REFERENCES posts(id) ON DELETE CASCADE,
    label_id INTEGER NOT NULL REFERENCES labels(id) ON DELETE CASCADE,
    PRIMARY KEY (post_id, label_id)
);

CREATE TABLE api_tokens (
    id           INTEGER PRIMARY KEY,
    workspace_id INTEGER NOT NULL REFERENCES workspaces(id),
    name         TEXT    NOT NULL,
    token_prefix TEXT    NOT NULL,           -- first characters, for display only
    token_hash   TEXT    NOT NULL UNIQUE,    -- hex SHA-256 of the full token
    last_used_at INTEGER,
    created_at   INTEGER NOT NULL DEFAULT (unixepoch()),
    revoked_at   INTEGER
);

CREATE TABLE webhooks (
    id           INTEGER PRIMARY KEY,
    workspace_id INTEGER NOT NULL REFERENCES workspaces(id),
    url          TEXT    NOT NULL,
    secret_enc   BLOB    NOT NULL,           -- AES-256-GCM
    events       TEXT    NOT NULL DEFAULT '*', -- comma separated event names, '*' = all
    active       INTEGER NOT NULL DEFAULT 1,
    created_at   INTEGER NOT NULL DEFAULT (unixepoch())
);

CREATE TABLE webhook_deliveries (
    id               INTEGER PRIMARY KEY,
    webhook_id       INTEGER NOT NULL REFERENCES webhooks(id) ON DELETE CASCADE,
    event            TEXT    NOT NULL,
    payload          TEXT    NOT NULL,       -- JSON body that is signed and sent
    status           TEXT    NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'delivered', 'failed')),
    attempts         INTEGER NOT NULL DEFAULT 0,
    next_attempt_at  INTEGER NOT NULL DEFAULT (unixepoch()),
    last_status_code INTEGER NOT NULL DEFAULT 0,
    last_error       TEXT    NOT NULL DEFAULT '',
    created_at       INTEGER NOT NULL DEFAULT (unixepoch()),
    delivered_at     INTEGER
);
CREATE INDEX webhook_deliveries_due_idx ON webhook_deliveries (status, next_attempt_at);

CREATE TABLE audit_events (
    id      INTEGER PRIMARY KEY,
    ts      INTEGER NOT NULL DEFAULT (unixepoch()),
    actor   TEXT    NOT NULL,                -- 'scheduler', 'user:<id>', 'token:<id>'
    action  TEXT    NOT NULL,                -- e.g. 'publish.attempt', 'token.used'
    subject TEXT    NOT NULL DEFAULT '',     -- e.g. 'target:42'
    detail  TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX audit_events_ts_idx ON audit_events (ts);
