# lazypost

Lightweight, self-hosted social media scheduler for AI agents and the people behind them.

- **One Go binary, one SQLite file.** No Postgres, no Redis, no Node build.
- **Web UI, REST API and MCP server** over the same core: anything you can do in the app, your agent can do too.
- **Write once, adapt per channel**, attach images, publish now, schedule, or drop into a channel queue.
- **Supports X, Meta (Facebook Pages, Instagram professional accounts) and Threads.** More networks later.
- **Human review before anything goes live.** Posts that agents create through the REST API or MCP wait on a Review page until you approve them.

> Status: v0.1.1. The web UI (channels, composer, posts, calendar, review queue, settings), REST API, MCP server, scheduler, X, Meta and Threads clients, webhooks and login are working. See [`docs/SPEC.md`](docs/SPEC.md) for scope (the v0.1.1 addendum covers Threads and the review gate), [`docs/plans/v0.1.md`](docs/plans/v0.1.md) and [`docs/plans/v0.1.1.md`](docs/plans/v0.1.1.md) for the rollout.

## Quick start (binary)

Requires Go 1.26+ and OpenSSL (only for generating the key).

1. Build the single binary (or install it):

   ```sh
   git clone https://github.com/spacingmind/lazypost.git
   cd lazypost
   go build -o lazypost ./cmd/lazypost
   # alternatively: go install github.com/spacingmind/lazypost/cmd/lazypost@latest
   ```

2. Create a master key and choose an admin password. Keep the key outside the data directory and back it up separately.

   ```sh
   export LAZYPOST_MASTER_KEY="$(openssl rand -base64 32)"
   export LAZYPOST_ADMIN_PASSWORD='choose-a-strong-password'
   ```

3. Start the server. Embedded migrations are applied on startup (you can also run `./lazypost migrate` explicitly).

   ```sh
   ./lazypost serve
   ```

4. Open <http://localhost:8080> and log in with user **`admin`** and the password you set in step 2. API tokens can then be created with `./lazypost token create <name>` or in the web UI.

## Quick start (Docker / Compose)

1. Export the same two variables in your shell:

   ```sh
   export LAZYPOST_MASTER_KEY="$(openssl rand -base64 32)"
   export LAZYPOST_ADMIN_PASSWORD='choose-a-strong-password'
   ```

2. Build and start the container:

   ```sh
   docker compose up -d --build
   curl -fsS http://localhost:8080/healthz
   ```

3. Open <http://localhost:8080>, log in as `admin`, then connect channels as described in [`docs/x-app.md`](docs/x-app.md), [`docs/meta-app.md`](docs/meta-app.md) and [`docs/threads-app.md`](docs/threads-app.md).

Equivalent plain-Docker invocation:

```sh
docker build -t lazypost .
docker run --rm -p 8080:8080 -v lazypost-data:/data \
  -e LAZYPOST_MASTER_KEY="$LAZYPOST_MASTER_KEY" \
  -e LAZYPOST_ADMIN_PASSWORD="$LAZYPOST_ADMIN_PASSWORD" \
  lazypost
```

The image is distroless and runs as UID 65532; `/data` in the named volume is owned by that user. The container entrypoint is `/lazypost` with `serve` as the default command.

## Configuration

Configuration is entirely through environment variables. Defaults suit local use; the variables below are the authoritative list from `internal/config/config.go`. A starting template is in [`.env.example`](.env.example) (never commit real values).

