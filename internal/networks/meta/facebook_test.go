package meta

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/spacingmind/lazypost/internal/networks"
)

func TestMetaFacebookTextPost(t *testing.T) {
	var (
		mu     sync.Mutex
		calls  int
		method string
		form   url.Values
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/v23.0/page-1/feed", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		calls++
		method = r.Method
		form = r.PostForm
		writeJSON(w, http.StatusOK, `{"id":"post_777","post_id":"post_777"}`)
	})
	srv := startFake(t, mux)
	pub := NewFacebookPublisher(newTestClient("", srv.URL))

	res, err := pub.Publish(context.Background(), networks.PublishRequest{
		Channel: fbChannel("page-1"),
		Tokens:  pageTokens(),
		Text:    "Hello from lazypost",
	})
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if calls != 1 {
		t.Errorf("feed calls = %d, want 1", calls)
	}
	if method != http.MethodPost {
		t.Errorf("feed method = %s, want POST", method)
	}
	if got := form.Get("message"); got != "Hello from lazypost" {
		t.Errorf("message = %q", got)
	}
	if got := form.Get("access_token"); got != testPageToken {
		t.Errorf("access_token = %q, want %q", got, testPageToken)
	}
	if got, want := form.Get("appsecret_proof"), expectedProof(testPageToken); got != want {
		t.Errorf("appsecret_proof = %q, want %q", got, want)
	}
	if got := form.Get("attached_media"); got != "" {
		t.Errorf("attached_media = %q, want empty for a text post", got)
	}

	if res.ExternalID != "post_777" {
		t.Errorf("ExternalID = %q, want post_777", res.ExternalID)
	}
	if res.URL != "https://www.facebook.com/post_777" {
		t.Errorf("URL = %q, want https://www.facebook.com/post_777", res.URL)
	}
}

