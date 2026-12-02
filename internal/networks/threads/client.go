// Package threads implements the Threads network client for lazypost: the
// official Threads OAuth flow, the container publishing flow and token
// refresh. It implements networks.Connector, networks.Publisher and
// networks.TokenRefresher.
//
// Every failure is returned as *networks.Error so the publishing engine can
// decide between retrying and giving up. Tokens are never logged and never
// put in error text: everything that leaves this package is scrubbed. Base
// URLs, clock and polling are injectable, so tests run entirely against
// httptest fakes and no code here calls a real Threads/Meta endpoint.
package threads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/networks"
)

const (
	// DefaultAuthBaseURL is the Threads authorize host.
	DefaultAuthBaseURL = "https://threads.net"
	// DefaultGraphBaseURL is the Threads Graph API host.
	DefaultGraphBaseURL = "https://graph.threads.net"
	// DefaultGraphVersion is the version path used for profile and publishing.
	DefaultGraphVersion = "v1.0"

	// DefaultPollInterval and DefaultPollTimeout bound container polling.
	DefaultPollInterval = 3 * time.Second
	DefaultPollTimeout  = 90 * time.Second

	// oauthScopes are the only scopes lazypost asks for.
	oauthScopes = "threads_basic,threads_content_publish"

	// fallbackURL is used when a published post has no retrievable permalink.
	fallbackURL = "https://www.threads.net/"

	// maxResponseBytes caps how much of any API response we read.
	maxResponseBytes = 1 << 20
)

// Options configures a Client. Every field is optional; New fills in defaults.
// Base URLs, Now, polling and Sleep are injectable so tests need no sleeping.
type Options struct {
	AppID     string
	AppSecret string
	// HTTPClient is used for every request. Defaults to a 30s-timeout client.
	HTTPClient *http.Client
	// AuthBaseURL defaults to https://threads.net.
	AuthBaseURL string
	// GraphBaseURL defaults to https://graph.threads.net.
	GraphBaseURL string
	// GraphVersion is the API version path segment. Defaults to v1.0.
	GraphVersion string
	// Now is the clock for expiry and poll-deadline math.
	Now func() time.Time
	// PollInterval is how often container status is polled.
	PollInterval time.Duration
	// PollTimeout bounds container status polling.
	PollTimeout time.Duration
	// Sleep waits between polls; tests inject a no-op.
	Sleep func(ctx context.Context, d time.Duration) error
}

// Client is the Threads connector, publisher and token refresher. It is safe
// for concurrent use as long as its HTTPClient is.
type Client struct {
	appID        string
	appSecret    string
	httpClient   *http.Client
	authBaseURL  string
	graphBaseURL string
	graphVersion string
	now          func() time.Time
	pollInterval time.Duration
	pollTimeout  time.Duration
	sleep        func(context.Context, time.Duration) error
}

var (
	_ networks.Connector      = (*Client)(nil)
	_ networks.Publisher      = (*Client)(nil)
	_ networks.TokenRefresher = (*Client)(nil)
)

// New builds a Client from opts, filling in defaults for anything unset.
func New(opts Options) *Client {
	hc := opts.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	authBase := strings.TrimRight(opts.AuthBaseURL, "/")
	if authBase == "" {
		authBase = DefaultAuthBaseURL
	}
	graphBase := strings.TrimRight(opts.GraphBaseURL, "/")
	if graphBase == "" {
		graphBase = DefaultGraphBaseURL
	}
	version := strings.Trim(strings.TrimSpace(opts.GraphVersion), "/")
	if version == "" {
		version = DefaultGraphVersion
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	interval := opts.PollInterval
	if interval <= 0 {
		interval = DefaultPollInterval
	}
	timeout := opts.PollTimeout
	if timeout <= 0 {
		timeout = DefaultPollTimeout
	}
	sleep := opts.Sleep
	if sleep == nil {
		sleep = sleepContext
	}
	return &Client{
		appID:        opts.AppID,
		appSecret:    opts.AppSecret,
		httpClient:   hc,
		authBaseURL:  authBase,
		graphBaseURL: graphBase,
		graphVersion: version,
		now:          now,
		pollInterval: interval,
		pollTimeout:  timeout,
		sleep:        sleep,
	}
}

// authURL is the Threads OAuth authorize endpoint.
func (c *Client) authURL() string { return c.authBaseURL + "/oauth/authorize" }

// graphURL joins a path onto the versioned Graph API root.
func (c *Client) graphURL(path string) string {
	return c.graphBaseURL + "/" + c.graphVersion + path
}

// tokenURL joins a path onto the unversioned Graph root (token endpoints).
func (c *Client) tokenURL(path string) string { return c.graphBaseURL + path }

// secretParamRe matches credential-bearing query parameters that leak into
// net/http transport error strings.
var secretParamRe = regexp.MustCompile(`(?i)(access_token|client_secret|code|grant_type)=[^&"'\s]+`)

// scrub removes secrets from text that may end up in user-visible errors.
func scrub(s string, secrets ...string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	return secretParamRe.ReplaceAllString(s, "$1=[REDACTED]")
}

// do sends req and returns status, headers and a size-limited body. The body
// is always closed here. Transport failures are transient and scrubbed.
func (c *Client) do(req *http.Request, secrets ...string) (int, http.Header, []byte, *networks.Error) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if cerr := req.Context().Err(); cerr != nil {
			return 0, nil, nil, &networks.Error{
				Kind: networks.KindTransient, Msg: "request to Threads was canceled",
				Err: fmt.Errorf("request to Threads was canceled: %w", cerr),
			}
		}
		return 0, nil, nil, &networks.Error{
			Kind: networks.KindTransient, Msg: "request to Threads failed",
			Err: errors.New(scrub(err.Error(), secrets...)),
		}
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return 0, nil, nil, &networks.Error{
			Kind: networks.KindTransient, Msg: "reading Threads response failed",
			Err: errors.New(scrub(err.Error(), secrets...)),
		}
	}
	return resp.StatusCode, resp.Header, body, nil
}