| Variable | Default | Description | Required? |
|---|---|---|---|
| `LAZYPOST_LISTEN` | `:8080` | Address the HTTP server binds to. Use `127.0.0.1:8080` for loopback-only. | No |
| `LAZYPOST_BASE_URL` | `http://localhost:8080` | Public origin used for OAuth redirect URIs and to decide whether session cookies are `Secure`. No trailing slash. | Set it for any non-local deployment |
| `LAZYPOST_DATA_DIR` | `./data` | Root for the database, media and session data. The Docker image sets `/data`. | No |
| `LAZYPOST_DB_PATH` | `<data dir>/lazypost.db` | Path of the SQLite database file. | No |
| `LAZYPOST_MEDIA_DIR` | `<data dir>/media` | Where uploaded images are stored. Must be exposed publicly over HTTPS for Instagram (see below). | No |
| `LAZYPOST_DEFAULT_TIMEZONE` | `UTC` | Default timezone for queue slots and the calendar. | No |
| `LAZYPOST_LOG_LEVEL` | `info` | One of `debug`, `info`, `warn`, `error`. | No |
| `LAZYPOST_ADMIN_PASSWORD` | empty | Password for the `admin` user, read only at startup. Can be changed later with `lazypost admin set-password`; until a password exists the UI shows a setup notice. | Yes, for first login |
| `LAZYPOST_MASTER_KEY` | none | 32 random bytes, base64 encoded (`openssl rand -base64 32`). Encrypts OAuth tokens and webhook secrets with AES-256-GCM. | **Yes** — the server refuses to start without it |
| `LAZYPOST_PUBLIC_MEDIA_BASE_URL` | empty | Absolute HTTPS origin where stored media can be fetched by Meta. No trailing slash. | Yes, for Instagram |
| `LAZYPOST_PUBLISH_DRY_RUN` | `false` | Use a fake publisher that logs and returns fake ids instead of calling X/Meta. Handy for demos and tests. | No |
| `LAZYPOST_MAX_UPLOAD_MB` | `10` | Maximum upload size in MiB; must be a positive integer. | No |
| `LAZYPOST_SCHEDULER_INTERVAL` | `5s` | How often the scheduler looks for due posts; a Go duration of at least `100ms`. | No |
| `LAZYPOST_SCHEDULER_WORKERS` | `2` | Number of concurrent publish workers; positive integer. | No |
| `LAZYPOST_MAX_ATTEMPTS` | `5` | Publish attempts per target before it is marked failed. | No |
| `LAZYPOST_X_CLIENT_ID` | empty | X OAuth 2.0 client ID (see [`docs/x-app.md`](docs/x-app.md)). | To connect X |
| `LAZYPOST_X_CLIENT_SECRET` | empty | X OAuth 2.0 client secret. Never commit it. | To connect X |
| `LAZYPOST_META_APP_ID` | empty | Meta app ID, also used for Threads (see [`docs/meta-app.md`](docs/meta-app.md) and [`docs/threads-app.md`](docs/threads-app.md)). | To connect Meta or Threads |
| `LAZYPOST_META_APP_SECRET` | empty | Meta app secret, also used for Threads. Never commit it. | To connect Meta or Threads |
| `LAZYPOST_META_GRAPH_VERSION` | `v23.0` | Graph API version used for Meta calls. | No |

### Settings stored in the database

Two settings are edited in the web UI under **Settings → Review**, not through environment variables:

| Setting | Values | Default | Meaning |
|---|---|---|---|
| `review_required_for` | `none`, `api`, `all` | `api` | Which posts wait for human approval: `api` holds posts created through the REST API or MCP, `all` also holds posts you create in the web UI, `none` turns the gate off. Drafts are never held. |
| `agent_can_approve` | `true`, `false` | `false` | When `true`, API tokens can approve and reject posts through REST and the MCP tools `approve_post` and `reject_post`. When `false`, use the signed-in web UI to review posts. REST returns HTTP 403 with `approval_requires_human` and MCP hides both tools. |

Held posts (status `pending_review`) are listed on the **Review** page with a count badge in the navigation. **Approve** keeps the requested time or queue slot, **Edit then approve** opens the post in the composer first, and **Reject** takes an optional note. Webhooks announce `post.pending_review`, `post.approved` and `post.rejected`.

## CLI reference

The server and every administrative command live in the same binary:

