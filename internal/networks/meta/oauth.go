package meta

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

var _ networks.Connector = (*Client)(nil)

// accountFields is the /me/accounts field list: page identity, the page
// access token and the linked Instagram professional account.
const accountFields = "id,name,username,picture{url},access_token,instagram_business_account{id,username,name,profile_picture_url}"

// AuthURL builds the Facebook Login authorization URL. codeChallenge is
// ignored: Meta's OAuth flow does not use PKCE.
func (c *Client) AuthURL(state, redirectURI, codeChallenge string) string {
	_ = codeChallenge // no PKCE
	q := url.Values{}
	q.Set("client_id", c.appID)
	q.Set("redirect_uri", redirectURI)
	q.Set("response_type", "code")
	q.Set("scope", oauthScopes)
	q.Set("state", state)
	return c.dialogURL() + "?" + q.Encode()
}

// UsesPKCE reports that Meta's OAuth flow does not use PKCE.
func (c *Client) UsesPKCE() bool { return false }

type accessTokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int64  `json:"expires_in"`
}

// Exchange trades the authorization code for accounts. It upgrades the code
// to a short-lived user token, exchanges that for a long-lived user token,
// then lists the manageable Pages and their linked Instagram professional
// accounts. codeVerifier is ignored; Meta does not use PKCE.
func (c *Client) Exchange(ctx context.Context, code, redirectURI, codeVerifier string) ([]networks.Account, error) {
	_ = codeVerifier // no PKCE
	short, err := c.requestUserToken(ctx, code, redirectURI)
	if err != nil {
		return nil, err
	}
	long, err := c.exchangeLongLivedToken(ctx, short)
	if err != nil {
		return nil, err
	}
	return c.listAccounts(ctx, long)
}

// requestUserToken trades the authorization code for a short-lived user token.
func (c *Client) requestUserToken(ctx context.Context, code, redirectURI string) (string, error) {
	params := url.Values{}
	params.Set("client_id", c.appID)
	params.Set("client_secret", c.appSecret)
	params.Set("redirect_uri", redirectURI)
	params.Set("code", code)
	return c.tokenCall(ctx, params)
}

// exchangeLongLivedToken upgrades a short-lived user token to a long-lived one.
func (c *Client) exchangeLongLivedToken(ctx context.Context, shortLived string) (string, error) {
	params := url.Values{}
	params.Set("grant_type", "fb_exchange_token")
	params.Set("client_id", c.appID)
	params.Set("client_secret", c.appSecret)
	params.Set("fb_exchange_token", shortLived)
	return c.tokenCall(ctx, params)
}

// tokenCall GETs {Graph}/{ver}/oauth/access_token with params and returns the
// access token. These calls are authenticated by the app credentials, so no
// appsecret_proof is involved.
func (c *Client) tokenCall(ctx context.Context, params url.Values) (string, error) {
	secrets := []string{c.appSecret, params.Get("code"), params.Get("fb_exchange_token")}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.graphURL("/oauth/access_token")+"?"+params.Encode(), nil)
	if err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "building Meta token request failed", Err: err}
	}
	req.Header.Set("Accept", "application/json")
	body, nerr := c.graphDo(req, secrets...)
	if nerr != nil {
		return "", nerr
	}
	var tr accessTokenResponse
	if err := decodeJSON(body, &tr); err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "decoding Meta token response failed", Err: err}
	}
	if strings.TrimSpace(tr.AccessToken) == "" {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "Meta token response did not include an access token"}
	}
	return tr.AccessToken, nil
}

// pictureField covers both picture shapes Graph returns: {"url": ...} and the
// nested {"data": {"url": ...}}.
type pictureField struct {
	URL  string `json:"url"`
	Data *struct {
		URL string `json:"url"`
	} `json:"data"`
}

func (p pictureField) pictureURL() string {
	if p.URL != "" {
		return p.URL
	}
	if p.Data != nil {
		return p.Data.URL
	}
	return ""
}

type instagramBusinessAccount struct {
	ID                string `json:"id"`
	Username          string `json:"username"`
	Name              string `json:"name"`
	ProfilePictureURL string `json:"profile_picture_url"`
}

type pageAccount struct {
	ID          string                    `json:"id"`
	Name        string                    `json:"name"`
	Username    string                    `json:"username"`
	AccessToken string                    `json:"access_token"`
	Picture     pictureField              `json:"picture"`
	Instagram   *instagramBusinessAccount `json:"instagram_business_account"`
}