// graphDo returns the 2xx body or maps the failure onto the error taxonomy.
func (c *Client) graphDo(req *http.Request, secrets ...string) ([]byte, *networks.Error) {
	status, header, body, nerr := c.do(req, secrets...)
	if nerr != nil {
		return nil, nerr
	}
	if status < 200 || status >= 300 {
		return nil, c.callError(status, header, body, secrets...)
	}
	return body, nil
}

// graphGet performs a versioned GET with the access token attached.
func (c *Client) graphGet(ctx context.Context, access, path string, params url.Values) ([]byte, *networks.Error) {
	params.Set("access_token", access)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.graphURL(path)+"?"+params.Encode(), nil)
	if err != nil {
		return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building Threads request failed", Err: err}
	}
	req.Header.Set("Accept", "application/json")
	return c.graphDo(req, access, c.appSecret)
}

// graphPostForm performs a versioned form POST with the access token attached.
func (c *Client) graphPostForm(ctx context.Context, access, path string, form url.Values) ([]byte, *networks.Error) {
	form.Set("access_token", access)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.graphURL(path), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building Threads request failed", Err: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	return c.graphDo(req, access, c.appSecret)
}

// isRateLimitCode reports whether a Graph code means "slow down".
func isRateLimitCode(code int) bool {
	switch code {
	case 4, 17, 32, 613:
		return true
	}
	return false
}

// graphError is the object form of a Graph API error response.
type graphError struct {
	Message      string `json:"message"`
	Type         string `json:"type"`
	Code         int    `json:"code"`
	ErrorSubcode int    `json:"error_subcode"`
}

// callError maps a non-2xx response onto the error taxonomy. HTTP 429 and
// Graph codes 4/17/32/613 are rate limits; 190 is an invalid/revoked token;
// 1/2 and 5xx are transient; 100 and other 4xx are permanent. Only status and
// kind are logged, so no token can ever reach the log.
func (c *Client) callError(status int, header http.Header, body []byte, secrets ...string) *networks.Error {
	// The "error" field is either an object with a Graph code or a flat string.
	// Decode it as raw JSON first: unmarshalling a string into a struct pointer
	// would allocate the pointer even though the value is not an object.
	var env struct {
		Error json.RawMessage `json:"error"`
	}
	_ = json.Unmarshal(body, &env) // a non-JSON body simply leaves env.Error empty
	var g *graphError
	if len(env.Error) > 0 && env.Error[0] == '{' {
		var parsed graphError
		if err := json.Unmarshal(env.Error, &parsed); err == nil {
			g = &parsed
		}
	}
	var flatErr string
	if len(env.Error) > 0 && env.Error[0] == '"' {
		_ = json.Unmarshal(env.Error, &flatErr)
	}
	flatErr = strings.ToLower(strings.TrimSpace(flatErr))

	e := &networks.Error{}
	switch {
	case status == http.StatusTooManyRequests:
		e.Kind = networks.KindRateLimited
		e.Msg = "Threads rate limit exceeded"
		e.RetryAfter = retryAfter(header, c.now())
	case g == nil && (flatErr == "invalid_token" ||
		strings.Contains(flatErr, "invalid oauth access token") ||
		strings.Contains(flatErr, "invalid access token")):
		e.Kind = networks.KindAuthRevoked
		e.Msg = "Threads access token is invalid or expired"
	case g != nil && g.Code == 190:
		e.Kind = networks.KindAuthRevoked
		e.Msg = orDefault(scrub(strings.TrimSpace(g.Message), secrets...), "Threads access token is invalid or expired")
	case g != nil && isRateLimitCode(g.Code):
		e.Kind = networks.KindRateLimited
		e.Msg = orDefault(scrub(strings.TrimSpace(g.Message), secrets...), "Threads rate limit exceeded")
		e.RetryAfter = retryAfter(header, c.now())
	case g != nil && (g.Code == 1 || g.Code == 2):
		e.Kind = networks.KindTransient
		e.Msg = orDefault(scrub(strings.TrimSpace(g.Message), secrets...), "Threads transient server error")
	case g != nil:
		e.Kind = networks.KindPermanent
		e.Msg = orDefault(scrub(strings.TrimSpace(g.Message), secrets...), "Threads rejected the request")
	case status >= 500:
		e.Kind = networks.KindTransient
		e.Msg = fmt.Sprintf("Threads server error (%d)", status)
	default:
		e.Kind = networks.KindPermanent
		e.Msg = fmt.Sprintf("Threads rejected the request (%d)", status)
	}
	slog.Default().Debug("threads api request failed", "status", status, "kind", e.Kind.String())
	return e
}

// retryAfter derives a wait duration from Retry-After; 0 means "use backoff".
func retryAfter(header http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(header.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := t.Sub(now); d > 0 {
			return d
		}
	}
	return 0
}

func orDefault(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func decodeJSON(body []byte, v any) error {
	if len(body) == 0 {
		return errors.New("empty response body")
	}
	return json.Unmarshal(body, v)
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
