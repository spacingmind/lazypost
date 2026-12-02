package web

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

func oauthStateRow(t *testing.T, env *testEnv, state string) (network string, verifierEnc []byte, expires int64, found bool) {
	t.Helper()
	err := env.DB.QueryRowContext(context.Background(),
		`SELECT network, code_verifier_enc, expires_at FROM oauth_states WHERE state = ?`, state).
		Scan(&network, &verifierEnc, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return network, verifierEnc, expires, true
}

func startOAuth(t *testing.T, srv *httptest.Server, path, host string) reply {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
		req.Header.Set("X-Forwarded-Host", host)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req) //nolint:bodyclose // the body is closed in the deferred func below
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	return reply{StatusCode: resp.StatusCode, Header: resp.Header}
}

func testAccount(network domain.Network, externalID, name, access, refresh string) networks.Account {
	expiry := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	return networks.Account{
		Network: network, ExternalID: externalID, DisplayName: name, Handle: "@" + name,
		AvatarURL: "http://insecure.example/a.png", MetaJSON: `{"page_id":"42"}`,
		Tokens: networks.Tokens{Access: access, Refresh: refresh, ExpiresAt: &expiry},
	}
}

func TestOAuthStartRedirectsWithStateAndPKCE(t *testing.T) {
	srv, env := newRealServer(t, func(e *testEnv) { e.Connector.pkce = true })
	resp := startOAuth(t, srv, "/oauth/x/start", "evil.example")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status %d", resp.StatusCode)
	}
	cap := env.Connector.captured()
	if len(cap.state) != 43 {
		t.Fatalf("state = %q", cap.state)
	}
	if !strings.Contains(resp.Header.Get("Location"), url.QueryEscape(cap.state)) {
		t.Fatalf("redirect without state: %s", resp.Header.Get("Location"))
	}
	if strings.Contains(resp.Header.Get("Location"), "evil.example") {
		t.Fatalf("redirect used spoofed host: %s", resp.Header.Get("Location"))
	}
	if cap.redirectURI != "http://app.example/oauth/x/callback" {
		t.Fatalf("redirect_uri = %q", cap.redirectURI)
	}
	network, verifierEnc, expires, found := oauthStateRow(t, env, cap.state)
	if !found || network != "x" || len(verifierEnc) == 0 {
		t.Fatalf("stored state: %q %q %d %v", network, verifierEnc, len(verifierEnc), found)
	}
	verifier, err := env.Box.Open(verifierEnc, "oauth-verifier")
	if err != nil {
		t.Fatal(err)
	}
	if len(verifier) < 43 || len(verifier) > 128 || strings.Contains(string(verifierEnc), string(verifier)) {
		t.Fatalf("verifier = %q, stored blob = %x", verifier, verifierEnc)
	}
	sum := sha256.Sum256(verifier)
	if want := base64.RawURLEncoding.EncodeToString(sum[:]); cap.challenge != want {
		t.Fatalf("challenge = %q, want %q", cap.challenge, want)
	}
	if want := env.Clock.now().Add(oauthStateTTL).Unix(); expires != want {
		t.Errorf("expires = %d, want %d", expires, want)
	}
}

func TestOAuthCallbackRejectsUnknownState(t *testing.T) {
	srv, env := newRealServer(t, nil)
	_, body := get(t, srv, "/oauth/x/callback?code=abc&state=not-a-state")
	if !strings.Contains(body, "This connection link expired or was already used. Start again.") {
		t.Fatalf("no user error: %s", body)
	}
	if env.Connector.captured().exchangeCalls != 0 {
		t.Fatal("unknown state was exchanged")
	}

	// A valid state for x cannot be replayed on the meta callback.
	resp := startOAuth(t, srv, "/oauth/x/start", "")
	state := env.Connector.captured().state
	_, body = get(t, srv, "/oauth/meta/callback?code=abc&state="+url.QueryEscape(state))
	if !strings.Contains(body, "This connection link expired or was already used. Start again.") || resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("network mismatch: %s", body)
	}
}

func TestOAuthStateSingleUse(t *testing.T) {
	srv, env := newRealServer(t, func(e *testEnv) {
		e.Connector.accounts = []networks.Account{testAccount(domain.NetworkX, "acc-1", "Alpha", "a1", "r1")}
	})
	startOAuth(t, srv, "/oauth/x/start", "")
	state := env.Connector.captured().state
	resp, _ := get(t, srv, "/oauth/x/callback?code=code-1&state="+url.QueryEscape(state))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("first callback: %d", resp.StatusCode)
	}
	_, body := get(t, srv, "/oauth/x/callback?code=code-1&state="+url.QueryEscape(state))
	if !strings.Contains(body, "This connection link expired or was already used. Start again.") {
		t.Fatalf("replayed state accepted: %s", body)
	}
	if got := env.Connector.captured().exchangeCalls; got != 1 {
		t.Fatalf("exchange calls: %d", got)
	}
}

func TestOAuthStateExpires(t *testing.T) {
	srv, env := newRealServer(t, nil)
	startOAuth(t, srv, "/oauth/x/start", "")
	state := env.Connector.captured().state
	env.Clock.advance(11 * time.Minute)
	resp, body := get(t, srv, "/oauth/x/callback?code=code-1&state="+url.QueryEscape(state))
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, "This connection link expired or was already used. Start again.") {
		t.Fatalf("expired state: %d %s", resp.StatusCode, body)
	}
	if _, _, _, found := oauthStateRow(t, env, state); found {
		t.Fatal("expired state row was not removed")
	}
	if env.Connector.captured().exchangeCalls != 0 {
		t.Fatal("expired state was exchanged")
	}
}

