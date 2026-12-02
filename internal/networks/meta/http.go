package meta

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

// secretParamRe matches token-bearing query parameters in the raw URLs that
// leak into net/http transport error strings.
var secretParamRe = regexp.MustCompile(`(?i)(access_token|fb_exchange_token|client_secret|appsecret_proof)=[^&"'\s]+`)

// scrub redacts every secret in secrets, plus any token-looking query
// parameter, from text that may end up in user-visible error messages or
// logs. net/http errors can contain the full request URL, so this is applied
// to anything that leaves the package.
func scrub(s string, secrets ...string) string {
	for _, sec := range secrets {
		if sec != "" {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	return secretParamRe.ReplaceAllString(s, "$1=[REDACTED]")
}

// do sends req and returns the status, headers and (size-limited) body.
// Transport failures and context cancellation become transient errors whose
// text is scrubbed of every secret. The body is always closed here, so
// callers never handle it.
func (c *Client) do(req *http.Request, secrets ...string) (int, http.Header, []byte, *networks.Error) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if cerr := req.Context().Err(); cerr != nil {
			return 0, nil, nil, &networks.Error{
				Kind: networks.KindTransient,
				Msg:  "request to Meta was canceled",
				Err:  fmt.Errorf("request to Meta was canceled: %w", cerr),
			}
		}
		return 0, nil, nil, &networks.Error{
			Kind: networks.KindTransient,
			Msg:  "request to Meta failed",
			Err:  errors.New(scrub(err.Error(), secrets...)),
		}
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		if cerr := req.Context().Err(); cerr != nil {
			return 0, nil, nil, &networks.Error{
				Kind: networks.KindTransient,
				Msg:  "request to Meta was canceled",
				Err:  fmt.Errorf("reading Meta response: %w", cerr),
			}
		}
		return 0, nil, nil, &networks.Error{
			Kind: networks.KindTransient,
			Msg:  "reading Meta response failed",
			Err:  errors.New(scrub(err.Error(), secrets...)),
		}
	}
	return resp.StatusCode, resp.Header, body, nil
}

// graphDo sends req and returns the 2xx body, mapping transport failures and
// non-2xx responses onto the error taxonomy. secrets are scrubbed from any
// error text.
func (c *Client) graphDo(req *http.Request, secrets ...string) ([]byte, *networks.Error) {
	status, header, body, nerr := c.do(req, secrets...)
	if nerr != nil {
		return nil, nerr
	}
	if status < 200 || status >= 300 {
		return nil, c.graphCallError(status, header, body, secrets...)
	}
	return body, nil
}

// graphGet performs a GET against a Graph path with the access token and
// appsecret_proof attached, and returns the 2xx body.
func (c *Client) graphGet(ctx context.Context, access, path string, params url.Values) ([]byte, *networks.Error) {
	params.Set("access_token", access)
	if proof := c.proof(access); proof != "" {
		params.Set("appsecret_proof", proof)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.graphURL(path)+"?"+params.Encode(), nil)
	if err != nil {
		return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building Meta request failed", Err: err}
	}
	req.Header.Set("Accept", "application/json")
	return c.graphDo(req, access, c.appSecret)
}

// graphPostForm POSTs form values against a Graph path with the access token
// and appsecret_proof attached, and returns the 2xx body.
func (c *Client) graphPostForm(ctx context.Context, access, path string, form url.Values) ([]byte, *networks.Error) {
	form.Set("access_token", access)
	if proof := c.proof(access); proof != "" {
		form.Set("appsecret_proof", proof)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.graphURL(path), strings.NewReader(form.Encode()))
	if err != nil {
		return nil, &networks.Error{Kind: networks.KindTransient, Msg: "building Meta request failed", Err: err}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	return c.graphDo(req, access, c.appSecret)
}

// idResponse covers the {"id": ..., "post_id": ...} shape Graph returns for
// photo uploads, feed posts and media containers.
type idResponse struct {
	ID     string `json:"id"`
	PostID string `json:"post_id"`
}

// postID prefers the feed post id over the object id.
func (r idResponse) postID() string {
	if r.PostID != "" {
		return r.PostID
	}
	return r.ID
}

// bodyID extracts the "id" field of a 2xx Graph response.
func bodyID(body []byte) (string, *networks.Error) {
	var r idResponse
	if err := decodeJSON(body, &r); err != nil {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "decoding Meta response failed", Err: err}
	}
	if strings.TrimSpace(r.ID) == "" {
		return "", &networks.Error{Kind: networks.KindTransient, Msg: "Meta response returned no id"}
	}
	return r.ID, nil
}

// isRateLimitCode reports whether a Graph error code means "slow down".
func isRateLimitCode(code int) bool {
	switch code {
	case 4, 17, 32, 613:
		return true
	}
	return code >= 80001 && code <= 80014
}

// graphCallError maps a non-2xx Graph response onto the error taxonomy.
// Graph error codes:
//   - 190 (subcodes 458/460/463/467): token invalid, expired or revoked.
//   - 4, 17, 32, 613, 80001-80014: rate limited.
//   - 1, 2: transient server-side trouble.
//   - 100, 200-299, 368, 10 and anything else: a permanent rejection.
//
// HTTP 5xx without a Graph error object is transient; other 4xx are permanent.
func (c *Client) graphCallError(status int, header http.Header, body []byte, secrets ...string) *networks.Error {
	var env struct {
		Error *struct {
			Message      string `json:"message"`
			Type         string `json:"type"`
			Code         int    `json:"code"`
			ErrorSubcode int    `json:"error_subcode"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &env) // a non-JSON body simply leaves env.Error nil

	e := &networks.Error{}
	if g := env.Error; g != nil {
		msg := scrub(strings.TrimSpace(g.Message), secrets...)
		switch {
		case g.Code == 190:
			e.Kind = networks.KindAuthRevoked
			e.Msg = orDefault(msg, "Meta access token is invalid or expired")
		case isRateLimitCode(g.Code):
			e.Kind = networks.KindRateLimited
			e.Msg = orDefault(msg, "Meta rate limit exceeded")
			e.RetryAfter = retryAfter(header, c.now())
		case g.Code == 1 || g.Code == 2:
			e.Kind = networks.KindTransient
			e.Msg = orDefault(msg, "Meta transient server error")
		default:
			e.Kind = networks.KindPermanent
			e.Msg = orDefault(msg, "Meta rejected the request")
		}
		e.Err = fmt.Errorf("graph error code=%d subcode=%d type=%s", g.Code, g.ErrorSubcode, g.Type)
	} else {
		if status >= 500 {
			e.Kind = networks.KindTransient
			e.Msg = fmt.Sprintf("Meta server error (%d)", status)
		} else {
			e.Kind = networks.KindPermanent
			e.Msg = fmt.Sprintf("Meta rejected the request (%d)", status)
		}
		e.Err = fmt.Errorf("http status %d", status)
	}
	slog.Default().Debug("meta api request failed",
		"status", status,
		"kind", e.Kind.String(),
		"message", e.Msg,
	)
	return e
}

// retryAfter derives a wait duration from the Retry-After header; 0 means
// unknown and lets the engine use its own backoff.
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

// orDefault returns s, or fallback when s is blank.
func orDefault(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// decodeJSON decodes a possibly empty body defensively.
func decodeJSON(body []byte, v any) error {
	if len(body) == 0 {
		return errors.New("empty response body")
	}
	return json.Unmarshal(body, v)
}
