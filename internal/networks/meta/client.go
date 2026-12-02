// Package meta implements the Meta network client for lazypost: the OAuth
// connector for Facebook Login and the publishers for Facebook Pages and
// Instagram professional accounts, talking to the Graph API.
//
// Every failure is returned as *networks.Error so the publishing engine can
// decide between retrying and giving up. Access tokens and the app secret
// are never logged and never appear in error text: everything that leaves
// this package is scrubbed. Base URLs are injectable, so tests run entirely
// against httptest fakes and no code here calls real Meta endpoints.
package meta

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
)

const (
	// DefaultGraphVersion is the Graph API version lazypost talks to.
	DefaultGraphVersion = "v23.0"
	// DefaultAuthBaseURL is Facebook Login's host.
	DefaultAuthBaseURL = "https://www.facebook.com"
	// DefaultGraphBaseURL is the Graph API host.
	DefaultGraphBaseURL = "https://graph.facebook.com"

	// DefaultPollInterval and DefaultPollTimeout control how long Instagram
	// container status is polled and how often.
	DefaultPollInterval = 3 * time.Second
	DefaultPollTimeout  = 90 * time.Second

	// oauthScopes are the permissions lazypost requests: list and post to
	// Pages, read Page engagement, read the linked Instagram professional
	// account and publish content to it.
	oauthScopes = "pages_show_list,pages_manage_posts,pages_read_engagement,instagram_basic,instagram_content_publish,business_management"

	// maxResponseBytes caps how much of any API response we read.
	maxResponseBytes = 1 << 20

	// maxAccountPages caps how many /me/accounts pages lazypost follows.
	maxAccountPages = 10
)

// Options configures a Client. Every field is optional; New fills in
// production defaults. Base URLs, Now, the polling knobs and Sleep are
// injectable so tests run against httptest fakes without real sleeping.
type Options struct {
	AppID     string
	AppSecret string
	// GraphVersion is the Graph API version path segment. Defaults to v23.0.
	GraphVersion string
	// HTTPClient is used for every request. Defaults to a 30s-timeout client.
	HTTPClient *http.Client
	// AuthBaseURL defaults to https://www.facebook.com.
	AuthBaseURL string
	// GraphBaseURL defaults to https://graph.facebook.com.
	GraphBaseURL string
	// Now is the clock used for rate-limit and poll-deadline math.
	Now func() time.Time
	// PollInterval is how often Instagram container status is polled.
	PollInterval time.Duration
	// PollTimeout bounds Instagram container status polling.
	PollTimeout time.Duration
	// Sleep waits between polls. The default is a context-aware timer;
	// tests inject a no-op.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Client is the Meta connector: it implements the Facebook Login OAuth flow
// and carries the configuration the Facebook and Instagram publishers, built
// from it, share. It is safe for concurrent use as long as its HTTPClient is.
// Meta tokens do not expire in a way lazypost can refresh, so it deliberately
// does not implement networks.TokenRefresher.
type Client struct {
	appID        string
	appSecret    string
	graphVersion string
	httpClient   *http.Client
	authBaseURL  string
	graphBaseURL string
	now          func() time.Time
	pollInterval time.Duration
	pollTimeout  time.Duration
	sleep        func(context.Context, time.Duration) error
}

// New builds a Client from opts, filling in defaults for anything unset.
func New(opts Options) *Client {
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	version := strings.Trim(strings.TrimSpace(opts.GraphVersion), "/")
	if version == "" {
		version = DefaultGraphVersion
	}
	authBase := strings.TrimRight(opts.AuthBaseURL, "/")
	if authBase == "" {
		authBase = DefaultAuthBaseURL
	}
	graphBase := strings.TrimRight(opts.GraphBaseURL, "/")
	if graphBase == "" {
		graphBase = DefaultGraphBaseURL
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	pollInterval := opts.PollInterval
	if pollInterval <= 0 {
		pollInterval = DefaultPollInterval
	}
	pollTimeout := opts.PollTimeout
	if pollTimeout <= 0 {
		pollTimeout = DefaultPollTimeout
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = sleepContext
	}
	return &Client{
		appID:        opts.AppID,
		appSecret:    opts.AppSecret,
		graphVersion: version,
		httpClient:   hc,
		authBaseURL:  authBase,
		graphBaseURL: graphBase,
		now:          now,
		pollInterval: pollInterval,
		pollTimeout:  pollTimeout,
		sleep:        sleep,
	}
}

// dialogURL is the Facebook Login authorization endpoint.
func (c *Client) dialogURL() string {
	return c.authBaseURL + "/" + c.graphVersion + "/dialog/oauth"
}

// graphURL joins a path (with a leading slash) onto the Graph base and version.
func (c *Client) graphURL(path string) string {
	return c.graphBaseURL + "/" + c.graphVersion + path
}

// proof is the appsecret_proof for an access token: hex(HMAC-SHA256(token,
// appSecret)). Every Graph call made with an access token carries it.
func (c *Client) proof(accessToken string) string {
	if c.appSecret == "" || accessToken == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(c.appSecret))
	_, _ = mac.Write([]byte(accessToken))
	return hex.EncodeToString(mac.Sum(nil))
}

// sleepContext waits for d, or until ctx is canceled.
func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
