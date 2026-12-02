package meta

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/networks"
)

func igPublishReq(text string, state json.RawMessage, media ...networks.MediaItem) networks.PublishRequest {
	return networks.PublishRequest{
		Channel: igChannel("ig-1"),
		Tokens:  pageTokens(),
		Text:    text,
		Media:   media,
		State:   state,
	}
}

func igImage(publicURL string) networks.MediaItem {
	return networks.MediaItem{PublicURL: publicURL}
}

func TestInstagramSingleImageContainerFlow(t *testing.T) {
	var (
		mu           sync.Mutex
		mediaCreates int
		publishes    int
		statusPolls  int
		mediaForm    url.Values
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/v23.0/ig-1/media", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		mediaCreates++
		mediaForm = r.PostForm
		writeJSON(w, http.StatusOK, `{"id":"cont-1"}`)
	})
	mux.HandleFunc("/v23.0/cont-1", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		statusPolls++
		if got := r.URL.Query().Get("fields"); got != "status_code,status" {
			t.Errorf("status fields = %q, want status_code,status", got)
		}
		if statusPolls == 1 {
			writeJSON(w, http.StatusOK, `{"status_code":"IN_PROGRESS","status":"Processing"}`)
			return
		}
		writeJSON(w, http.StatusOK, `{"status_code":"FINISHED","status":"Finished"}`)
	})
	mux.HandleFunc("/v23.0/ig-1/media_publish", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		publishes++
		if got := r.PostForm.Get("creation_id"); got != "cont-1" {
			t.Errorf("creation_id = %q, want cont-1", got)
		}
		writeJSON(w, http.StatusOK, `{"id":"media-1"}`)
	})
	mux.HandleFunc("/v23.0/media-1", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("fields"); got != "permalink" {
			t.Errorf("permalink fields = %q, want permalink", got)
		}
		writeJSON(w, http.StatusOK, `{"permalink":"https://www.instagram.com/p/abc123/"}`)
	})
	srv := startFake(t, mux)
	pub := NewInstagramPublisher(newTestClient("", srv.URL))

	res, err := pub.Publish(context.Background(), igPublishReq("sunset caption", nil, igImage("https://cdn.test/img1.jpg")))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if mediaCreates != 1 {
		t.Errorf("container creations = %d, want 1", mediaCreates)
	}
	if statusPolls != 2 {
		t.Errorf("status polls = %d, want 2 (IN_PROGRESS then FINISHED)", statusPolls)
	}
	if publishes != 1 {
		t.Errorf("publish calls = %d, want 1", publishes)
	}
	if got := mediaForm.Get("image_url"); got != "https://cdn.test/img1.jpg" {
		t.Errorf("image_url = %q", got)
	}
	if got := mediaForm.Get("caption"); got != "sunset caption" {
		t.Errorf("caption = %q, want %q", got, "sunset caption")
	}
	if got := mediaForm.Get("is_carousel_item"); got != "" {
		t.Errorf("is_carousel_item = %q, want empty for a single image", got)
	}
	if got, exp := mediaForm.Get("appsecret_proof"), expectedProof(testPageToken); got != exp {
		t.Errorf("appsecret_proof = %q, want %q", got, exp)
	}
	if res.ExternalID != "media-1" {
		t.Errorf("ExternalID = %q, want media-1", res.ExternalID)
	}
	if res.URL != "https://www.instagram.com/p/abc123/" {
		t.Errorf("URL = %q, want the permalink", res.URL)
	}
}

