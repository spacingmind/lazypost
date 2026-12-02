package x

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/spacingmind/lazypost/internal/networks"
)

// writeTestMedia creates a small file in a temp dir and returns its path.
func writeTestMedia(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write media: %v", err)
	}
	return path
}

func TestXPublishTextOnly(t *testing.T) {
	var (
		uploadCalls int32
		gotText     string
		gotMedia    *struct {
			MediaIDs []string `json:"media_ids"`
		}
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/2/media/upload", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&uploadCalls, 1)
		t.Error("unexpected media upload for a text-only tweet")
	})
	mux.HandleFunc("/2/tweets", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer access-token" {
			t.Errorf("auth = %q", got)
		}
		var payload struct {
			Text  string `json:"text"`
			Media *struct {
				MediaIDs []string `json:"media_ids"`
			} `json:"media"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode tweet: %v", err)
		}
		gotText = payload.Text
		gotMedia = payload.Media
		writeJSON(w, http.StatusCreated, `{"data":{"id":"111","text":"hello"}}`)
	})
	srv := startFake(t, mux)
	c := newTestClient(srv.URL, "https://auth.example.test/authorize")

	res, err := c.Publish(context.Background(), networks.PublishRequest{
		Channel: testChannel("@alice"),
		Tokens:  testTokens(),
		Text:    "hello world",
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if gotText != "hello world" {
		t.Errorf("text = %q", gotText)
	}
	if gotMedia != nil {
		t.Errorf("media = %+v, want omitted", gotMedia)
	}
	if atomic.LoadInt32(&uploadCalls) != 0 {
		t.Errorf("upload calls = %d, want 0", uploadCalls)
	}
	if res.ExternalID != "111" {
		t.Errorf("external id = %q", res.ExternalID)
	}
	if res.URL != "https://x.com/alice/status/111" {
		t.Errorf("url = %q", res.URL)
	}
}

func TestXPublishWithMedia(t *testing.T) {
	dir := t.TempDir()
	first := writeTestMedia(t, dir, "one.png", "first-image-bytes")
	second := writeTestMedia(t, dir, "two.png", "second-image-bytes")

	var uploads int32
	var gotIDs []string
	var gotCategories []string

	mux := http.NewServeMux()
	mux.HandleFunc("/2/media/upload", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer access-token" {
			t.Errorf("media auth = %q", got)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("parse multipart: %v", err)
			writeJSON(w, http.StatusBadRequest, `{"detail":"bad multipart"}`)
			return
		}
		f, _, err := r.FormFile("media")
		if err != nil {
			t.Errorf("form file: %v", err)
			writeJSON(w, http.StatusBadRequest, `{"detail":"missing media"}`)
			return
		}
		defer func() { _ = f.Close() }()
		data, _ := io.ReadAll(f)
		if string(data) != "first-image-bytes" && string(data) != "second-image-bytes" {
			t.Errorf("unexpected media bytes %q", data)
		}
		gotCategories = append(gotCategories, r.FormValue("media_category"))
		id := fmt.Sprintf("media-%d", atomic.AddInt32(&uploads, 1))
		gotIDs = append(gotIDs, id)
		writeJSON(w, http.StatusOK, fmt.Sprintf(`{"data":{"id":%q}}`, id))
	})
	mux.HandleFunc("/2/tweets", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Text  string `json:"text"`
			Media *struct {
				MediaIDs []string `json:"media_ids"`
			} `json:"media"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode tweet: %v", err)
		}
		if payload.Media == nil {
			t.Fatal("tweet had no media block")
		}
		if want := []string{"media-1", "media-2"}; fmt.Sprint(payload.Media.MediaIDs) != fmt.Sprint(want) {
			t.Errorf("media ids = %v, want %v", payload.Media.MediaIDs, want)
		}
		writeJSON(w, http.StatusCreated, `{"data":{"id":"222"}}`)
	})
	srv := startFake(t, mux)
	c := newTestClient(srv.URL, "https://auth.example.test/authorize")

	res, err := c.Publish(context.Background(), networks.PublishRequest{
		Channel: testChannel("@alice"),
		Tokens:  testTokens(),
		Text:    "with media",
		Media: []networks.MediaItem{
			{LocalPath: first, Mime: "image/png"},
			{LocalPath: second, Mime: "image/png"},
		},
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if got := atomic.LoadInt32(&uploads); got != 2 {
		t.Errorf("uploads = %d, want 2", got)
	}
	for i, cat := range gotCategories {
		if cat != "tweet_image" {
			t.Errorf("upload %d category = %q, want tweet_image", i, cat)
		}
	}
	if res.ExternalID != "222" || res.URL != "https://x.com/alice/status/222" {
		t.Errorf("result = %+v", res)
	}
}

// TestXPublishReturnsStateAfterUploadFailure verifies that a failure after
// media upload carries the ids so a retry can skip re-uploading.
func TestXPublishReturnsStateAfterUploadFailure(t *testing.T) {
	dir := t.TempDir()
	first := writeTestMedia(t, dir, "one.png", "one")
	second := writeTestMedia(t, dir, "two.png", "two")

	var uploads int32
	mux := http.NewServeMux()
	mux.HandleFunc("/2/media/upload", func(w http.ResponseWriter, r *http.Request) {
		id := fmt.Sprintf("media-%d", atomic.AddInt32(&uploads, 1))
		writeJSON(w, http.StatusOK, fmt.Sprintf(`{"data":{"id":%q}}`, id))
	})
	mux.HandleFunc("/2/tweets", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusInternalServerError, `{"title":"boom","detail":"temporary"}`)
	})
	srv := startFake(t, mux)
	c := newTestClient(srv.URL, "https://auth.example.test/authorize")

	_, err := c.Publish(context.Background(), networks.PublishRequest{
		Channel: testChannel("@alice"),
		Tokens:  testTokens(),
		Text:    "fails after upload",
		Media:   []networks.MediaItem{{LocalPath: first}, {LocalPath: second}},
	})
	if err == nil {
		t.Fatal("Publish succeeded, want error")
	}
	ne := networks.AsError(err)
	if ne.Kind != networks.KindTransient {
		t.Fatalf("kind = %v, want transient", ne.Kind)
	}
	if ne.State == nil {
		t.Fatal("error carries no resume state")
	}
	var state struct {
		MediaIDs []string `json:"media_ids"`
	}
	if err := json.Unmarshal(ne.State, &state); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if fmt.Sprint(state.MediaIDs) != fmt.Sprint([]string{"media-1", "media-2"}) {
		t.Errorf("state media ids = %v", state.MediaIDs)
	}
}