type accountsPage struct {
	Data   []pageAccount `json:"data"`
	Paging *struct {
		Next string `json:"next"`
	} `json:"paging"`
}

// pageMetaRef is the MetaJSON payload carried by both a Page account and its
// linked Instagram account.
type pageMetaRef struct {
	PageID string `json:"page_id"`
}

func pageMetaJSON(pageID string) string {
	b, err := json.Marshal(pageMetaRef{PageID: pageID})
	if err != nil {
		return ""
	}
	return string(b)
}

// listAccounts walks /me/accounts (following same-host paging links, at most
// maxAccountPages requests) and builds one Account per Page plus one per
// linked Instagram professional account. Both authenticate with the Page
// token, which does not expire.
func (c *Client) listAccounts(ctx context.Context, userToken string) ([]networks.Account, error) {
	var accounts []networks.Account
	next := c.graphURL("/me/accounts")
	for page := 0; page < maxAccountPages; page++ {
		u, err := url.Parse(next)
		if err != nil {
			return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building Meta accounts request failed", Err: err}
		}
		q := u.Query()
		q.Set("fields", accountFields)
		q.Set("access_token", userToken)
		if proof := c.proof(userToken); proof != "" {
			q.Set("appsecret_proof", proof)
		}
		u.RawQuery = q.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building Meta accounts request failed", Err: err}
		}
		req.Header.Set("Accept", "application/json")
		body, nerr := c.graphDo(req, userToken, c.appSecret)
		if nerr != nil {
			return nil, nerr
		}

		var resp accountsPage
		if err := decodeJSON(body, &resp); err != nil {
			return nil, &networks.Error{Kind: networks.KindTransient, Msg: "decoding Meta accounts response failed", Err: err}
		}
		for _, p := range resp.Data {
			if strings.TrimSpace(p.ID) == "" || strings.TrimSpace(p.AccessToken) == "" {
				continue // defensive: a Page without a token is unusable
			}
			accounts = append(accounts, pageAccountFor(p))
			if p.Instagram != nil && strings.TrimSpace(p.Instagram.ID) != "" {
				accounts = append(accounts, instagramAccountFor(p))
			}
		}
		if resp.Paging == nil || strings.TrimSpace(resp.Paging.Next) == "" {
			break
		}
		safe, ok := c.sameHostURL(resp.Paging.Next)
		if !ok {
			break // never follow paging links off the Graph host
		}
		next = safe
	}
	return accounts, nil
}

// sameHostURL validates that raw is on the configured Graph host with the SAME
// scheme (a paging link that downgrades https to http would carry the access
// token and appsecret_proof in clear text) and returns it unchanged.
func (c *Client) sameHostURL(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", false
	}
	base, err := url.Parse(c.graphBaseURL)
	if err != nil || u.Host != base.Host || !strings.EqualFold(u.Scheme, base.Scheme) {
		return "", false
	}
	return u.String(), true
}

// pageAccountFor builds the Facebook Page account for one /me/accounts entry.
func pageAccountFor(p pageAccount) networks.Account {
	handle := strings.TrimSpace(p.Username)
	if handle == "" {
		handle = strings.TrimSpace(p.Name)
	}
	return networks.Account{
		Network:     domain.NetworkFacebookPage,
		ExternalID:  p.ID,
		DisplayName: p.Name,
		Handle:      handle,
		AvatarURL:   p.Picture.pictureURL(),
		Tokens:      networks.Tokens{Access: p.AccessToken}, // Page tokens do not expire
		MetaJSON:    pageMetaJSON(p.ID),
	}
}

// instagramAccountFor builds the Instagram account for a Page's linked
// instagram_business_account, authenticated with that Page's token.
func instagramAccountFor(p pageAccount) networks.Account {
	ig := p.Instagram
	handle := strings.TrimSpace(ig.Username)
	if handle != "" {
		handle = "@" + strings.TrimPrefix(handle, "@")
	}
	name := strings.TrimSpace(ig.Name)
	if name == "" {
		name = strings.TrimSpace(ig.Username)
	}
	return networks.Account{
		Network:     domain.NetworkInstagram,
		ExternalID:  ig.ID,
		DisplayName: name,
		Handle:      handle,
		AvatarURL:   ig.ProfilePictureURL,
		Tokens:      networks.Tokens{Access: p.AccessToken}, // the Page token manages the IG account
		MetaJSON:    pageMetaJSON(p.ID),
	}
}