func TestInstagramCarouselFlow(t *testing.T) {
	var (
		mu           sync.Mutex
		childCreates int
		parentCreate bool
		publishes    int
		cc1Polls     int
		cc2Polls     int
		cc3Polls     int
		parentPolls  int
	)
	// containerStatus answers IN_PROGRESS on the first poll of a container
	// and FINISHED afterwards, so every container is really polled.
	containerStatus := func(counter *int) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			(*counter)++
			if *counter == 1 {
				writeJSON(w, http.StatusOK, `{"status_code":"IN_PROGRESS","status":"Processing"}`)
				return
			}
			writeJSON(w, http.StatusOK, `{"status_code":"FINISHED","status":"Finished"}`)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v23.0/ig-1/media", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		if r.PostForm.Get("is_carousel_item") == "true" {
			childCreates++
			writeJSON(w, http.StatusOK, `{"id":"cc-`+strconv.Itoa(childCreates)+`"}`)
			return
		}
		parentCreate = true
		if got := r.PostForm.Get("media_type"); got != "CAROUSEL" {
			t.Errorf("media_type = %q, want CAROUSEL", got)
		}
		if got := r.PostForm.Get("children"); got != "cc-1,cc-2,cc-3" {
			t.Errorf("children = %q, want cc-1,cc-2,cc-3", got)
		}
		if got := r.PostForm.Get("caption"); got != "carousel caption" {
			t.Errorf("caption = %q", got)
		}
		writeJSON(w, http.StatusOK, `{"id":"cont-parent"}`)
	})
	mux.HandleFunc("/v23.0/cc-1", containerStatus(&cc1Polls))
	mux.HandleFunc("/v23.0/cc-2", containerStatus(&cc2Polls))
	mux.HandleFunc("/v23.0/cc-3", containerStatus(&cc3Polls))
	mux.HandleFunc("/v23.0/cont-parent", containerStatus(&parentPolls))
	mux.HandleFunc("/v23.0/ig-1/media_publish", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("parse form: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		publishes++
		if got := r.PostForm.Get("creation_id"); got != "cont-parent" {
			t.Errorf("creation_id = %q, want cont-parent", got)
		}
		writeJSON(w, http.StatusOK, `{"id":"media-parent"}`)
	})
	mux.HandleFunc("/v23.0/media-parent", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, `{"permalink":"https://www.instagram.com/p/carousel/"}`)
	})
	srv := startFake(t, mux)
	pub := NewInstagramPublisher(newTestClient("", srv.URL))

	res, err := pub.Publish(context.Background(), igPublishReq("carousel caption", nil,
		igImage("https://cdn.test/c1.jpg"), igImage("https://cdn.test/c2.jpg"), igImage("https://cdn.test/c3.jpg")))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if childCreates != 3 {
		t.Errorf("child container creations = %d, want 3", childCreates)
	}
	if !parentCreate {
		t.Error("parent CAROUSEL container was not created")
	}
	for _, polls := range []int{cc1Polls, cc2Polls, cc3Polls} {
		if polls < 1 {
			t.Errorf("a carousel child was polled %d times, want at least 1", polls)
		}
	}
	if parentPolls < 1 {
		t.Errorf("parent polled %d times, want at least 1", parentPolls)
	}
	if publishes != 1 {
		t.Errorf("publish calls = %d, want 1", publishes)
	}
	if res.ExternalID != "media-parent" || res.URL != "https://www.instagram.com/p/carousel/" {
		t.Errorf("result = %+v, want media-parent and its permalink", res)
	}
}

func TestInstagramResumesFromState(t *testing.T) {
	var (
		mu           sync.Mutex
		mediaCreates int
		publishes    int
		publishFail  = true
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/v23.0/ig-1/media", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		mediaCreates++
		writeJSON(w, http.StatusOK, `{"id":"cont-resume"}`)
	})
	mux.HandleFunc("/v23.0/cont-resume", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, `{"status_code":"FINISHED","status":"Finished"}`)
	})
	mux.HandleFunc("/v23.0/ig-1/media_publish", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		publishes++
		if publishFail {
			writeJSON(w, http.StatusInternalServerError, `{"error":{"message":"temporary failure","type":"OAuthException","code":2}}`)
			return
		}
		writeJSON(w, http.StatusOK, `{"id":"media-resume"}`)
	})
	mux.HandleFunc("/v23.0/media-resume", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, `{"permalink":"https://www.instagram.com/p/resume/"}`)
	})
	srv := startFake(t, mux)
	pub := NewInstagramPublisher(newTestClient("", srv.URL))
	req := igPublishReq("resume caption", nil, igImage("https://cdn.test/r1.jpg"))

	// First attempt: the publish call fails after the container finished.
	_, err := pub.Publish(context.Background(), req)
	ne := networks.AsError(err)
	if err == nil || ne.Kind != networks.KindTransient {
		t.Fatalf("first Publish: err = %v, want a transient error", err)
	}
	if len(ne.State) == 0 {
		t.Fatal("first Publish error carries no resume state")
	}
	var st igState
	if err := json.Unmarshal(ne.State, &st); err != nil {
		t.Fatalf("decode state %s: %v", ne.State, err)
	}
	if st.Container != "cont-resume" {
		t.Fatalf("state container = %q, want cont-resume", st.Container)
	}
	mu.Lock()
	if mediaCreates != 1 || publishes != 1 {
		mu.Unlock()
		t.Fatalf("after first attempt: creations = %d, publishes = %d, want 1 and 1", mediaCreates, publishes)
	}
	publishFail = false
	mu.Unlock()

	// Second attempt resumes: no new container, publish retried.
	res, err := pub.Publish(context.Background(), igPublishReq("resume caption", ne.State, igImage("https://cdn.test/r1.jpg")))
	if err != nil {
		t.Fatalf("second Publish: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if mediaCreates != 1 {
		t.Errorf("container creations after retry = %d, want 1 (no second container)", mediaCreates)
	}
	if publishes != 2 {
		t.Errorf("publish calls after retry = %d, want 2", publishes)
	}
	if res.ExternalID != "media-resume" || res.URL != "https://www.instagram.com/p/resume/" {
		t.Errorf("result = %+v, want media-resume and its permalink", res)
	}
}

