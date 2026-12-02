package meta

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/networks"
)

func TestMetaErrorMapping(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		retryAfter string // Retry-After header value, "" = absent
		body       string
		wantKind   networks.ErrKind
		wantRetry  time.Duration
	}{
		{
			name:     "code 190 is auth revoked",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"Error validating access token","type":"OAuthException","code":190,"error_subcode":463}}`,
			wantKind: networks.KindAuthRevoked,
		},
		{
			name:     "code 190 subcode 458 is auth revoked",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"session invalidated","type":"OAuthException","code":190,"error_subcode":458}}`,
			wantKind: networks.KindAuthRevoked,
		},
		{
			name:       "code 4 is rate limited with Retry-After",
			status:     http.StatusBadRequest,
			retryAfter: "42",
			body:       `{"error":{"message":"Application request limit reached","type":"OAuthException","code":4}}`,
			wantKind:   networks.KindRateLimited,
			wantRetry:  42 * time.Second,
		},
		{
			name:     "code 17 is rate limited without Retry-After",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"user request limit reached","type":"OAuthException","code":17}}`,
			wantKind: networks.KindRateLimited,
		},
		{
			name:     "code 613 is rate limited",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"calls-per-second cap","type":"OAuthException","code":613}}`,
			wantKind: networks.KindRateLimited,
		},
		{
			name:     "code 80007 is rate limited",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"temporary block","type":"OAuthException","code":80007}}`,
			wantKind: networks.KindRateLimited,
		},
		{
			name:     "code 100 is permanent",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"invalid parameter","type":"OAuthException","code":100}}`,
			wantKind: networks.KindPermanent,
		},
		{
			name:     "code 200 is permanent",
			status:   http.StatusForbidden,
			body:     `{"error":{"message":"permission denied","type":"OAuthException","code":200}}`,
			wantKind: networks.KindPermanent,
		},
		{
			name:     "code 368 is permanent",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"blocked for policy violation","type":"OAuthException","code":368}}`,
			wantKind: networks.KindPermanent,
		},
		{
			name:     "code 2 is transient",
			status:   http.StatusBadRequest,
			body:     `{"error":{"message":"temporary service issue","type":"OAuthException","code":2}}`,
			wantKind: networks.KindTransient,
		},
		{
			name:     "http 500 without graph error body is transient",
			status:   http.StatusInternalServerError,
			body:     ``,
			wantKind: networks.KindTransient,
		},
		{
			name:     "other 4xx without graph error body is permanent",
			status:   http.StatusForbidden,
			body:     ``,
			wantKind: networks.KindPermanent,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := startFake(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.retryAfter != "" {
					w.Header().Set("Retry-After", tc.retryAfter)
				}
				writeJSON(w, tc.status, tc.body)
			}))
			c := newTestClient("", srv.URL)

			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/v23.0/some/node", nil)
			if err != nil {
				t.Fatalf("building request: %v", err)
			}
			nerr := func() *networks.Error {
				_, nerr := c.graphDo(req, "token-value", testAppSecret)
				return nerr
			}()
			if nerr == nil {
				t.Fatal("graphDo unexpectedly succeeded")
			}
			if nerr.Kind != tc.wantKind {
				t.Errorf("kind = %v, want %v (error: %v)", nerr.Kind, tc.wantKind, nerr)
			}
			if nerr.RetryAfter != tc.wantRetry {
				t.Errorf("retry after = %v, want %v", nerr.RetryAfter, tc.wantRetry)
			}
		})
	}

	t.Run("connection refused is transient", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		base := srv.URL
		srv.Close()

		c := New(Options{GraphBaseURL: base, Now: testNow})
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, base+"/v23.0/me", nil)
		if err != nil {
			t.Fatalf("building request: %v", err)
		}
		_, nerr := c.graphDo(req, "token-value", testAppSecret)
		if nerr == nil {
			t.Fatal("graphDo unexpectedly succeeded against a closed server")
		}
		if nerr.Kind != networks.KindTransient {
			t.Errorf("kind = %v, want transient (error: %v)", nerr.Kind, nerr)
		}
	})

	t.Run("context cancellation is transient and wraps ctx err", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		c := newTestClient("", "http://graph.invalid.test")
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.graphURL("/me"), nil)
		if err != nil {
			t.Fatalf("building request: %v", err)
		}
		_, nerr := c.graphDo(req, "token-value")
		if nerr == nil {
			t.Fatal("graphDo unexpectedly succeeded with a canceled context")
		}
		if nerr.Kind != networks.KindTransient {
			t.Errorf("kind = %v, want transient (error: %v)", nerr.Kind, nerr)
		}
		if !strings.Contains(nerr.Error(), "canceled") {
			t.Errorf("error = %q, want it to mention cancellation", nerr.Error())
		}
	})
}
