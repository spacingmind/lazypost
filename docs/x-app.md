# Connecting X (Twitter)

lazypost uses X's OAuth 2.0 **Authorization Code with PKCE** flow as a confidential client. The callback URI comes from `LAZYPOST_BASE_URL`: **`${LAZYPOST_BASE_URL}/oauth/x/callback`**.

> X's developer portal changes often. Where a label or limit looks different in your dashboard, trust the portal and [X API docs](https://developer.x.com/en/docs) and report the difference.

## 1. Create the app

1. Sign in at <https://developer.x.com> and open the developer portal (you need a developer account and, typically, verified email/phone).
2. Create a new app / project and give it a unique name. Copy the **Client ID** and **Client Secret** from the app's *Keys and tokens* (or *OAuth 2.0*) section.
3. Under the app's **User authentication settings**, choose **OAuth 2.0** and set the app type to **Web App, Automated App or Bot** (a confidential client that can keep a secret). The callback/redirect URL must be exactly `${LAZYPOST_BASE_URL}/oauth/x/callback`; for local development that is `http://localhost:8080/oauth/x/callback`.
4. Enable the OAuth 2.0 scopes the app is allowed to request:

   ```
   tweet.read tweet.write users.read offline.access media.write
   ```

   - `tweet.read` / `tweet.write`: read and create posts.
   - `users.read`: look up the account that authorized the app (`/2/users/me`).
   - `offline.access`: issue a refresh token so lazypost can keep the channel connected.
   - `media.write`: upload images for posts.

5. Make sure the app's access tier permits the endpoints lazypost uses: `GET /2/users/me`, `POST /2/tweets`, and media upload. Tiers, prices and which endpoints are included have changed repeatedly — **verify the current tier and per-endpoint rate limits in the X developer portal**. Write operations are rate limited per app/user in rolling windows (often 15 minutes); the scheduler honours `429` responses and `Retry-After`/`x-rate-limit-reset`, so bursts may simply be delayed rather than lost.

## 2. Configure lazypost

Set these in the same environment the server runs in (shell, Compose `environment:` or an untracked `.env` used with `env_file`):

```sh
export LAZYPOST_X_CLIENT_ID='your-client-id'
export LAZYPOST_X_CLIENT_SECRET='your-client-secret'
export LAZYPOST_BASE_URL='https://lazypost.example.com'   # must match the registered callback origin
```

Restart lazypost, then use **Channels → Connect X** in the web UI. You will be sent to X to approve the app; the resulting access and refresh tokens are encrypted at rest with `LAZYPOST_MASTER_KEY`.

## 3. Troubleshooting

| Symptom | What to check |
|---|---|
| `redirect_uri_mismatch` / X rejects the callback | The callback registered in the portal must match `${LAZYPOST_BASE_URL}/oauth/x/callback` character-for-character: scheme, host, port, path and trailing slash. `LAZYPOST_BASE_URL` has no trailing slash. |
| `invalid_scope` / app did not request all scopes | Enable all five scopes in the app's OAuth 2.0 settings and re-consent. Removing a scope from the portal does not add it to an existing token. |
| Channel shows `needs_reauth` or calls return `401` / `invalid_grant` | The grant was revoked or the secret was rotated. Create a fresh Client Secret if needed, update `LAZYPOST_X_CLIENT_SECRET`, restart, then **Reconnect** the channel in the UI. Refresh tokens rotate on use; an old refresh token is no longer valid. |
| Image posts fail but text posts work | Confirm the app has `media.write` and that its tier permits media upload; check the delivered error in the post target. |
| `429` / rate limited | Normal for write endpoints on lower tiers; lazypost retries with backoff. Spread large schedules out or check the current limits in the portal. |