func TestMetaFacebookPhotoPost(t *testing.T) {
	t.Run("multiple photos are unpublished then attached to a feed post", func(t *testing.T) {
		var (
			mu         sync.Mutex
			photoCalls int
			feedCalls  int
			photoForms []url.Values
		)
		mux := http.NewServeMux()
		mux.HandleFunc("/v23.0/page-1/photos", func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse form: %v", err)
			}
			mu.Lock()
			photoCalls++
			photoForms = append(photoForms, r.PostForm)
			n := photoCalls
			mu.Unlock()
			writeJSON(w, http.StatusOK, `{"id":"ph`+strconv.Itoa(n)+`"}`)
		})
		mux.HandleFunc("/v23.0/page-1/feed", func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse form: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			feedCalls++
			if got, want := r.PostForm.Get("attached_media"), `[{"media_fbid":"ph1"},{"media_fbid":"ph2"}]`; got != want {
				t.Errorf("attached_media = %q, want %q", got, want)
			}
			if got := r.PostForm.Get("message"); got != "two photos" {
				t.Errorf("message = %q, want %q", got, "two photos")
			}
			writeJSON(w, http.StatusOK, `{"id":"post_888"}`)
		})
		srv := startFake(t, mux)
		pub := NewFacebookPublisher(newTestClient("", srv.URL))

		res, err := pub.Publish(context.Background(), networks.PublishRequest{
			Channel: fbChannel("page-1"),
			Tokens:  pageTokens(),
			Text:    "two photos",
			Media: []networks.MediaItem{
				{PublicURL: "https://cdn.test/a.jpg"},
				{PublicURL: "https://cdn.test/b.jpg"},
			},
		})
		if err != nil {
			t.Fatalf("Publish: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if photoCalls != 2 {
			t.Errorf("photo upload calls = %d, want 2", photoCalls)
		}
		if feedCalls != 1 {
			t.Errorf("feed calls = %d, want 1", feedCalls)
		}
		for i, want := range []string{"https://cdn.test/a.jpg", "https://cdn.test/b.jpg"} {
			if i >= len(photoForms) {
				break
			}
			if got := photoForms[i].Get("url"); got != want {
				t.Errorf("photo %d url = %q, want %q", i, got, want)
			}
			if got := photoForms[i].Get("published"); got != "false" {
				t.Errorf("photo %d published = %q, want false (unpublished)", i, got)
			}
			if got, exp := photoForms[i].Get("appsecret_proof"), expectedProof(testPageToken); got != exp {
				t.Errorf("photo %d appsecret_proof = %q, want %q", i, got, exp)
			}
		}
		if res.ExternalID != "post_888" || res.URL != "https://www.facebook.com/post_888" {
			t.Errorf("result = %+v, want post_888 / https://www.facebook.com/post_888", res)
		}
	})

	t.Run("single image uses the published photo caption path", func(t *testing.T) {
		var (
			mu         sync.Mutex
			calls      int
			form       url.Values
			feedCalled bool
		)
		mux := http.NewServeMux()
		mux.HandleFunc("/v23.0/page-1/photos", func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse form: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			calls++
			form = r.PostForm
			writeJSON(w, http.StatusOK, `{"id":"ph_solo","post_id":"post_solo"}`)
		})
		mux.HandleFunc("/v23.0/page-1/feed", func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			feedCalled = true
			mu.Unlock()
			writeJSON(w, http.StatusOK, `{"id":"nope"}`)
		})
		srv := startFake(t, mux)
		pub := NewFacebookPublisher(newTestClient("", srv.URL))

		res, err := pub.Publish(context.Background(), networks.PublishRequest{
			Channel: fbChannel("page-1"),
			Tokens:  pageTokens(),
			Text:    "solo caption",
			Media:   []networks.MediaItem{{PublicURL: "https://cdn.test/solo.jpg"}},
		})
		if err != nil {
			t.Fatalf("Publish: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if calls != 1 {
			t.Errorf("photo calls = %d, want 1", calls)
		}
		if feedCalled {
			t.Error("feed endpoint called for a single image, want the caption path only")
		}
		if got := form.Get("published"); got != "true" {
			t.Errorf("published = %q, want true", got)
		}
		if got := form.Get("caption"); got != "solo caption" {
			t.Errorf("caption = %q, want %q", got, "solo caption")
		}
		if got := form.Get("url"); got != "https://cdn.test/solo.jpg" {
			t.Errorf("url = %q", got)
		}
		if res.ExternalID != "post_solo" || res.URL != "https://www.facebook.com/post_solo" {
			t.Errorf("result = %+v, want post_solo (feed post id, not the photo id)", res)
		}
	})

	t.Run("local files upload as multipart source unpublished", func(t *testing.T) {
		dir := t.TempDir()
		paths := make([]string, 2)
		media := make([]networks.MediaItem, 2)
		for i := range paths {
			paths[i] = filepath.Join(dir, "pic"+strconv.Itoa(i)+".jpg")
			if err := os.WriteFile(paths[i], []byte("jpeg-bytes"), 0o600); err != nil {
				t.Fatalf("write media file: %v", err)
			}
			media[i] = networks.MediaItem{LocalPath: paths[i]}
		}
		var (
			mu         sync.Mutex
			photoCalls int
			feedForm   url.Values
		)
		mux := http.NewServeMux()
		mux.HandleFunc("/v23.0/page-1/photos", func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("parse multipart form: %v", err)
				writeJSON(w, http.StatusBadRequest, `{"error":{"message":"bad multipart","code":100}}`)
				return
			}
			file, _, err := r.FormFile("source")
			if err != nil {
				t.Errorf("form file source: %v", err)
				writeJSON(w, http.StatusBadRequest, `{"error":{"message":"no source","code":100}}`)
				return
			}
			defer func() { _ = file.Close() }()
			data, err := io.ReadAll(file)
			if err != nil {
				t.Errorf("read source: %v", err)
			}
			if string(data) != "jpeg-bytes" {
				t.Errorf("source content = %q, want jpeg-bytes", data)
			}
			if got := r.FormValue("published"); got != "false" {
				t.Errorf("published = %q, want false", got)
			}
			if got, exp := r.FormValue("appsecret_proof"), expectedProof(testPageToken); got != exp {
				t.Errorf("appsecret_proof = %q, want %q", got, exp)
			}
			mu.Lock()
			defer mu.Unlock()
			photoCalls++
			writeJSON(w, http.StatusOK, `{"id":"ph`+strconv.Itoa(photoCalls)+`"}`)
		})
		mux.HandleFunc("/v23.0/page-1/feed", func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseForm(); err != nil {
				t.Errorf("parse form: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			feedForm = r.PostForm
			writeJSON(w, http.StatusOK, `{"id":"post_local"}`)
		})
		srv := startFake(t, mux)
		pub := NewFacebookPublisher(newTestClient("", srv.URL))

		res, err := pub.Publish(context.Background(), networks.PublishRequest{
			Channel: fbChannel("page-1"),
			Tokens:  pageTokens(),
			Text:    "local upload",
			Media:   media,
		})
		if err != nil {
			t.Fatalf("Publish: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if photoCalls != 2 {
			t.Errorf("photo calls = %d, want 2", photoCalls)
		}
		if got, want := feedForm.Get("attached_media"), `[{"media_fbid":"ph1"},{"media_fbid":"ph2"}]`; got != want {
			t.Errorf("attached_media = %q, want %q", got, want)
		}
		if res.ExternalID != "post_local" {
			t.Errorf("ExternalID = %q, want post_local", res.ExternalID)
		}
	})

	t.Run("single local file uses the caption path", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "solo.jpg")
		if err := os.WriteFile(path, []byte("solo-bytes"), 0o600); err != nil {
			t.Fatalf("write media file: %v", err)
		}
		var (
			mu        sync.Mutex
			feedCalls int
		)
		mux := http.NewServeMux()
		mux.HandleFunc("/v23.0/page-1/photos", func(w http.ResponseWriter, r *http.Request) {
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Errorf("parse multipart form: %v", err)
				writeJSON(w, http.StatusBadRequest, `{"error":{"message":"bad multipart","code":100}}`)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if got := r.FormValue("published"); got != "true" {
				t.Errorf("published = %q, want true", got)
			}
			if got := r.FormValue("caption"); got != "local solo" {
				t.Errorf("caption = %q, want %q", got, "local solo")
			}
			if got, exp := r.FormValue("appsecret_proof"), expectedProof(testPageToken); got != exp {
				t.Errorf("appsecret_proof = %q, want %q", got, exp)
			}
			writeJSON(w, http.StatusOK, `{"id":"ph_solo","post_id":"post_local_solo"}`)
		})
		mux.HandleFunc("/v23.0/page-1/feed", func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			feedCalls++
			mu.Unlock()
			writeJSON(w, http.StatusOK, `{"id":"nope"}`)
		})
		srv := startFake(t, mux)
		pub := NewFacebookPublisher(newTestClient("", srv.URL))

		res, err := pub.Publish(context.Background(), networks.PublishRequest{
			Channel: fbChannel("page-1"),
			Tokens:  pageTokens(),
			Text:    "local solo",
			Media:   []networks.MediaItem{{LocalPath: path}},
		})
		if err != nil {
			t.Fatalf("Publish: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if feedCalls != 0 {
			t.Error("feed endpoint called for a single image, want the caption path only")
		}
		if res.ExternalID != "post_local_solo" {
			t.Errorf("ExternalID = %q, want post_local_solo", res.ExternalID)
		}
	})

	t.Run("photo ids from state are reused on retry", func(t *testing.T) {
		var (
			mu         sync.Mutex
			photoCalls int
			feedCalls  int
			feedFail   = true
		)
		mux := http.NewServeMux()
		mux.HandleFunc("/v23.0/page-1/photos", func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			photoCalls++
			writeJSON(w, http.StatusOK, `{"id":"ph`+strconv.Itoa(photoCalls)+`"}`)
		})
		mux.HandleFunc("/v23.0/page-1/feed", func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			feedCalls++
			if feedFail {
				writeJSON(w, http.StatusInternalServerError, `{"error":{"message":"feed temporarily down","type":"OAuthException","code":2}}`)
				return
			}
			writeJSON(w, http.StatusOK, `{"id":"post_retry"}`)
		})
		srv := startFake(t, mux)
		pub := NewFacebookPublisher(newTestClient("", srv.URL))

		req := networks.PublishRequest{
			Channel: fbChannel("page-1"),
			Tokens:  pageTokens(),
			Text:    "retry me",
			Media: []networks.MediaItem{
				{PublicURL: "https://cdn.test/a.jpg"},
				{PublicURL: "https://cdn.test/b.jpg"},
			},
		}

		_, err := pub.Publish(context.Background(), req)
		ne := networks.AsError(err)
		if err == nil || ne.Kind != networks.KindTransient {
			t.Fatalf("first Publish: err = %v, want a transient error", err)
		}
		if len(ne.State) == 0 {
			t.Fatal("first Publish error carries no resume state")
		}
		var st struct {
			PhotoIDs []string `json:"photo_ids"`
		}
		if err := json.Unmarshal(ne.State, &st); err != nil {
			t.Fatalf("decode state %s: %v", ne.State, err)
		}
		if len(st.PhotoIDs) != 2 || st.PhotoIDs[0] != "ph1" || st.PhotoIDs[1] != "ph2" {
			t.Fatalf("state photo ids = %v, want [ph1 ph2]", st.PhotoIDs)
		}

		mu.Lock()
		if photoCalls != 2 || feedCalls != 1 {
			mu.Unlock()
			t.Fatalf("after first attempt: photo calls = %d, feed calls = %d, want 2 and 1", photoCalls, feedCalls)
		}
		feedFail = false
		mu.Unlock()

		req.State = ne.State
		res, err := pub.Publish(context.Background(), req)
		if err != nil {
			t.Fatalf("second Publish: %v", err)
		}

		mu.Lock()
		defer mu.Unlock()
		if photoCalls != 2 {
			t.Errorf("photo calls after retry = %d, want 2 (no duplicate uploads)", photoCalls)
		}
		if feedCalls != 2 {
			t.Errorf("feed calls after retry = %d, want 2", feedCalls)
		}
		if res.ExternalID != "post_retry" {
			t.Errorf("ExternalID = %q, want post_retry", res.ExternalID)
		}
	})
}

