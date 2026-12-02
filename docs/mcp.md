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

The server implements JSON-RPC 2.0 (`initialize`, `tools/list`, `tools/call`, `ping`) and exposes exactly 13 tools. Their descriptions include X/Instagram/Facebook limits so agents can compose valid posts.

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

Calls use JSON-RPC notifications and tool results; validation problems are reported as tool errors (`isError`) with a human-readable message. Always pass real channel ids from `list_channels`, and include an `idempotency_key` when an agent may retry a create call — retrying with the same key returns the existing post instead of creating a duplicate.

The REST equivalent of every tool is documented in the OpenAPI document served at `${LAZYPOST_BASE_URL}/api/v1/openapi.json`.
