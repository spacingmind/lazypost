package x

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/networks"
)

// do sends req and returns the status, headers and (size-limited) body.
// Transport failures and context cancellation become transient errors. The
// response body is always closed here, so callers never handle it.
func (c *Client) do(req *http.Request) (status int, header http.Header, body []byte, nerr *networks.Error) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if cerr := req.Context().Err(); cerr != nil {
			return 0, nil, nil, &networks.Error{
				Kind: networks.KindTransient,
				Msg:  "request to X was canceled",
				Err:  fmt.Errorf("request to X was canceled: %w", cerr),
			}
		}
		return 0, nil, nil, &networks.Error{Kind: networks.KindTransient, Msg: "request to X failed", Err: err}
	}
	defer func() { _ = resp.Body.Close() }()

	body, err = io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		if cerr := req.Context().Err(); cerr != nil {
			return 0, nil, nil, &networks.Error{
				Kind: networks.KindTransient,
				Msg:  "request to X was canceled",
				Err:  fmt.Errorf("reading X response: %w", cerr),
			}
		}
		return 0, nil, nil, &networks.Error{Kind: networks.KindTransient, Msg: "reading X response failed", Err: err}
	}
	return resp.StatusCode, resp.Header, body, nil
}

// apiErrorBody covers the error shapes X returns across its endpoints.
type apiErrorBody struct {
	Title            string `json:"title"`
	Detail           string `json:"detail"`
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description"`
	Errors           []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// apiMessage extracts the most useful human-readable message from an error body.
func apiMessage(body []byte, fallback string) string {
	var e apiErrorBody
	if err := json.Unmarshal(body, &e); err == nil {
		for _, s := range []string{e.Detail, e.Title, e.ErrorDescription, e.Error} {
			if s = strings.TrimSpace(s); s != "" {
				return s
			}
		}
		if len(e.Errors) > 0 && strings.TrimSpace(e.Errors[0].Message) != "" {
			return strings.TrimSpace(e.Errors[0].Message)
		}
	}
	return fallback
}

// statusError maps a non-2xx API response onto the networks error taxonomy.
func (c *Client) statusError(status int, header http.Header, body []byte) *networks.Error {
	e := &networks.Error{}
	switch {
	case status == http.StatusTooManyRequests:
		e.Kind = networks.KindRateLimited
		e.Msg = apiMessage(body, "X rate limit exceeded")
		e.RetryAfter = c.retryAfter(header)
	case status == http.StatusUnauthorized:
		e.Kind = networks.KindAuthRevoked
		e.Msg = apiMessage(body, "X token is invalid or expired")
	case status >= 500:
		e.Kind = networks.KindTransient
		e.Msg = apiMessage(body, fmt.Sprintf("X server error (%d)", status))
	default:
		e.Kind = networks.KindPermanent
		e.Msg = apiMessage(body, fmt.Sprintf("X rejected the request (%d)", status))
	}
	slog.Default().Debug("x api request failed",
		"status", status,
		"kind", e.Kind.String(),
		"message", e.Msg,
	)
	return e
}

// retryAfter derives a wait duration from Retry-After or x-rate-limit-reset.
func (c *Client) retryAfter(header http.Header) time.Duration {
	if v := strings.TrimSpace(header.Get("Retry-After")); v != "" {
		if secs, err := strconv.ParseInt(v, 10, 64); err == nil && secs > 0 {
			return time.Duration(secs) * time.Second
		}
		if t, err := http.ParseTime(v); err == nil {
			if d := t.Sub(c.now()); d > 0 {
				return d
			}
		}
	}
	if v := strings.TrimSpace(header.Get("x-rate-limit-reset")); v != "" {
		if reset, err := strconv.ParseInt(v, 10, 64); err == nil {
			if d := time.Unix(reset, 0).Sub(c.now()); d > 0 {
				return d
			}
		}
	}
	return 0
}

// decodeJSON decodes a size-limited, possibly empty body defensively.
func decodeJSON(body []byte, v any) error {
	if len(body) == 0 {
		return errors.New("empty response body")
	}
	return json.Unmarshal(body, v)
}
