# Connecting Meta (Facebook Pages and Instagram)

lazypost uses Facebook Login OAuth to obtain a long-lived user token, then lists the Pages you manage and any linked Instagram professional accounts. Page tokens (which do not expire) are used for publishing. The callback URI comes from `LAZYPOST_BASE_URL`: **`${LAZYPOST_BASE_URL}/oauth/meta/callback`**.

> **Verify in the Meta dashboard; the UI changes often.** Menu names and required permissions move between Graph API versions. The Graph version lazypost uses is `LAZYPOST_META_GRAPH_VERSION` (default `v23.0`).

## 1. Create the app

1. Go to <https://developers.facebook.com/apps> and create an app of type **Business** (you need a Facebook account and usually a Business Portfolio / Meta business suite).
2. Add the **Facebook Login** product and open its *Settings*. Under **Valid OAuth Redirect URIs**, add exactly `${LAZYPOST_BASE_URL}/oauth/meta/callback` — for local development `http://localhost:8080/oauth/meta/callback`. Redirect URIs must be HTTPS in production.
3. In *App Settings → Basic*, copy the **App ID** and **App Secret**. You may be asked for an app domains/privacy-policy URL before the app can go live.
4. Request these permissions/scopes when configuring Facebook Login for the app:

   ```
   pages_show_list
   pages_manage_posts
   pages_read_engagement
   instagram_basic
   instagram_content_publish
   business_management
   ```

   `pages_show_list` + `business_management` let lazypost discover Pages; `pages_manage_posts` / `pages_read_engagement` publish and read Page posts; the two Instagram scopes publish images to a linked professional account. Some permissions require **App Review** for use by people outside the app's roles (see step 3).

5. Link an Instagram **professional** account to the Facebook Page you want to publish to (Instagram app → account settings → linking; the Page must be managed by the same person/business). Only a linked professional account appears as an Instagram channel. Verify the exact wording in the Meta dashboard.

## 2. Development mode vs live mode

- In **Development mode**, only people with an app role (admin, developer, tester) can authorize the app. That is enough to manage your own Pages and linked Instagram accounts — you do not need App Review for personal use.
- To let other Page admins connect, switch the app to **Live** and submit the permissions above for **App Review**. Meta may ask for a screencast explaining each permission and a working privacy policy.
- After switching modes or changing scopes, users must re-authorize for the new scopes to take effect.

## 3. Configure lazypost

```sh
export LAZYPOST_META_APP_ID='your-app-id'
export LAZYPOST_META_APP_SECRET='your-app-secret'
export LAZYPOST_META_GRAPH_VERSION='v23.0'   # optional
export LAZYPOST_BASE_URL='https://lazypost.example.com'
```

Restart lazypost, then click **Connect Facebook Pages & Instagram** on the Channels page. After you approve the permissions at Meta, lazypost connects **every** Page you granted access to, plus each Page's linked Instagram professional account, in one step (there is no selection page: to skip a Page, deselect it in Meta's permission dialog, or disconnect it afterwards on the Channels page).

## 4. Public media is required for Instagram

Meta fetches images from its own servers; it cannot read a local file or a private/loopback URL. lazypost stores uploads under `LAZYPOST_MEDIA_DIR` (default `<data dir>/media`, `/data/media` in Docker) and sends Meta:

```
<LAZYPOST_PUBLIC_MEDIA_BASE_URL>/<stored media path>
# e.g. https://media.example.com/2026/12/<sha256>.png
```

So you must expose that directory over public HTTPS and set `LAZYPOST_PUBLIC_MEDIA_BASE_URL` to the origin (no trailing slash): a public R2/S3 bucket synced from `/data/media`, a static file server behind Caddy, or a tunnel with a public URL. Without it, Instagram publishing fails with a clear "media must be publicly reachable" error. Facebook Page posts do not need this.

## 5. Troubleshooting

| Symptom | What to check |
|---|---|
| No Pages listed after connecting | The authorizing user must manage at least one Page, and the app must have `pages_show_list` (plus `business_management` where required). In Development mode the user must have an app role. Verify in the Meta dashboard. |
| Instagram account missing from the channel list | It must be a **professional** account (creator or business) linked to one of the listed Facebook Pages, and `instagram_basic` / `instagram_content_publish` must be granted. Verify in the Meta dashboard. |
| Token errors / channel shows `needs_reauth` | Permissions were changed, the App Secret was rotated, or the user revoked access. Update `LAZYPOST_META_APP_SECRET` if rotated, restart, then **Reconnect** the channel. |
| OAuth callback rejected | The Valid OAuth Redirect URI must equal `${LAZYPOST_BASE_URL}/oauth/meta/callback` exactly, including HTTPS and no trailing slash. |
| Instagram publish fails with "media must be publicly reachable" | Set `LAZYPOST_PUBLIC_MEDIA_BASE_URL` and serve `LAZYPOST_MEDIA_DIR` at it over public HTTPS; Meta cannot fetch private URLs. |
| Permission request rejected in Live mode | Submit the relevant scopes for App Review; Development mode is sufficient for your own Pages and should be used first. |
