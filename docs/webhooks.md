# Outbound webhooks

lazypost POSTs a JSON body to webhook URLs you configure when something happens to a post. Delivery happens in the background; a slow receiver never blocks the web UI or scheduler. The Go verification example in the [README](../README.md#outbound-webhooks) is compiled and run against `webhooks.Sign` by a test, so it stays in sync with the implementation.

## Signature scheme

Every delivery carries these headers:

| Header | Value |
|---|---|
| `X-Lazypost-Timestamp` | Unix seconds (`<timestamp>`) when the request was signed. |
| `X-Lazypost-Signature` | `sha256=<hex>` where `<hex>` = `HMAC-SHA256(secret, "<timestamp>.<body>")`. |
| `X-Lazypost-Event` | Event name, e.g. `post.published`. |
| `X-Lazypost-Delivery` | Delivery id (useful for idempotency and debugging). |
| `User-Agent` | `lazypost`. |

The signed message is the **timestamp header as a decimal string**, then a literal `.`, then the **exact raw request body bytes**. Do not re-serialize the JSON before checking: whitespace and key order would change the signature. The secret is shown once when the webhook is created (API: `POST /api/v1/webhooks` with `url`, `events`, `secret`) and is encrypted at rest.

Verification rules, matching `webhooks.Verify`:

1. Both headers must be present; the timestamp must be a canonical decimal integer.
2. The timestamp must be within **5 minutes** of the receiver's current time (future timestamps are rejected too).
3. The signature must start with `sha256=` and contain 32 bytes of hex; compare it with a **constant-time** HMAC comparison.
4. Only then parse and act on the body. Treat a redelivered `X-Lazypost-Delivery` as a duplicate.

## Python (stdlib)

```python
import hashlib
import hmac
import time

SECRET = b"whsec_test"

def verify(headers, raw_body: bytes) -> None:
    ts = headers["X-Lazypost-Timestamp"]
    if abs(time.time() - int(ts)) > 300:
        raise ValueError("stale timestamp")
    expected = "sha256=" + hmac.new(
        SECRET, ts.encode("ascii") + b"." + raw_body, hashlib.sha256
    ).hexdigest()
    got = headers["X-Lazypost-Signature"]
    if not hmac.compare_digest(expected, got):
        raise ValueError("bad signature")
    # Only now: json.loads(raw_body)
```

## Node.js (stdlib)

```js
const crypto = require('node:crypto');
const SECRET = Buffer.from('whsec_test');

function verify(headers, rawBody) {
  const ts = headers['x-lazypost-timestamp'];
  if (Math.abs(Date.now() / 1000 - Number(ts)) > 300) throw new Error('stale timestamp');
  const expected = 'sha256=' + crypto
    .createHmac('sha256', SECRET)
    .update(ts + '.')
    .update(rawBody)
    .digest('hex');
  const got = headers['x-lazypost-signature'] || '';
  const a = Buffer.from(expected), b = Buffer.from(got);
  if (a.length !== b.length || !crypto.timingSafeEqual(a, b)) throw new Error('bad signature');
  // Only now: JSON.parse(rawBody.toString('utf8'))
}
```

## Events and retries

Events: `post.created`, `post.scheduled`, `post.published`, `post.failed`, `post.deleted`, `post.pending_review`, `post.approved`, `post.rejected` (the last three belong to the review gate). Configure which ones reach each URL with the webhook's event filter; inactive webhooks receive nothing.

Failed deliveries are retried with backoff after 30s, 2m, 10m, 1h and 6h, for **6 attempts total**. A non-2xx response is retried (including 4xx), so make your receiver idempotent. Each attempt is a fresh request with a fresh timestamp/signature. Targets are validated through the SSRF guard: public `http(s)` URLs only, no loopback, private, link-local, CGNAT or metadata addresses, no redirects into those ranges, with response size caps and timeouts. A private/localhost receiver will be blocked even on your own network — use a public HTTPS endpoint or a tunnel that presents a public hostname.
