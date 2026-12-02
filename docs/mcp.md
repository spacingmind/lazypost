# MCP server

lazypost exposes the [Model Context Protocol](https://modelcontextprotocol.io/) over **Streamable HTTP** at:

```
${LAZYPOST_BASE_URL}/mcp
```

For a local default that is `http://localhost:8080/mcp`. Authentication uses the same API tokens as the REST API:

```
Authorization: Bearer lzp_your_token_here
```

Create a token with `lazypost token create <name>` (plaintext shown once) or in the web UI's Settings. Without a valid bearer token the endpoint answers `401` with `WWW-Authenticate: Bearer`.

## Client configuration

### Claude Code

```sh
claude mcp add --transport http lazypost https://your-host/mcp \
  --header "Authorization: Bearer lzp_your_token_here"
```

### Generic JSON configuration

Most MCP clients accept this shape (replace the URL and token):

```json
{
  "mcpServers": {
    "lazypost": {
      "type": "http",
      "url": "https://your-host/mcp",
      "headers": {
        "Authorization": "Bearer lzp_your_token_here"
      }
    }
  }
}
```

Use the HTTPS public URL that matches `LAZYPOST_BASE_URL`: the server validates the `Origin` header against that origin, so a browser-based client on a different origin is rejected (requests without an `Origin` header, such as CLI and agent clients, are accepted; there is currently no setting to allow additional origins). Each token is limited to 120 JSON-RPC messages per minute (a batch counts once per message, and a batch may contain at most 20 messages); beyond that the server answers `429` with `Retry-After`. Sessions are advertised with `Mcp-Session-Id` on `initialize`; send that header on subsequent requests and use `DELETE /mcp` to close the session.

## Tools

The server implements JSON-RPC 2.0 (`initialize`, `tools/list`, `tools/call`, `ping`) and exposes the tools below. Their descriptions include the X, Instagram, Facebook Page and Threads limits so agents can compose valid posts: Threads text is limited to **500 characters** (an emoji counts as its UTF-8 bytes, URLs are not shortened), a Threads carousel takes 2-20 JPEG/PNG images, and image posts need a public HTTPS media URL.

| Tool | What it does |
|---|---|
| `list_channels` | List connected channels with id, network, handle, status and timezone. |
| `create_post` | Save a draft for one or more channels; nothing is published yet. |
| `schedule_post` | Create-and-schedule in one call, or schedule an existing draft; `publish_now` publishes as soon as the scheduler picks it up. |
| `add_to_queue` | Queue a new or existing draft; the next free slot is chosen in the channel's timezone. |
| `list_posts` | List posts with filters and cursor pagination. |
| `get_post` | Fetch one post with targets, media and labels. |
| `update_post` | Edit an unpublished post; supplied sets replace the whole list. |
| `cancel_post` | Cancel every not-yet-published target. |
| `delete_post` | Delete a post and its targets (does not delete anything on the network). |
| `upload_media_from_url` | Import an image from a public URL through the SSRF-safe fetch path and return a media id. |
| `get_queue` | List a channel's weekly slots (weekday 0 = Sunday, `HH:MM` local time). |
| `set_queue` | Replace all weekly slots of a channel; an empty list clears the queue. |
| `list_labels` | List labels that can be attached to posts. |
| `approve_post` | Approve a post in `pending_review`, keeping its requested mode and time. **Listed only when `mcp_can_approve` is true.** |
| `reject_post` | Reject a post in `pending_review` and release its queue slot; optional `note`. **Listed only when `mcp_can_approve` is true.** |

### Human review

By default (setting `review_required_for` = `api`) posts created or scheduled through MCP **wait for human review**: `create_post` still saves a draft, but `schedule_post` and `add_to_queue` (and `update_post` when it puts a post on the schedule) return the post with status `pending_review`, and nothing is published until a person approves it on the web UI's **Review** page. The tool descriptions say so, and an agent should report `pending_review` to its user instead of retrying. A held post keeps the time or queue slot it asked for; if the review is rejected, the slot is released.

`approve_post` and `reject_post` exist so a trusted agent can review other agents' work, but **they are not in `tools/list` unless the `mcp_can_approve` setting is `true`**, and calling them while it is off fails as an unknown tool. The default is `false`, so an agent cannot approve its own posts. Both settings live in the web UI under **Settings → Review** (they are stored in the database, not environment variables). With `review_required_for` set to `none`, MCP posts are scheduled as soon as they are created.

Two more rules of the gate. First, **editing the text, channels or media of a post that is already scheduled or queued (including one you approved) through the REST API or MCP sends it back to `pending_review`**, keeping its time or queue slot, so an agent cannot swap in unreviewed content after approval. Second, a limit to know about: `mcp_can_approve` only controls which tools MCP offers. The REST routes `POST /api/v1/posts/{id}/approve` and `/reject` accept any valid API token, and MCP and REST share the same tokens, so an agent that also knows its token can call them over HTTP. If agents hold your tokens, treat them as able to approve; keep tokens meant for agents separate from any you use for human approval and revoke them in Settings if in doubt (per-token scopes are planned).

### Threads arguments

`create_post`, `schedule_post`, `add_to_queue` and `update_post` accept `per_channel_reply_control`, an object keyed by channel id as a string, like `per_channel_text`:

```json
{
  "text": "New release is out",
  "channel_ids": [3, 7],
  "per_channel_reply_control": {"3": "accounts_you_follow"}
}
```

Allowed values are `everyone`, `accounts_you_follow` and `mentioned_only`; a missing key uses Threads' default. It is only valid for Threads channels (other networks reject it with a validation error), and every key must also be in `channel_ids`. Supplying it on `update_post` requires `channel_ids`, because the target set is replaced as a whole. See [`docs/threads-app.md`](threads-app.md).

Calls use JSON-RPC notifications and tool results; validation problems are reported as tool errors (`isError`) with a human-readable message. Always pass real channel ids from `list_channels`, and include an `idempotency_key` when an agent may retry a create call — retrying with the same key returns the existing post instead of creating a duplicate.

The REST equivalent of every tool is documented in the OpenAPI document served at `${LAZYPOST_BASE_URL}/api/v1/openapi.json`.
