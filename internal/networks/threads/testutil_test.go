package threads

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

const (
	testAppID     = "threads-app-id"
	testAppSecret = "threads-app-secret"
	testToken     = "long-lived-token-secret"
	testShort     = "short-lived-token-secret"
)

func testNow() time.Time { return time.Unix(1_700_000_000, 0) }

// newTestClient wires a client to fake base URLs with instant polling.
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

func fastSleep(context.Context, time.Duration) error { return nil }

func startFake(t *testing.T, h http.Handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func threadsChannel(userID string) domain.Channel {
	return domain.Channel{
		ID: 3, Network: domain.NetworkThreads, DisplayName: "Test Threads",
		ExternalID: userID, Status: domain.ChannelConnected,
	}
}

func publishTokens() networks.Tokens { return networks.Tokens{Access: testToken, Refresh: testToken} }

func publishReq(text string, state json.RawMessage, media ...networks.MediaItem) networks.PublishRequest {
	return networks.PublishRequest{
		Channel: threadsChannel("th-1"),
		Tokens:  publishTokens(),
		Text:    text,
		Media:   media,
		State:   state,
	}
}

func image(publicURL string) networks.MediaItem {
	return networks.MediaItem{PublicURL: publicURL, Mime: "image/jpeg"}
}

// publishFake is an httptest Graph fake covering container creation, polling,
// publishing and permalink lookup. It records every form so tests can assert
// exactly what was sent without ever contacting a real endpoint.
type publishFake struct {
	mu           sync.Mutex
	creates      []url.Values
	publishes    []url.Values
	statusPolls  map[string]int
	status       func(id string, poll int) (string, string)
	createStatus int
	createBody   string
	pubStatus    int
	pubBody      string
	permalink    string
}

func newPublishFake() *publishFake {
	return &publishFake{
		statusPolls: map[string]int{},
		createBody:  `{"id":"cont-auto"}`,
		pubBody:     `{"id":"post-1"}`,
	}
}

func (f *publishFake) handler(t *testing.T) http.Handler {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.0/th-1/threads", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("container create method = %s, want POST", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse container form: %v", err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.creates = append(f.creates, r.PostForm)
		id := "cont-" + strconv.Itoa(len(f.creates))
		status := f.createStatus
		if status == 0 {
			status = http.StatusOK
		}
		body := f.createBody
		if status == http.StatusOK && f.createBody == `{"id":"cont-auto"}` {
			body = `{"id":"` + id + `"}`
		}
		writeJSON(w, status, body)
	})
	mux.HandleFunc("/v1.0/th-1/threads_publish", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("publish method = %s, want POST", r.Method)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse publish form: %v", err)
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.publishes = append(f.publishes, r.PostForm)
		status := f.pubStatus
		if status == 0 {
			status = http.StatusOK
		}
		writeJSON(w, status, f.pubBody)
	})
	mux.HandleFunc("/v1.0/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/v1.0/")
		fields := r.URL.Query().Get("fields")
		f.mu.Lock()
		defer f.mu.Unlock()
		switch fields {
		case "status,error_message":
			f.statusPolls[id]++
			status, msg := "FINISHED", ""
			if f.status != nil {
				status, msg = f.status(id, f.statusPolls[id])
			}
			writeJSON(w, http.StatusOK, `{"status":`+strconv.Quote(status)+`,"error_message":`+strconv.Quote(msg)+`}`)
		case "permalink":
			writeJSON(w, http.StatusOK, `{"permalink":`+strconv.Quote(f.permalink)+`}`)
		default:
			t.Errorf("unexpected fields %q for %s", fields, id)
			writeJSON(w, http.StatusOK, `{}`)
		}
	})
	return mux
}

func (f *publishFake) client(t *testing.T) (*Client, *httptest.Server) {
	t.Helper()
	srv := startFake(t, f.handler(t))
	return newTestClient("", srv.URL), srv
}

func (f *publishFake) snapshot() (creates, publishes []url.Values, polls map[string]int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	creates = append([]url.Values(nil), f.creates...)
	publishes = append([]url.Values(nil), f.publishes...)
	polls = make(map[string]int, len(f.statusPolls))
	for k, v := range f.statusPolls {
		polls[k] = v
	}
	return
}
