package x

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/networks"
)

func TestXErrorMapping(t *testing.T) {
	resetAt := testNow.Add(42 * time.Second).Unix()

	cases := []struct {
		name       string
		status     int
		headers    map[string]string
		body       string
		wantKind   networks.ErrKind
		wantRetry  time.Duration
		wantMsgSub string
	}{
		{
			name:      "429 with Retry-After",
			status:    http.StatusTooManyRequests,
			headers:   map[string]string{"Retry-After": "7"},
			body:      `{"title":"Too Many Requests"}`,
			wantKind:  networks.KindRateLimited,
			wantRetry: 7 * time.Second,
		},
		{
			name:      "429 with x-rate-limit-reset",
			status:    http.StatusTooManyRequests,
			headers:   map[string]string{"x-rate-limit-reset": strconv.FormatInt(resetAt, 10)},
			body:      `{"title":"Too Many Requests"}`,
			wantKind:  networks.KindRateLimited,
			wantRetry: 42 * time.Second,
		},
		{
			name:     "401 unauthorized",
			status:   http.StatusUnauthorized,
			body:     `{"title":"Unauthorized","detail":"Unauthorized"}`,
			wantKind: networks.KindAuthRevoked,
		},
		{
			name:       "403 duplicate",
			status:     http.StatusForbidden,
			body:       `{"title":"Forbidden","detail":"You attempted to post duplicate content."}`,
			wantKind:   networks.KindPermanent,
			wantMsgSub: "duplicate content",
		},
		{
			name:       "400 validation",
			status:     http.StatusBadRequest,
			body:       `{"title":"Invalid Request","detail":"The text is too long."}`,
			wantKind:   networks.KindPermanent,
			wantMsgSub: "too long",
		},
		{
			name:     "500 server error",
			status:   http.StatusInternalServerError,
			body:     `{"title":"Internal Error"}`,
			wantKind: networks.KindTransient,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := startFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for k, v := range tc.headers {
					w.Header().Set(k, v)
				}
				writeJSON(w, tc.status, tc.body)
			}))
			c := newTestClient(srv.URL, "https://auth.example.test/authorize")

			_, err := c.Publish(context.Background(), networks.PublishRequest{
				Channel: testChannel("@alice"),
				Tokens:  testTokens(),
				Text:    "hello",
			})
			if err == nil {
				t.Fatal("Publish succeeded, want error")
			}
			ne := networks.AsError(err)
			if ne.Kind != tc.wantKind {
				t.Errorf("kind = %v, want %v", ne.Kind, tc.wantKind)
			}
			if ne.RetryAfter != tc.wantRetry {
				t.Errorf("retryAfter = %v, want %v", ne.RetryAfter, tc.wantRetry)
			}
			if tc.wantMsgSub != "" && !strings.Contains(ne.Msg, tc.wantMsgSub) {
				t.Errorf("msg = %q, want it to contain %q", ne.Msg, tc.wantMsgSub)
			}
		})
	}

	t.Run("connection refused", func(t *testing.T) {
		srv := startFake(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		closedURL := srv.URL
		srv.Close()

		c := newTestClient(closedURL, "https://auth.example.test/authorize")
		_, err := c.Publish(context.Background(), networks.PublishRequest{
			Channel: testChannel("@alice"),
			Tokens:  testTokens(),
			Text:    "hello",
		})
		if err == nil {
			t.Fatal("Publish succeeded, want error")
		}
		if ne := networks.AsError(err); ne.Kind != networks.KindTransient {
			t.Errorf("kind = %v, want transient", ne.Kind)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		srv := startFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(500 * time.Millisecond):
			}
		}))
		c := New(Options{
			ClientID:     "id",
			ClientSecret: "secret",
			APIBaseURL:   srv.URL,
			AuthBaseURL:  "https://auth.example.test/authorize",
			HTTPClient:   &http.Client{Timeout: 50 * time.Millisecond},
			Now:          func() time.Time { return testNow },
		})
		_, err := c.Publish(context.Background(), networks.PublishRequest{
			Channel: testChannel("@alice"),
			Tokens:  testTokens(),
			Text:    "hello",
		})
		if err == nil {
			t.Fatal("Publish succeeded, want timeout error")
		}
		if ne := networks.AsError(err); ne.Kind != networks.KindTransient {
			t.Errorf("kind = %v, want transient", ne.Kind)
		}
	})

	t.Run("caller cancellation", func(t *testing.T) {
		srv := startFake(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(500 * time.Millisecond):
			}
		}))
		c := newTestClient(srv.URL, "https://auth.example.test/authorize")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := c.Publish(ctx, networks.PublishRequest{
			Channel: testChannel("@alice"),
			Tokens:  testTokens(),
			Text:    "hello",
		})
		if err == nil {
			t.Fatal("Publish succeeded, want cancellation error")
		}
		ne := networks.AsError(err)
		if ne.Kind != networks.KindTransient {
			t.Errorf("kind = %v, want transient", ne.Kind)
		}
		if !errors.Is(err, context.Canceled) {
			t.Errorf("error does not wrap context.Canceled: %v", err)
		}
	})
}

