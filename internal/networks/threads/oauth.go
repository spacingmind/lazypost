package threads

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

// AuthURL builds the Threads OAuth authorize URL. Threads does not use PKCE,
// so codeChallenge is ignored.
func (c *Client) AuthURL(state, redirectURI, codeChallenge string) string {
	_ = codeChallenge // no PKCE
	q := url.Values{}
	q.Set("client_id", c.appID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", oauthScopes)
	q.Set("state", state)
	return c.authURL() + "?" + q.Encode()
}

// UsesPKCE reports that the Threads OAuth flow does not use PKCE.
func (c *Client) UsesPKCE() bool { return false }

type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int64  `json:"expires_in"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// Exchange trades the authorization code for a long-lived token and looks up
// the single Threads profile. codeVerifier is ignored; Threads has no PKCE.
// Tokens.Access and Tokens.Refresh both carry the long-lived token so the
// scheduler's refresh gate runs; ExpiresAt comes from the exchange response.
func (c *Client) Exchange(ctx context.Context, code, redirectURI, codeVerifier string) ([]networks.Account, error) {
	_ = codeVerifier
	short, err := c.requestShortToken(ctx, code, redirectURI)
	if err != nil {
		return nil, err
	}
	long, expiresIn, err := c.exchangeLongLived(ctx, short)
	if err != nil {
		return nil, err
	}
	account, err := c.lookupMe(ctx, long)
	if err != nil {
		return nil, err
	}
	tokens := networks.Tokens{Access: long, Refresh: long}
	if expiresIn > 0 {
		exp := c.now().Add(time.Duration(expiresIn) * time.Second)
		tokens.ExpiresAt = &exp
	}
	account.Tokens = tokens
	return []networks.Account{account}, nil
}

// requestShortToken POSTs the authorization code for a short-lived token.
func (c *Client) requestShortToken(ctx context.Context, code, redirectURI string) (string, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("client_id", c.appID)
	form.Set("client_secret", c.appSecret)
	form.Set("redirect_uri", redirectURI)
	tr, err := c.tokenRequest(ctx, c.tokenURL("/oauth/access_token"), form, code, c.appSecret)
	if err != nil {
		return "", err
	}
	return tr, nil
}

// exchangeLongLived upgrades a short-lived token to a ~60 day token. The
// response also carries expires_in, which Exchange turns into ExpiresAt.
func (c *Client) exchangeLongLived(ctx context.Context, short string) (string, int64, error) {
	params := url.Values{}
	params.Set("grant_type", "th_exchange_token")
	params.Set("client_secret", c.appSecret)
	params.Set("access_token", short)
	u := c.tokenURL("/access_token") + "?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", 0, &networks.Error{Kind: networks.KindTransient, Msg: "building Threads token request failed", Err: err}
	}
	req.Header.Set("Accept", "application/json")
	body, nerr := c.graphDo(req, short, c.appSecret)
	if nerr != nil {
		return "", 0, nerr
	}
	var tr tokenResponse
	if err := decodeJSON(body, &tr); err != nil {
		return "", 0, &networks.Error{Kind: networks.KindTransient, Msg: "decoding Threads token response failed", Err: err}
	}
	if tr.Error != "" {
		return "", 0, &networks.Error{Kind: networks.KindAuthRevoked, Msg: orDefault(tr.ErrorDescription, tr.Error)}
	}
	if strings.TrimSpace(tr.AccessToken) == "" {
		return "", 0, &networks.Error{Kind: networks.KindTransient, Msg: "Threads token response did not include an access token"}
	}
	return tr.AccessToken, tr.ExpiresIn, nil
}

// refreshWindow is how long before expiry a long-lived token is refreshed
// in the background. Threads only refreshes tokens older than 24 hours and
// not yet expired, so a window of days leaves many retries.
const refreshWindow = 7 * 24 * time.Hour

// RefreshWindow implements networks.ProactiveRefresher.
func (c *Client) RefreshWindow() time.Duration { return refreshWindow }

// RefreshTokens exchanges the long-lived token for a new one. Threads returns
// only an access token, so both Access and Refresh are set to the new value.
func (c *Client) RefreshTokens(ctx context.Context, t networks.Tokens) (networks.Tokens, error) {
	access := strings.TrimSpace(t.Access)
	if access == "" {
		access = strings.TrimSpace(t.Refresh)
	}
	if access == "" {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindAuthRevoked, Msg: "Threads access token is missing"}
	}
	params := url.Values{}
	params.Set("grant_type", "th_refresh_token")
	params.Set("access_token", access)
	u := c.tokenURL("/refresh_access_token") + "?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindTransient, Msg: "building Threads refresh request failed", Err: err}
	}
	req.Header.Set("Accept", "application/json")
	body, nerr := c.graphDo(req, access, t.Refresh, c.appSecret)
	if nerr != nil {
		return networks.Tokens{}, nerr
	}
	var tr tokenResponse
	if err := decodeJSON(body, &tr); err != nil {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindTransient, Msg: "decoding Threads refresh response failed", Err: err}
	}
	if tr.Error != "" {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindAuthRevoked, Msg: orDefault(tr.ErrorDescription, tr.Error)}
	}
	if strings.TrimSpace(tr.AccessToken) == "" {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindTransient, Msg: "Threads refresh response did not include an access token"}
	}
	tokens := networks.Tokens{Access: tr.AccessToken, Refresh: tr.AccessToken}
	if tr.ExpiresIn > 0 {
		exp := c.now().Add(time.Duration(tr.ExpiresIn) * time.Second)
		tokens.ExpiresAt = &exp
	}
	return tokens, nil
}

// tokenRequest POSTs a token form and returns its access token. secrets are
// scrubbed from any error that leaves the package.
func (c *Client) tokenRequest(ctx context.Context, endpoint string, form url.Values, secrets ...string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "building Threads token request failed", Err: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	body, nerr := c.graphDo(req, secrets...)
	if nerr != nil {
		return "", nerr
	}
	var tr tokenResponse
	if err := decodeJSON(body, &tr); err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "decoding Threads token response failed", Err: err}
	}
	if tr.Error != "" {
		return "", &networks.Error{Kind: networks.KindAuthRevoked, Msg: orDefault(tr.ErrorDescription, tr.Error)}
	}
	if strings.TrimSpace(tr.AccessToken) == "" {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "Threads token response did not include an access token"}
	}
	return tr.AccessToken, nil
}

type meResponse struct {
	ID                       string `json:"id"`
	Username                 string `json:"username"`
	Name                     string `json:"name"`
	ThreadsProfilePictureURL string `json:"threads_profile_picture_url"`
}

// lookupMe fetches the authenticated profile and builds the single account.
func (c *Client) lookupMe(ctx context.Context, access string) (networks.Account, error) {
	params := url.Values{}
	params.Set("fields", "id,username,name,threads_profile_picture_url")
	body, nerr := c.graphGet(ctx, access, "/me", params)
	if nerr != nil {
		return networks.Account{}, nerr
	}
	var me meResponse
	if err := decodeJSON(body, &me); err != nil {
		return networks.Account{}, &networks.Error{Kind: networks.KindTransient, Msg: "decoding Threads profile failed", Err: err}
	}
	if strings.TrimSpace(me.ID) == "" {
		return networks.Account{}, &networks.Error{Kind: networks.KindPermanent, Msg: "Threads profile lookup returned no user id"}
	}
	name := strings.TrimSpace(me.Name)
	if name == "" {
		name = strings.TrimSpace(me.Username)
	}
	handle := ""
	if me.Username != "" {
		handle = "@" + strings.TrimPrefix(me.Username, "@")
	}
	return networks.Account{
		Network:     domain.NetworkThreads,
		ExternalID:  me.ID,
		DisplayName: name,
		Handle:      handle,
		AvatarURL:   me.ThreadsProfilePictureURL,
	}, nil
}
