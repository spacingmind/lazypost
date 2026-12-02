package x

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

// AuthURL builds the X OAuth 2.0 authorization URL. codeChallenge is the
// base64url-encoded SHA-256 PKCE challenge; callers generate the verifier.
func (c *Client) AuthURL(state, redirectURI, codeChallenge string) string {
	u, err := url.Parse(c.authBaseURL)
	if err != nil {
		u = &url.URL{Scheme: "https", Host: "twitter.com", Path: "/i/oauth2/authorize"}
	}
	q := u.Query()
	q.Set("response_type", "code")
	q.Set("client_id", c.clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", oauthScopes)
	q.Set("state", state)
	q.Set("code_challenge", codeChallenge)
	q.Set("code_challenge_method", "S256")
	u.RawQuery = q.Encode()
	return u.String()
}

// UsesPKCE reports that X requires PKCE.
func (c *Client) UsesPKCE() bool { return true }

type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	ExpiresIn        int64  `json:"expires_in"`
	TokenType        string `json:"token_type"`
	Scope            string `json:"scope"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
}

// Exchange trades an authorization code for tokens and looks up the account.
func (c *Client) Exchange(ctx context.Context, code, redirectURI, codeVerifier string) ([]networks.Account, error) {
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code", code)
	form.Set("redirect_uri", redirectURI)
	form.Set("code_verifier", codeVerifier)

	tokens, err := c.tokenRequest(ctx, form)
	if err != nil {
		return nil, err
	}
	account, err := c.lookupUser(ctx, tokens.Access)
	if err != nil {
		return nil, err
	}
	account.Tokens = tokens
	return []networks.Account{account}, nil
}

// RefreshTokens exchanges a refresh token for a new token pair. X rotates
// refresh tokens, so the returned Tokens carry the new refresh token.
func (c *Client) RefreshTokens(ctx context.Context, t networks.Tokens) (networks.Tokens, error) {
	if strings.TrimSpace(t.Refresh) == "" {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindAuthRevoked, Msg: "X refresh token is missing"}
	}
	form := url.Values{}
	form.Set("grant_type", "refresh_token")
	form.Set("refresh_token", t.Refresh)

	tokens, err := c.tokenRequest(ctx, form)
	if err != nil {
		return networks.Tokens{}, err
	}
	if strings.TrimSpace(tokens.Refresh) == "" {
		// Defensive: keep the old token if the provider did not rotate it.
		tokens.Refresh = t.Refresh
	}
	return tokens, nil
}

// tokenRequest POSTs a token form to X and maps the result onto Tokens.
func (c *Client) tokenRequest(ctx context.Context, form url.Values) (networks.Tokens, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiURL("/2/oauth2/token"), strings.NewReader(form.Encode()))
	if err != nil {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindTransient, Msg: "building X token request failed", Err: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	// Confidential client: HTTP Basic auth with the id and secret. RFC 6749
	// requires each value to be form-urlencoded before base64 encoding.
	req.SetBasicAuth(url.QueryEscape(c.clientID), url.QueryEscape(c.clientSecret))

	status, header, body, nerr := c.do(req)
	if nerr != nil {
		return networks.Tokens{}, nerr
	}
	if status == http.StatusBadRequest || status == http.StatusUnauthorized {
		// invalid_grant and friends mean the grant is dead; re-auth is required.
		return networks.Tokens{}, &networks.Error{
			Kind: networks.KindAuthRevoked,
			Msg:  apiMessage(body, "X rejected the OAuth grant"),
		}
	}
	if status < 200 || status >= 300 {
		return networks.Tokens{}, c.statusError(status, header, body)
	}

	var tr tokenResponse
	if err := decodeJSON(body, &tr); err != nil {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindTransient, Msg: "decoding X token response failed", Err: err}
	}
	if tr.Error != "" {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindAuthRevoked, Msg: apiMessage(body, tr.Error)}
	}
	if strings.TrimSpace(tr.AccessToken) == "" {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindTransient, Msg: "X token response did not include an access token"}
	}
	tokens := networks.Tokens{Access: tr.AccessToken, Refresh: tr.RefreshToken}
	if tr.ExpiresIn > 0 {
		exp := c.now().Add(time.Duration(tr.ExpiresIn) * time.Second)
		tokens.ExpiresAt = &exp
	}
	return tokens, nil
}

type userResponse struct {
	Data struct {
		ID              string `json:"id"`
		Name            string `json:"name"`
		Username        string `json:"username"`
		ProfileImageURL string `json:"profile_image_url"`
	} `json:"data"`
}

// lookupUser fetches the authenticated profile and builds the single X account.
func (c *Client) lookupUser(ctx context.Context, accessToken string) (networks.Account, error) {
	u, err := url.Parse(c.apiURL("/2/users/me"))
	if err != nil {
		return networks.Account{}, &networks.Error{Kind: networks.KindTransient, Msg: "building X user lookup URL failed", Err: err}
	}
	q := u.Query()
	q.Set("user.fields", "profile_image_url,username,name")
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return networks.Account{}, &networks.Error{Kind: networks.KindTransient, Msg: "building X user lookup request failed", Err: err}
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Accept", "application/json")

	status, header, body, nerr := c.do(req)
	if nerr != nil {
		return networks.Account{}, nerr
	}
	if status < 200 || status >= 300 {
		return networks.Account{}, c.statusError(status, header, body)
	}

	var ur userResponse
	if err := decodeJSON(body, &ur); err != nil {
		return networks.Account{}, &networks.Error{Kind: networks.KindTransient, Msg: "decoding X user response failed", Err: err}
	}
	if strings.TrimSpace(ur.Data.ID) == "" {
		return networks.Account{}, &networks.Error{Kind: networks.KindPermanent, Msg: "X user lookup returned no user"}
	}
	handle := ""
	if ur.Data.Username != "" {
		handle = "@" + strings.TrimPrefix(ur.Data.Username, "@")
	}
	return networks.Account{
		Network:     domain.NetworkX,
		ExternalID:  ur.Data.ID,
		DisplayName: ur.Data.Name,
		Handle:      handle,
		AvatarURL:   ur.Data.ProfileImageURL,
	}, nil
}