// safeBuffer is a mutex-guarded buffer for capturing slog output.
type safeBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	n, _ := b.buf.Write(p)
	return n, nil
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestMetaTokensNotLogged(t *testing.T) {
	captureLogs := func(t *testing.T) *safeBuffer {
		t.Helper()
		logs := &safeBuffer{}
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
		t.Cleanup(func() { slog.SetDefault(old) })
		return logs
	}

	t.Run("graph error message is scrubbed", func(t *testing.T) {
		logs := captureLogs(t)
		mux := http.NewServeMux()
		mux.HandleFunc("/v23.0/page-1/feed", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusBadRequest,
				`{"error":{"message":"invalid access_token=`+testPageToken+` for app `+testAppSecret+`","type":"OAuthException","code":190}}`)
		})
		srv := startFake(t, mux)
		pub := NewFacebookPublisher(newTestClient("", srv.URL))

		_, err := pub.Publish(context.Background(), networks.PublishRequest{
			Channel: fbChannel("page-1"),
			Tokens:  pageTokens(),
			Text:    "hello page",
		})
		ne := networks.AsError(err)
		if ne.Kind != networks.KindAuthRevoked {
			t.Fatalf("kind = %v, want auth_revoked (error: %v)", ne.Kind, ne)
		}
		for _, got := range []string{err.Error(), ne.Err.Error()} {
			if strings.Contains(got, testPageToken) {
				t.Errorf("error text leaks the access token: %q", got)
			}
			if strings.Contains(got, testAppSecret) {
				t.Errorf("error text leaks the app secret: %q", got)
			}
		}
		if got := logs.String(); strings.Contains(got, testPageToken) || strings.Contains(got, testAppSecret) {
			t.Errorf("captured logs leak a secret: %q", got)
		}
	})

	t.Run("transport error url is scrubbed", func(t *testing.T) {
		logs := captureLogs(t)
		srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		base := srv.URL
		srv.Close()

		pub := NewFacebookPublisher(newTestClient("", base))
		_, err := pub.Publish(context.Background(), networks.PublishRequest{
			Channel: fbChannel("page-1"),
			Tokens:  pageTokens(),
			Text:    "hello page",
		})
		ne := networks.AsError(err)
		if ne.Kind != networks.KindTransient {
			t.Fatalf("kind = %v, want transient (error: %v)", ne.Kind, ne)
		}
		for _, got := range []string{err.Error(), ne.Err.Error()} {
			if strings.Contains(got, testPageToken) {
				t.Errorf("error text leaks the access token: %q", got)
			}
			if strings.Contains(got, testAppSecret) {
				t.Errorf("error text leaks the app secret: %q", got)
			}
			if strings.Contains(got, "access_token") && !strings.Contains(got, "access_token=[REDACTED]") {
				t.Errorf("error text has an unredacted access_token parameter: %q", got)
			}
		}
		if got := logs.String(); strings.Contains(got, testPageToken) || strings.Contains(got, testAppSecret) {
			t.Errorf("captured logs leak a secret: %q", got)
		}
	})
}