func TestOAuthCallbackConnectsAccounts(t *testing.T) {
	srv, env := newRealServer(t, func(e *testEnv) {
		e.Connector.accounts = []networks.Account{
			testAccount(domain.NetworkX, "acc-1", "Alpha", "ACCESS-one", "REFRESH-one"),
			testAccount(domain.NetworkFacebookPage, "acc-2", "Beta", "ACCESS-two", "REFRESH-two"),
		}
	})
	oldAccess, err := env.Box.SealString("OLD-ACCESS", "channel-token")
	if err != nil {
		t.Fatal(err)
	}
	existing, err := env.Store.UpsertChannel(context.Background(), domain.Channel{
		Network: domain.NetworkX, DisplayName: "Old Alpha", ExternalID: "acc-1",
		Status: domain.ChannelConnected, Timezone: "Asia/Tokyo", MetaJSON: "{}",
	}, oldAccess, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.Store.SetChannelStatus(context.Background(), existing.ID, domain.ChannelNeedsReauth); err != nil {
		t.Fatal(err)
	}

	startOAuth(t, srv, "/oauth/x/start", "")
	state := env.Connector.captured().state
	path, body := getFollow(t, srv, "/oauth/x/callback?code=code-1&state="+url.QueryEscape(state))
	if path != "/channels" || !strings.Contains(body, "Connected 2 accounts: Alpha, Beta") {
		t.Fatalf("flash: %s %s", path, body)
	}
	cap := env.Connector.captured()
	if cap.code != "code-1" || cap.redirectURI != "http://app.example/oauth/x/callback" {
		t.Fatalf("exchange args: %+v", cap)
	}

	reconnected, err := env.Service.GetChannel(context.Background(), existing.ID)
	if err != nil || reconnected.Status != domain.ChannelConnected || reconnected.Timezone != "Asia/Tokyo" {
		t.Fatalf("reconnect: %+v %v", reconnected, err)
	}
	accEnc, refEnc, _, err := env.Store.ChannelTokens(context.Background(), existing.ID)
	if err != nil {
		t.Fatal(err)
	}
	access, err := env.Box.OpenString(accEnc, "channel-token")
	if err != nil || access != "ACCESS-one" {
		t.Fatalf("replaced access token: %q %v", access, err)
	}
	refresh, err := env.Box.OpenString(refEnc, "channel-refresh")
	if err != nil || refresh != "REFRESH-one" {
		t.Fatalf("replaced refresh token: %q %v", refresh, err)
	}
	if strings.Contains(string(accEnc), "ACCESS-one") {
		t.Fatal("access token stored in plaintext")
	}

	created, err := env.Store.GetChannelByExternalID(context.Background(), "facebook_page", "acc-2")
	if err != nil || created.Timezone != "UTC" || created.Status != domain.ChannelConnected {
		t.Fatalf("new channel: %+v %v", created, err)
	}
	if created.MetaJSON != `{"page_id":"42"}` {
		t.Fatalf("meta json: %q", created.MetaJSON)
	}
	var rawEnc []byte
	if err := env.DB.QueryRowContext(context.Background(),
		`SELECT access_token_enc FROM channels WHERE external_id = ?`, "acc-2").Scan(&rawEnc); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawEnc), "ACCESS-two") {
		t.Fatal("new access token stored in plaintext")
	}
	if _, _, _, found := oauthStateRow(t, env, state); found {
		t.Fatal("consumed state still present")
	}
}

func TestOAuthProviderErrorParam(t *testing.T) {
	srv, env := newRealServer(t, func(e *testEnv) {
		e.Connector.accounts = []networks.Account{testAccount(domain.NetworkX, "acc-1", "Alpha", "a1", "r1")}
	})
	path, body := getFollow(t, srv, "/oauth/x/callback?error=access_denied&error_description=SECRET-PROVIDER-TEXT&state=whatever")
	if path != "/channels" || !strings.Contains(body, "The connection was cancelled") {
		t.Fatalf("provider error: %s %s", path, body)
	}
	if strings.Contains(body, "access_denied") || strings.Contains(body, "SECRET-PROVIDER-TEXT") {
		t.Fatal("provider text was echoed")
	}
	if env.Connector.captured().exchangeCalls != 0 {
		t.Fatal("provider error was exchanged")
	}
}

func TestOAuthRedirectURIFromBaseURL(t *testing.T) {
	srv, env := newRealServer(t, nil)
	resp := startOAuth(t, srv, "/oauth/meta/start", "spoofed.example")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status %d", resp.StatusCode)
	}
	state := env.Connector.captured().state
	if got := env.Connector.captured().redirectURI; got != "http://app.example/oauth/meta/callback" {
		t.Fatalf("start redirect_uri = %q", got)
	}

	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet,
		srv.URL+"/oauth/meta/callback?code=c&state="+url.QueryEscape(state), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "spoofed.example"
	req.Header.Set("X-Forwarded-Host", "spoofed.example")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	callbackResp, err := client.Do(req) //nolint:bodyclose // the body is closed below
	if err != nil {
		t.Fatal(err)
	}
	if err := callbackResp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if got := env.Connector.captured().redirectURI; got != "http://app.example/oauth/meta/callback" {
		t.Fatalf("callback redirect_uri = %q", got)
	}
}
