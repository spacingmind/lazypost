# Connecting Threads

lazypost publishes to Threads through the **Threads API** (OAuth at `threads.net`, tokens and publishing at `graph.threads.net`). It reuses the **same Meta app** as Facebook Pages and Instagram, with its own callback URI: **`${LAZYPOST_BASE_URL}/oauth/threads/callback`**. A personal Threads profile is enough; no professional account is required.

> **Verify in the Meta dashboard; the UI changes often.** Menu names, required fields and review rules move over time. Treat the steps below as a map and check the current wording on <https://developers.facebook.com/docs/threads> and in your app's dashboard.

## 1. Add the Threads use case to your Meta app

1. Open your app at <https://developers.facebook.com/apps>. If you have not created one yet, follow [`docs/meta-app.md`](meta-app.md) first; Threads can live in the same app as Facebook Login.
2. Add the **Threads** use case (the *Access the Threads API* option). lazypost sends the credentials from `LAZYPOST_META_APP_ID` and `LAZYPOST_META_APP_SECRET` for Threads (step 3). The Threads use case settings page can show a Threads-specific app id and secret; if Meta rejects the pair at the consent screen, compare it with the values on that page.
3. In the Threads use case settings, add this to the **Redirect Callback URLs**, exactly:

   ```
   ${LAZYPOST_BASE_URL}/oauth/threads/callback
   # local development: http://localhost:8080/oauth/threads/callback
   ```

   Production redirect URIs must be HTTPS. The dashboard may also ask for uninstall and delete callback URLs; lazypost does not use them, so any URL you control is fine.
4. Request only these permissions (scopes):

   ```
   threads_basic
   threads_content_publish
   ```

   lazypost does not ask for any other Threads scope. Replies, insights and profile discovery are not used.

## 2. Development mode and testers

- In **Development mode**, only people with a role on the app can authorize it. Add your Threads profile as a **Threads tester** in the app's roles (App roles → Roles → add people), then **accept the invitation** in the Threads app or on threads.net (Settings → Account → Website permissions → Invites; verify the path in the Threads app). Until you accept, the OAuth screen fails.
- To let other people connect their own profiles, switch the app to **Live** and complete App Review for the two scopes above.
- After you change scopes or switch modes, **Reconnect** the channel so the new grant applies.

## 3. Configure lazypost

Threads uses the Meta credentials; there are no Threads-specific variables:

```sh
export LAZYPOST_META_APP_ID='your-app-id'
export LAZYPOST_META_APP_SECRET='your-app-secret'
export LAZYPOST_BASE_URL='https://lazypost.example.com'
```

Restart lazypost, open **Channels** and click **Connect Threads** (it is greyed out with a hint until both Meta variables are set). Approve the permissions at Threads and the profile appears as a channel.

## 4. Tokens

The OAuth code is exchanged for a short-lived token and then for a **long-lived token valid for about 60 days**. lazypost encrypts it at rest like every other token and **refreshes it automatically before it expires** (the scheduler checks hourly and refreshes any Threads token that expires within 7 days; you do not run anything). If a refresh is refused (the user revoked access, the token expired while lazypost was stopped, the app secret changed), the channel becomes `needs_reauth`: click **Reconnect** on the Channels page. The channel card shows when the current token expires.

## 5. What you can post

| | Limit |
|---|---|
| Text | **500 characters** per post. Letters, including accented ones (for example Vietnamese), count one each; an **emoji counts as its UTF-8 bytes** (usually 4). URLs are counted as written: there is no URL shortening. |
| Image | One JPEG or PNG is published as a single image post. |
| Carousel | **2 to 20** JPEG or PNG images. GIF and WebP are rejected. |
| Video | Out of scope in this version. |
| Quota | Threads allows **250 API-published posts per rolling 24 hours** per profile. lazypost does not keep a local counter: when Threads answers with a rate-limit or quota error (Graph error codes 4, 17, 32, 613 or HTTP 429) the post is retried later with backoff. |

The composer shows the live count against 500 for each selected Threads channel; the API and MCP reject posts over the limit with a validation error on `targets[i].text`.

**Images need a public HTTPS URL; text does not.** Threads fetches images from its own servers, exactly like Instagram: set `LAZYPOST_PUBLIC_MEDIA_BASE_URL` and serve `LAZYPOST_MEDIA_DIR` at it (see "Public media for Instagram" in the README). A text-only Threads post works without it; an image post without a public HTTPS URL fails with the same clear "media must be publicly reachable" error as Instagram.

### Who can reply (`reply_control`)

Each Threads target can carry an optional `reply_control`. Leave it empty to use Threads' default (everyone).

| Value | Who can reply |
|---|---|
| `everyone` | Anyone. |
| `accounts_you_follow` | Only profiles you follow. |
| `mentioned_only` | Only profiles you mention in the post. |

Any other value is a validation error (`targets[i].reply_control`), and the field is rejected on non-Threads channels.

- **Composer:** the *Who can reply* select under each Threads channel.
- **REST:** `"targets": [{"channel_id": 3, "reply_control": "accounts_you_follow"}]`.
- **MCP:** `per_channel_reply_control`, keyed by channel id string: `{"3": "mentioned_only"}`.

## 6. Troubleshooting

| Symptom | What to check |
|---|---|
| **Connect Threads** is greyed out | `LAZYPOST_META_APP_ID` and `LAZYPOST_META_APP_SECRET` are not both set, or lazypost was not restarted. |
| The consent screen errors or loops | In Development mode your profile must be a **Threads tester** that you accepted (step 2). |
| Callback rejected | The Redirect Callback URL must equal `${LAZYPOST_BASE_URL}/oauth/threads/callback` exactly: same scheme, host and port, no trailing slash. |
| Channel shows `needs_reauth` | The token could not be refreshed. Reconnect it from the Channels page. |
| Image post fails with "media must be publicly reachable" | Set `LAZYPOST_PUBLIC_MEDIA_BASE_URL` and serve `LAZYPOST_MEDIA_DIR` over public HTTPS. |
| Posts retry and stay scheduled | You may have reached the 250 posts per 24 hours quota or a temporary rate limit; they publish when Threads accepts them again. |
| Over 500 characters | Shorten the text. Emoji weigh several characters each; the composer counter uses the same rule as Threads. |