| Command | Purpose |
|---|---|
| `lazypost serve` | Run the web UI, REST API, MCP server, webhook worker and scheduler. |
| `lazypost migrate` | Apply all pending embedded SQLite migrations and exit. |
| `lazypost admin set-password` | Set the admin password (reads `LAZYPOST_ADMIN_PASSWORD` or prompts without echo). |
| `lazypost token create <name>` | Create an API token (`lzp_...`); the plaintext is shown once. |
| `lazypost token list` | List API tokens (id, name, prefix, active/revoked, last used; never the secret). |
| `lazypost token revoke <id>` | Revoke an API token by id. |
| `lazypost healthcheck` | Issue an HTTP GET to `http://127.0.0.1:8080/healthz`; exit 0 when healthy, 1 otherwise. Used by the Docker and Compose healthchecks. |
| `lazypost version` | Print the version. |
| `lazypost help` | Print the built-in usage text. |

## Channels

- [X (Twitter): create the developer app, scopes and callback URL](docs/x-app.md)
- [Meta: create the app for Facebook Pages and Instagram, scopes and callback URL](docs/meta-app.md)
- [Threads: enable the Threads use case on the Meta app, scopes, callback URL, 500-character limit and `reply_control`](docs/threads-app.md)

Connect a channel from the web UI's Channels page. Access and refresh tokens are encrypted at rest with `LAZYPOST_MASTER_KEY`; a channel shows `needs_reauth` after X/Meta/Threads revokes its grant — reconnect it from the same page.

## REST API

The API is mounted at `/api/v1` and authenticates with `Authorization: Bearer lzp_<token>`. It covers channels, posts (create/list/get/update/delete/cancel/retry), media upload and SSRF-safe import by URL, queue slots, labels and webhook configuration. Lists are paginated with `limit` plus an opaque `cursor`; JSON errors use `{"error":{"code","message","fields"}}`. The complete machine-readable contract is served at `/api/v1/openapi.json`.

Create a post and schedule it for a connected channel (get the channel id from `GET /api/v1/channels` first):

```sh
curl -sS -X POST http://localhost:8080/api/v1/posts \
  -H "Authorization: Bearer lzp_your_token_here" \
  -H "Content-Type: application/json" \
  -d '{
    "text": "Hello from lazypost",
    "targets": [{"channel_id": 1}],
    "mode": "schedule",
    "scheduled_at": "2026-12-03T09:00:00Z"
  }'
```

`mode` is one of `draft`, `now`, `schedule` or `queue`; `scheduled_at` (RFC3339, UTC or with an offset) is required for `schedule`. An optional `idempotency_key` makes retries safe.

## MCP server

