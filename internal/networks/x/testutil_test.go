package x

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

// testNow is the fixed clock used by tests that assert expiry math.
var testNow = time.Unix(1_700_000_000, 0)

// newTestClient wires a client to fake API and auth base URLs.
func newTestClient(apiURL, authURL string) *Client {
	return New(Options{
		ClientID:     "test-client-id",
		ClientSecret: "test-client-secret",
		AuthBaseURL:  authURL,
		APIBaseURL:   apiURL,
		Now:          func() time.Time { return testNow },
	})
}

// writeJSON writes body as JSON with the given status.
func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

// testChannel returns a connected X channel with the given handle.
func testChannel(handle string) domain.Channel {
	return domain.Channel{
		ID:          1,
		Network:     domain.NetworkX,
		DisplayName: "Test User",
		Handle:      handle,
		ExternalID:  "42",
		Status:      domain.ChannelConnected,
	}
}

// testTokens returns usable tokens for a publish call.
func testTokens() networks.Tokens {
	return networks.Tokens{Access: "access-token", Refresh: "refresh-token"}
}

// startFake starts an httptest server and registers cleanup.
func startFake(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}
