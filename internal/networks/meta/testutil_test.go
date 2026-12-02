package meta

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

const (
	testAppID     = "test-app-id"
	testAppSecret = "test-app-secret"
	testPageToken = "page-token-123"
)

// testNow is the fixed clock used by tests that assert expiry or deadline math.
func testNow() time.Time { return time.Unix(1_700_000_000, 0) }

// newTestClient wires a client to fake base URLs with instant polling, so no
// test ever sleeps.
func newTestClient(authBase, graphBase string) *Client {
	return New(Options{
		AppID:        testAppID,
		AppSecret:    testAppSecret,
		AuthBaseURL:  authBase,
		GraphBaseURL: graphBase,
		Now:          testNow,
		PollInterval: time.Millisecond,
		PollTimeout:  time.Second,
		Sleep:        fastSleep,
	})
}

// fastSleep is the injected poll sleep: never wait in tests.
func fastSleep(context.Context, time.Duration) error { return nil }

// expectedProof computes the appsecret_proof the client must send.
func expectedProof(token string) string {
	mac := hmac.New(sha256.New, []byte(testAppSecret))
	_, _ = mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

// writeJSON writes body as JSON with the given status.
func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

// startFake starts an httptest server and registers cleanup.
func startFake(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// fbChannel returns a connected Facebook Page channel.
func fbChannel(pageID string) domain.Channel {
	return domain.Channel{
		ID:          1,
		Network:     domain.NetworkFacebookPage,
		DisplayName: "Test Page",
		ExternalID:  pageID,
		Status:      domain.ChannelConnected,
	}
}

// igChannel returns a connected Instagram channel.
func igChannel(igID string) domain.Channel {
	return domain.Channel{
		ID:          2,
		Network:     domain.NetworkInstagram,
		DisplayName: "Test IG",
		ExternalID:  igID,
		Status:      domain.ChannelConnected,
	}
}

// pageTokens returns usable tokens for a publish call.
func pageTokens() networks.Tokens {
	return networks.Tokens{Access: testPageToken}
}
