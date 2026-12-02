# lazypost — v0.1 spec

lazypost is a lightweight, self-hosted social media scheduler for AI agents and the people behind them.
One Go binary, one SQLite file. Web UI, REST API and an MCP server over the same core.
It follows the shape of [TryPost](https://github.com/trypostit/trypost) (AGPL, PHP) but is written from scratch
(no code copied) and starts with two networks: **X** and **Meta** (Facebook Pages, Instagram professional accounts).

License: MIT.

## Goals for v0.1

1. Connect X, Facebook Page and Instagram accounts through each network's official OAuth flow.
2. Write a post once, adapt it per channel, attach images, and either publish now, schedule it at a time, or add it to a channel queue.
3. A background scheduler publishes due posts reliably (retries, no double posting), and reports the result.
4. Everything the web UI can do on posts and channels, an agent can do through the REST API and MCP.
5. Runs as a single static binary or a small Docker image, with modest memory use (target well under 100 MB RSS idle).

## Non-goals for v0.1 (later versions)

LinkedIn, Threads, TikTok, YouTube, Pinterest, Bluesky, Mastodon; video upload; analytics/insights; approvals;
multi-user teams and multiple workspaces in the UI (keep `workspace_id` in the schema so they can be added);
ideas board; signatures; AI writing assistant; i18n beyond English.

## Tech constraints

- Go (current stable toolchain), standard library `net/http` routing, no CGO.
- SQLite through `modernc.org/sqlite`, WAL mode, embedded SQL migrations applied at startup.
- Web UI: server-rendered `html/template` + htmx (vendored, embedded with `embed`). No Node build step.
- Single binary embeds templates, static assets and migrations. Dockerfile (multi-stage, distroless or scratch-like) and `compose.yaml`.
- Configuration through environment variables (table in README). Sensible defaults for local use.
- Keep dependencies few and well known. Every network client is behind an interface so tests use fakes.

## Domain model (SQLite)

- `workspaces` (one default row in v0.1), `users` (single admin in v0.1).
- `channels`: network (`x`, `facebook_page`, `instagram`), display name, handle, external id, avatar URL,
  encrypted access/refresh tokens + expiry, status (`connected`, `needs_reauth`, `disconnected`), timezone.
- `posts`: workspace, status (`draft`, `scheduled`, `queued`, `publishing`, `published`, `partially_failed`, `failed`, `canceled`),
  base text, scheduled_at (UTC), created/updated timestamps, labels.
- `post_targets`: one row per (post, channel): per-channel text override, status, external post id + URL, attempt count,
  last error, published_at, next_attempt_at. A post is published when all its targets are.
- `media`: stored file path, mime, size, width/height, checksum; `post_media` ordering.
- `queue_slots`: per channel, day-of-week + local time. "Add to queue" assigns the next free slot in the channel timezone.
- `labels`, `post_labels`.
- `api_tokens`: name, hashed token, last_used_at, created_at.
- `webhooks`: URL, secret, event filter; `webhook_deliveries` with retry state.
- `audit_events`: who/what/when for publish attempts and token use (kept small).

## Publishing engine

- A scheduler goroutine wakes every few seconds, claims due `post_targets` atomically (status transition in one SQL
  statement, so two workers can never publish the same target), publishes, records the result.
- Idempotency: never re-send a target that has an external post id. Transient errors retry with exponential backoff
  (max attempts configurable, default 5); permanent errors (auth revoked, validation) fail fast and mark the channel
  `needs_reauth` when relevant.
- Token refresh for X (OAuth 2.0 refresh tokens) before expiry; long-lived Page tokens for Meta.
- Network limits enforced before scheduling: X text length (weighted counting, URLs = 23 chars) and up to 4 images;
  Instagram requires at least one image (carousel up to 10) and a caption limit; Facebook Page text and photos.
- Instagram publishing uses the content-container flow (create container(s) → publish). Media must be reachable by
  Meta over public HTTPS: support `LAZYPOST_PUBLIC_MEDIA_BASE_URL` (e.g. an R2/S3 public bucket or a tunnel) and fail with a
  clear error if media is not publicly reachable.
- `LAZYPOST_PUBLISH_DRY_RUN=true` uses a fake publisher that logs and returns fake ids (for demos and tests).

## Interfaces

### Web UI (htmx)
Login; Channels (connect/disconnect/reauth, queue times); Composer (base text, per-channel overrides with live character
counts and validation, image upload with preview, publish now / schedule / add to queue / save draft); Posts list with
filters (status, channel, label); Calendar month view; Settings (API tokens, webhooks, timezone). Dark/light via
`prefers-color-scheme`. Usable on mobile.

### REST API (`/api/v1`, bearer token)
Channels: list, get. Posts: create (draft / schedule / queue / now), list (filters, pagination), get, update, delete,
cancel, retry failed targets. Media: upload (multipart) and import by URL (SSRF-safe). Queue: get slots, set slots,
next free slot. Labels CRUD. Webhooks CRUD. OpenAPI document served at `/api/v1/openapi.json`.

### MCP server (`/mcp`, Streamable HTTP, bearer token)
Tools mirror the API: `list_channels`, `create_post`, `schedule_post`, `add_to_queue`, `list_posts`, `get_post`,
`update_post`, `cancel_post`, `delete_post`, `upload_media_from_url`, `get_queue`, `set_queue`, `list_labels`.
Tool descriptions state network limits so agents can write valid posts.

### CLI (same binary)
`lazypost serve`, `lazypost migrate`, `lazypost admin set-password`, `lazypost token create|list|revoke`, `lazypost version`.

### Outbound webhooks
Events: `post.created`, `post.scheduled`, `post.published`, `post.failed`, `post.deleted`. JSON body, `X-Lazypost-Signature`
(HMAC-SHA256 of timestamp + body) and `X-Lazypost-Timestamp`, retries with backoff.

## Security

- No auto-generated admin password shown anywhere. Admin password comes from `LAZYPOST_ADMIN_PASSWORD` on first start or
  `lazypost admin set-password`; until set, the UI shows a setup notice only.
- OAuth tokens and webhook secrets encrypted at rest with AES-256-GCM using `LAZYPOST_MASTER_KEY` (32-byte base64).
  Refuse to start without it.
- Session cookie: HttpOnly, SameSite=Lax (OAuth callbacks), Secure when the base URL is HTTPS; CSRF tokens on forms;
  login rate limiting; bcrypt/argon2id password hashing; API tokens stored hashed, shown once.
- OAuth `state` + PKCE (X); redirect URIs derived from `LAZYPOST_BASE_URL`.
- SSRF protection for media-by-URL and webhook targets (block loopback, private, link-local, CGNAT, metadata IPs; no
  redirects to blocked ranges).
- Upload limits (size, mime sniffing, image decode check). Security headers (CSP, frame-deny, nosniff).

## Acceptance criteria (v0.1)

1. `go build ./...`, `go vet ./...`, `go test -race ./...` pass; CI runs them plus golangci-lint on every PR.
2. Fresh start with only `LAZYPOST_MASTER_KEY` + `LAZYPOST_ADMIN_PASSWORD` set serves the UI; login works.
3. With `LAZYPOST_PUBLISH_DRY_RUN=true`: create a post targeting a fake X channel and a fake Instagram channel via the
   REST API, schedule it 1 minute ahead, and the scheduler marks both targets `published` exactly once (test).
4. The same flow works through MCP (`create_post` + `schedule_post` then `get_post`), covered by a test.
5. Queue: with slots Mon–Fri 09:00 and 15:00 in `Asia/Ho_Chi_Minh`, "add to queue" picks the next free slot (table test incl. DST-free zone and a DST zone).
6. Concurrency: two scheduler workers against one DB never publish a target twice (test).
7. Retry/backoff and permanent-failure handling are covered by tests with a fake publisher.
8. X and Meta clients are tested against `httptest` fakes for: OAuth token exchange/refresh, media upload, post create,
   Instagram container create/publish, error mapping (rate limit → retry, revoked token → needs_reauth).
9. Webhook signature verification example in README matches the implementation (test).
10. README: quick start (binary + Docker), env table, how to create the X app and the Meta app (scopes, redirect URIs),
    LAN/Tailscale exposure notes, MCP client config snippet.
11. Docker image runs and serves `/healthz`; idle RSS measured and noted in README.

---

## v0.1.1 addendum: Threads + review gate

Added after v0.1 shipped. Same constraints, security rules and test discipline as above.

### Threads (Meta)

- New network `threads`, connected through the **Threads OAuth flow** (`threads.net` authorize + `graph.threads.net` token
  exchange), scopes `threads_basic`, `threads_content_publish` (add `threads_manage_replies` only if needed). It reuses the
  same Meta app as Facebook/Instagram (app id/secret), with its own redirect URI `${LAZYPOST_BASE_URL}/oauth/threads/callback`.
  Works for personal Threads profiles (no professional account required); in Development mode the profile must be a
  Threads tester on the app.
- Tokens: short-lived token exchanged for a long-lived one (~60 days); refresh it before expiry (scheduler or a background
  job), mark the channel `needs_reauth` when refresh fails. Encrypted at rest like other tokens. Serialize refresh per channel.
- Publishing uses the container flow: create container (`media_type` `TEXT` | `IMAGE` | `CAROUSEL` with children) then
  `threads_publish`; wait for container status `FINISHED` before publishing (bounded polling). Text-only posts must work
  without `LAZYPOST_PUBLIC_MEDIA_BASE_URL`; image posts require public media URLs exactly like Instagram (clear error otherwise).
- Limits: 500 characters per post; carousel 2-20 items (verify current limits against the official docs and encode them in
  `domain` limits with tests); per-profile publishing quota (respect error codes; map rate limits to retry).
- Optional per-target setting `reply_control` (`everyone`, `accounts_you_follow`, `mentioned_only`) in the composer, API and MCP.
- Resume/idempotency rules identical to Instagram (container ids in `publish_state`; never re-publish a target that has an
  external id; stale-lease recovery may only resume container state).
- Docs: `docs/threads-app.md` (enable the Threads use case on the Meta app, tester invite, redirect URI, scopes); README tables.

### Review gate (approval before anything goes live)

- New post status `pending_review` (and a `rejected` status). A post in `pending_review` is never claimed by the scheduler,
  even if it has a `scheduled_at` or queue slot.
- Setting `review_required_for` with values `none` | `api` (default: posts created via REST API or MCP need review) | `all`.
  Stored in the DB, editable in Settings (not only env). Posts created in the web UI by the admin skip review unless `all`.
- Web UI: a "Review" queue page (and a badge in the nav) listing pending posts with full per-channel previews; actions
  **Approve** (keeps the requested mode: schedule at its time, add to queue, or publish now), **Edit then approve**,
  **Reject** (with an optional note). Approve/reject are POST + CSRF protected and audited.
- REST/MCP: create endpoints/tools return `pending_review` when the gate applies; add `approve_post` / `reject_post`
  endpoints and MCP tools. When `agent_can_approve` is false (the default), only the signed-in web UI can approve or reject
  posts. REST returns HTTP 403 with `approval_requires_human` and MCP hides both tools. Tool descriptions must state that
  posts await human review.
- Webhooks: `post.pending_review`, `post.approved`, `post.rejected`.
- Tests: gate applies per setting and source; scheduler never publishes `pending_review`; approve keeps mode and timing;
  REST and MCP cannot approve or reject when `agent_can_approve=false`; CSRF on approve/reject;
  end-to-end: MCP create → pending → web approve →
  dry-run publish exactly once.

### Acceptance criteria (v0.1.1)

1. CI green (gofmt, vet, golangci-lint, `go test -race`) on every PR.
2. Threads OAuth (code exchange, long-lived exchange, refresh, revoked → needs_reauth) and publishing (text, image,
   carousel, container polling, error mapping, resume from state) covered by `httptest` fakes. No real API calls.
3. Composer, API and MCP support Threads targets with live validation of the 500-char limit and `reply_control`.
4. Review gate behaves as specified, including the end-to-end MCP → review → approve → publish-once test.
5. Docs updated (README networks table, env/settings, `docs/threads-app.md`, MCP tool list).