The [Model Context Protocol](https://modelcontextprotocol.io/) endpoint is `${LAZYPOST_BASE_URL}/mcp` (Streamable HTTP) and uses the same bearer token as the REST API. Clients and the full tool list are documented in [`docs/mcp.md`](docs/mcp.md): 13 tools, plus `approve_post` and `reject_post` only when the `agent_can_approve` setting is `true`. Posts an agent creates or schedules wait for your review by default. Minimal example:

```sh
claude mcp add --transport http lazypost https://your-host/mcp \
  --header "Authorization: Bearer lzp_your_token_here"
```

## Outbound webhooks

lazypost can POST events (`post.created`, `post.scheduled`, `post.published`, `post.failed`, `post.deleted`, `post.pending_review`, `post.approved`, `post.rejected`) to your own receiver. Each delivery carries:

- `X-Lazypost-Timestamp`: Unix seconds when the request was signed.
- `X-Lazypost-Signature`: `sha256=<hex>`, where the hex is `HMAC-SHA256(secret, "<timestamp>.<body>")` — the raw request body, before JSON parsing.
- `X-Lazypost-Event` and `X-Lazypost-Delivery` for the event name and delivery id.

Receivers should reject timestamps more than 5 minutes from now (in either direction) and compare signatures in constant time. This standalone Go function (standard library only) verifies a delivery; `internal/readmecheck` compiles it and runs it against signatures produced by the real implementation (`webhooks.Sign`), so it cannot drift:

<!-- webhook-example:start -->
```go
package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

// verify checks one lazypost webhook delivery. timestamp and signature are the
// X-Lazypost-Timestamp and X-Lazypost-Signature header values; body is the raw,
// unparsed request body.
func verify(secret []byte, timestamp, signature string, body []byte, now time.Time) error {
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errors.New("bad timestamp")
	}
	if age := now.Sub(time.Unix(ts, 0)); age > 5*time.Minute || age < -5*time.Minute {
		return errors.New("timestamp outside the 5 minute tolerance")
	}
	hexSig, ok := strings.CutPrefix(signature, "sha256=")
	if !ok {
		return errors.New("bad signature format")
	}
	got, err := hex.DecodeString(hexSig)
	if err != nil {
		return errors.New("bad signature format")
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return errors.New("signature mismatch")
	}
	return nil
}

func main() {} // call verify from your HTTP handler before parsing the body
```
<!-- webhook-example:end -->

See [`docs/webhooks.md`](docs/webhooks.md) for Python and Node.js verification variants, event configuration and retry behaviour.

## Exposing lazypost

By default the server listens on `:8080` and the base URL is `http://localhost:8080`, which is fine only on the same machine. For remote access:

- **Bind address.** For loopback-only use `LAZYPOST_LISTEN=127.0.0.1:8080` and map `127.0.0.1:8080:8080` in Compose (there is a commented example in `compose.yaml`). Otherwise bind `0.0.0.0` / keep `8080:8080` and put a TLS terminator in front.
- **`LAZYPOST_BASE_URL` must be the exact URL browsers and OAuth providers use**, including scheme and port, with no trailing slash. Redirect URIs are derived from it: `${LAZYPOST_BASE_URL}/oauth/x/callback`, `${LAZYPOST_BASE_URL}/oauth/meta/callback` and `${LAZYPOST_BASE_URL}/oauth/threads/callback`. A mismatch breaks logins and channel linking.
- **HTTPS is required** for `Secure` session cookies (enabled automatically when the base URL starts with `https://`) and for Meta's (and Threads') redirect URIs. Never expose the plain HTTP port to the internet.
- **Tailscale** (private network, no public exposure): `tailscale serve --bg 8080` makes it available at `https://<your-host>.<tailnet>.ts.net`; add `tailscale funnel --bg 8080` only if you intentionally want a public URL. Set `LAZYPOST_BASE_URL` to the resulting HTTPS URL. Check `tailscale serve --help` for the syntax of your Tailscale version.
- **Caddy** (public HTTPS with automatic certificates):

  ```caddyfile
  lazypost.example.com {
      reverse_proxy 127.0.0.1:8080
  }
  ```

  Run lazypost on `127.0.0.1:8080`, set `LAZYPOST_BASE_URL=https://lazypost.example.com`, and add the OAuth callback URLs from the channel docs to your X/Meta apps.

- **Proxies:** `X-Forwarded-For` is not trusted by lazypost. Login rate limiting is therefore per connecting IP (and username) — behind a reverse proxy that means the proxy's IP, so also rate-limit at the proxy and avoid exposing the origin port directly.

## Public media for Instagram

Meta must fetch images from a public HTTPS URL. lazypost stores uploads as `MediaDir/<yyyy>/<mm>/<sha256>.<ext>` (default `<data dir>/media`, i.e. `/data/media` in Docker) and builds the URL Meta receives as:

```
<LAZYPOST_PUBLIC_MEDIA_BASE_URL>/<stored media path>
# e.g. https://media.example.com/2026/12/<sha256>.png
```

**What the app does:** stores the image file and computes that URL. **What the operator must provide:** serve the contents of `LAZYPOST_MEDIA_DIR` at `LAZYPOST_PUBLIC_MEDIA_BASE_URL` over public HTTPS — for example a public R2/S3 bucket synced from `/data/media`, a static file server behind Caddy, or an authenticated tunnel with a public URL. Instagram publishing fails with a clear error when no public HTTPS URL is configured; Facebook Page posts work without it. Threads image posts need it as well, while Threads text posts do not.

