// Package x implements the X (Twitter) network connector and publisher.
//
// It talks to the official X OAuth 2.0 endpoints and the v2 API. Every
// failure is returned as *networks.Error so the publishing engine can decide
// between retrying and giving up. Tokens and the client secret are never
// logged and never appear in an error message.
package x

import (
	"net/http"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/networks"
)

const (
	// DefaultAuthBaseURL is X's OAuth 2.0 authorization endpoint.
	DefaultAuthBaseURL = "https://twitter.com/i/oauth2/authorize"
	// DefaultAPIBaseURL is the base of the X API.
	DefaultAPIBaseURL = "https://api.x.com"

	// oauthScopes are the scopes lazypost needs: read the profile, write
	// tweets and media, and refresh tokens while the user is offline.
	oauthScopes = "tweet.read tweet.write users.read offline.access media.write"

	// maxResponseBytes caps how much of any API response we read.
	maxResponseBytes = 1 << 20
)

// Options configures a Client. Every field is optional; New fills in sane
// production defaults. Base URLs and Now are injectable for tests.
type Options struct {
	ClientID     string
	ClientSecret string
	// HTTPClient is used for every request. Defaults to a client with a 30s timeout.
	HTTPClient *http.Client
	// AuthBaseURL is the OAuth authorization endpoint. Defaults to DefaultAuthBaseURL.
	AuthBaseURL string
	// APIBaseURL is the X API base. Defaults to DefaultAPIBaseURL.
	APIBaseURL string
	// Now is the clock used for token expiry and rate-limit reset math.
	// Defaults to time.Now.
	Now func() time.Time
}

// Client is an X connector, publisher and token refresher. It is safe for
// concurrent use as long as its HTTPClient is.
type Client struct {
	clientID     string
	clientSecret string
	httpClient   *http.Client
	authBaseURL  string
	apiBaseURL   string
	now          func() time.Time
}

var (
	_ networks.Connector      = (*Client)(nil)
	_ networks.Publisher      = (*Client)(nil)
	_ networks.TokenRefresher = (*Client)(nil)
)

// New builds a Client from opts.
func New(opts Options) *Client {
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	authBase := strings.TrimRight(opts.AuthBaseURL, "/")
	if authBase == "" {
		authBase = DefaultAuthBaseURL
	}
	apiBase := strings.TrimRight(opts.APIBaseURL, "/")
	if apiBase == "" {
		apiBase = DefaultAPIBaseURL
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Client{
		clientID:     opts.ClientID,
		clientSecret: opts.ClientSecret,
		httpClient:   hc,
		authBaseURL:  authBase,
		apiBaseURL:   apiBase,
		now:          now,
	}
}

// apiURL joins an API path onto the configured base URL.
func (c *Client) apiURL(path string) string {
	return c.apiBaseURL + path
}