func TestInstagramNeverPublishesTwice(t *testing.T) {
	var (
		mu       sync.Mutex
		requests int
	)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		writeJSON(w, http.StatusOK, `{}`)
	})
	srv := startFake(t, mux)
	pub := NewInstagramPublisher(newTestClient("", srv.URL))

	res, err := pub.Publish(context.Background(), igPublishReq("already out", json.RawMessage(`{"published_id":"media-42"}`), igImage("https://cdn.test/x.jpg")))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if requests != 0 {
		t.Errorf("fake requests = %d, want 0 (published_id in State must short-circuit)", requests)
	}
	if res.ExternalID != "media-42" {
		t.Errorf("ExternalID = %q, want media-42", res.ExternalID)
	}
	if res.URL != "https://www.instagram.com/" {
		t.Errorf("URL = %q, want the instagram fallback", res.URL)
	}
}

func TestInstagramMediaNotPublic(t *testing.T) {
	cases := []struct {
		name    string
		media   []networks.MediaItem
		wantMsg string
	}{
		{
			name:    "no media at all",
			media:   nil,
			wantMsg: "instagram requires at least one image",
		},
		{
			name:    "empty public url",
			media:   []networks.MediaItem{{LocalPath: "/data/media/x.jpg"}},
			wantMsg: mediaNotPublicMsg,
		},
		{
			name:    "http instead of https",
			media:   []networks.MediaItem{{PublicURL: "http://cdn.test/x.jpg"}},
			wantMsg: mediaNotPublicMsg,
		},
		{
			name:    "second item not public",
			media:   []networks.MediaItem{{PublicURL: "https://cdn.test/a.jpg"}, {PublicURL: ""}},
			wantMsg: mediaNotPublicMsg,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A base URL that would fail loudly if any request were made.
			pub := NewInstagramPublisher(newTestClient("", "http://graph.invalid.test"))
			req := igPublishReq("text", nil, tc.media...)
			req.Channel = igChannel("ig-1")

			_, err := pub.Publish(context.Background(), req)
			ne := networks.AsError(err)
			if err == nil {
				t.Fatal("Publish unexpectedly succeeded")
			}
			if ne.Kind != networks.KindPermanent {
				t.Errorf("kind = %v, want permanent (error: %v)", ne.Kind, ne)
			}
			if ne.Msg != tc.wantMsg {
				t.Errorf("message = %q, want %q", ne.Msg, tc.wantMsg)
			}
		})
	}
}

func TestInstagramPollTimeoutIsTransientWithState(t *testing.T) {
	var mu sync.Mutex
	mux := http.NewServeMux()
	mux.HandleFunc("/v23.0/ig-1/media", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		writeJSON(w, http.StatusOK, `{"id":"cont-slow"}`)
	})
	mux.HandleFunc("/v23.0/cont-slow", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, `{"status_code":"IN_PROGRESS","status":"Processing"}`)
	})
	srv := startFake(t, mux)

	// A real clock, a tiny poll timeout and a no-op sleep: the container never
	// finishes and the deadline must hit within milliseconds.
	c := New(Options{
		AppID:        testAppID,
		AppSecret:    testAppSecret,
		GraphBaseURL: srv.URL,
		Now:          time.Now,
		PollInterval: time.Millisecond,
		PollTimeout:  30 * time.Millisecond,
		Sleep:        fastSleep,
	})
	pub := NewInstagramPublisher(c)

	_, err := pub.Publish(context.Background(), igPublishReq("slow", nil, igImage("https://cdn.test/slow.jpg")))
	ne := networks.AsError(err)
	if err == nil {
		t.Fatal("Publish unexpectedly succeeded")
	}
	if ne.Kind != networks.KindTransient {
		t.Fatalf("kind = %v, want transient so the engine retries (error: %v)", ne.Kind, ne)
	}
	if !strings.Contains(ne.Msg, "timed out") {
		t.Errorf("message = %q, want it to mention the timeout", ne.Msg)
	}
	var st igState
	if err := json.Unmarshal(ne.State, &st); err != nil {
		t.Fatalf("decode state %s: %v", ne.State, err)
	}
	if st.Container != "cont-slow" {
		t.Errorf("state container = %q, want cont-slow kept for the retry", st.Container)
	}
}