## Backups

The resilient unit is the whole data directory plus the master key, stored separately:

1. Take a consistent online copy of the database, for example `sqlite3 /data/lazypost.db ".backup /backup/lazypost-$(date +%F).db"` (WAL files are included by `.backup`; do not just copy the `.db` file while the server is running).
2. Copy `LAZYPOST_MEDIA_DIR` (default `/data/media`) and any session data in `/data`.
3. Back up `LAZYPOST_MASTER_KEY` in a different place (password manager / secret store). **Losing the master key makes encrypted channel tokens unreadable — you will have to reconnect every channel.**

## Security model

- OAuth tokens and webhook secrets are encrypted at rest with AES-256-GCM keyed by `LAZYPOST_MASTER_KEY`; the server refuses to start without it.
- The admin password is stored as an argon2id hash (OWASP profile: 19 MiB, t=2, p=1), never in plaintext; API tokens are hashed, shown only once at creation, and can be revoked.
- Session cookies are `HttpOnly`, `SameSite=Lax` and `Secure` on HTTPS; unsafe web requests require a CSRF token; login is rate limited.
- Approve and reject in the review queue are POST requests with a CSRF token; the MCP approval tools are off unless you enable them.
- OAuth uses `state` (plus PKCE S256 for X); redirect URIs are derived only from `LAZYPOST_BASE_URL`.
- Media-by-URL and webhook targets go through an SSRF guard: no loopback, private, link-local, CGNAT or metadata addresses, no redirects into those ranges, with size caps and timeouts.
- Uploads are size-limited, MIME-sniffed and decoded before storage; responses carry security headers (CSP, frame-deny, nosniff).

## Development

```sh
go build ./...
go vet ./...
go test -race ./...
golangci-lint run ./...
```

Packages and sub-tasks are described in [`docs/plans/v0.1.md`](docs/plans/v0.1.md); scope and acceptance criteria in [`docs/SPEC.md`](docs/SPEC.md). No tests call the real X or Meta APIs — use `httptest` fakes or `LAZYPOST_PUBLISH_DRY_RUN=true`.

### Idle memory

<!-- rss:start -->Docker image (16.1 MB, distroless, Linux): 7.2 MiB idle, 7.0 MiB right after a login, 8.2 MiB after four logins (8.1 MiB after a restart)<!-- rss:end -->

Measured on 2026-12-02 with the image built from this repository and run with the `compose.yaml` hardening flags (`--read-only`, `--cap-drop ALL`, `no-new-privileges`), memory read with `docker stats --no-stream` (cgroup memory) at each step: first start (which hashes `LAZYPOST_ADMIN_PASSWORD` once), 15 s idle, right after a browser-style login (login page, CSRF cookie, `POST /login`, then `/posts`, `/compose`, `/calendar`, `/channels`, `/settings`), 30 s later, and after three more logins. The target is well under 100 MB (AC 11).

Notes:

- Password hashing uses the OWASP argon2id profile (19 MiB, t=2, p=1), computes nothing at startup, hashes `LAZYPOST_ADMIN_PASSWORD` only on the very first start (when no admin exists yet), and returns the hashing working set to the OS right after each hash/verify. An earlier 64 MiB profile pushed resident memory above 200 MB after one login.
- A native macOS binary shows more in `ps` RSS (about 39 MB idle, 59 MB after a login in the same test) because macOS keeps freed pages counted in RSS until memory pressure; Linux, including the Docker image, drops them.
- To reproduce: `docker build -t lazypost . && docker run -d --name lzp -p 127.0.0.1:8080:8080 -e LAZYPOST_MASTER_KEY=$(openssl rand -base64 32) -e LAZYPOST_ADMIN_PASSWORD='a long password' lazypost && docker stats --no-stream lzp`.

## License

[MIT](LICENSE) © Spacing Mind