func TestXPublishReusesUploadedMediaFromState(t *testing.T) {
	var uploads int32
	var gotMediaIDs []string

	mux := http.NewServeMux()
	mux.HandleFunc("/2/media/upload", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&uploads, 1)
		writeJSON(w, http.StatusOK, `{"data":{"id":"unexpected"}}`)
	})
	mux.HandleFunc("/2/tweets", func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Media *struct {
				MediaIDs []string `json:"media_ids"`
			} `json:"media"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode tweet: %v", err)
		}
		if payload.Media != nil {
			gotMediaIDs = payload.Media.MediaIDs
		}
		writeJSON(w, http.StatusCreated, `{"data":{"id":"333"}}`)
	})
	srv := startFake(t, mux)
	c := newTestClient(srv.URL, "https://auth.example.test/authorize")

	// The paths do not exist on disk; reuse must never read them.
	res, err := c.Publish(context.Background(), networks.PublishRequest{
		Channel: testChannel(""), // no handle -> i/web URL
		Tokens:  testTokens(),
		Text:    "resume",
		Media:   []networks.MediaItem{{LocalPath: "/does/not/exist/1.png"}, {LocalPath: "/does/not/exist/2.png"}},
		State:   json.RawMessage(`{"media_ids":["media-a","media-b"]}`),
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if atomic.LoadInt32(&uploads) != 0 {
		t.Errorf("uploads = %d, want 0", uploads)
	}
	if fmt.Sprint(gotMediaIDs) != fmt.Sprint([]string{"media-a", "media-b"}) {
		t.Errorf("tweet media ids = %v", gotMediaIDs)
	}
	if res.ExternalID != "333" {
		t.Errorf("external id = %q", res.ExternalID)
	}
	if res.URL != "https://x.com/i/web/status/333" {
		t.Errorf("url = %q, want i/web fallback", res.URL)
	}
}

func TestXPublishMediaOnlyOmitsEmptyText(t *testing.T) {
	dir := t.TempDir()
	img := writeTestMedia(t, dir, "one.png", "image-bytes")
	var raw map[string]any
	mux := http.NewServeMux()
	mux.HandleFunc("/2/media/upload", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, `{"data":{"id":"m1"}}`)
	})
	mux.HandleFunc("/2/tweets", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
			t.Errorf("decode tweet: %v", err)
		}
		writeJSON(w, http.StatusCreated, `{"data":{"id":"t1"}}`)
	})
	srv := startFake(t, mux)
	c := newTestClient(srv.URL, srv.URL)
	if _, err := c.Publish(context.Background(), networks.PublishRequest{
		Channel: testChannel("@me"), Tokens: testTokens(), Media: []networks.MediaItem{{LocalPath: img}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["text"]; ok {
		t.Fatalf("empty text must be omitted, got %v", raw)
	}
}