func TestXTokensNotLogged(t *testing.T) {
	const (
		accessToken  = "SECRET_ACCESS_TOKEN_9f8e7d"
		refreshToken = "SECRET_REFRESH_TOKEN_1a2b3c"
		clientSecret = "SECRET_CLIENT_SECRET_4d5e6f"
		secretCode   = "SECRET_AUTH_CODE_7g8h9i"
	)

	mux := http.NewServeMux()
	mux.HandleFunc("/2/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		// Reject both the exchange and the refresh so every path errors.
		writeJSON(w, http.StatusBadRequest, `{"error":"invalid_grant","error_description":"Value passed for the token was invalid."}`)
	})
	mux.HandleFunc("/2/users/me", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusUnauthorized, `{"title":"Unauthorized"}`)
	})
	mux.HandleFunc("/2/tweets", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusUnauthorized, `{"title":"Unauthorized","detail":"Unauthorized"}`)
	})
	srv := startFake(t, mux)

	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	c := New(Options{
		ClientID:     "client-id",
		ClientSecret: clientSecret,
		APIBaseURL:   srv.URL,
		AuthBaseURL:  "https://auth.example.test/authorize",
		Now:          func() time.Time { return testNow },
	})

	var errs []error
	if _, err := c.Exchange(context.Background(), secretCode, "https://lazypost.test/cb", "verifier"); err != nil {
		errs = append(errs, err)
	} else {
		t.Fatal("Exchange succeeded, want error")
	}
	if _, err := c.RefreshTokens(context.Background(), networks.Tokens{Refresh: refreshToken}); err != nil {
		errs = append(errs, err)
	} else {
		t.Fatal("RefreshTokens succeeded, want error")
	}
	if _, err := c.Publish(context.Background(), networks.PublishRequest{
		Channel: testChannel("@alice"),
		Tokens:  networks.Tokens{Access: accessToken, Refresh: refreshToken},
		Text:    "hello",
	}); err != nil {
		errs = append(errs, err)
	} else {
		t.Fatal("Publish succeeded, want error")
	}

	// The client logs a redacted debug line for API failures; make sure that
	// line never contains credentials.
	if logs.Len() == 0 {
		t.Fatal("expected at least one debug log line from the failing publish")
	}
	outputs := []string{logs.String()}
	for _, err := range errs {
		outputs = append(outputs, err.Error())
		if ne := networks.AsError(err); ne.Err != nil {
			outputs = append(outputs, ne.Err.Error())
		}
	}
	secrets := []string{accessToken, refreshToken, clientSecret, secretCode}
	for _, out := range outputs {
		for _, secret := range secrets {
			if strings.Contains(out, secret) {
				t.Fatalf("output leaked a credential %q:\n%s", secret, out)
			}
		}
	}
}
