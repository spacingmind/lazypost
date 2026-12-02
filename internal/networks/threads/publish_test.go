package threads

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

func TestThreadsPublishText(t *testing.T) {
	f := newPublishFake()
	f.permalink = "https://www.threads.net/@lazypost/post/abc"
	c, _ := f.client(t)

	res, err := c.Publish(context.Background(), publishReq("hello threads", nil))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	creates, publishes, polls := f.snapshot()
	if len(creates) != 1 || len(publishes) != 1 {
		t.Fatalf("creates = %d, publishes = %d, want 1 and 1", len(creates), len(publishes))
	}
	if got := creates[0].Get("media_type"); got != "TEXT" {
		t.Errorf("media_type = %q, want TEXT", got)
	}
	if got := creates[0].Get("text"); got != "hello threads" {
		t.Errorf("text = %q", got)
	}
	if creates[0].Has("image_url") || creates[0].Has("children") || creates[0].Has("reply_control") {
		t.Errorf("text container must omit image/children/reply_control: %v", creates[0])
	}
	if got := publishes[0].Get("creation_id"); got != "cont-1" {
		t.Errorf("creation_id = %q, want cont-1", got)
	}
	if polls["cont-1"] != 1 {
		t.Errorf("container polls = %d, want 1", polls["cont-1"])
	}
	if res.ExternalID != "post-1" || res.URL != f.permalink {
		t.Errorf("result = %+v", res)
	}
}

func TestThreadsPublishImage(t *testing.T) {
	f := newPublishFake()
	c, _ := f.client(t)

	res, err := c.Publish(context.Background(), publishReq("sunset", nil, image("https://cdn.test/sunset.jpg")))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	creates, publishes, _ := f.snapshot()
	if len(creates) != 1 || len(publishes) != 1 {
		t.Fatalf("creates = %d, publishes = %d, want 1 and 1", len(creates), len(publishes))
	}
	if got := creates[0].Get("media_type"); got != "IMAGE" {
		t.Errorf("media_type = %q, want IMAGE", got)
	}
	if got := creates[0].Get("image_url"); got != "https://cdn.test/sunset.jpg" {
		t.Errorf("image_url = %q", got)
	}
	if got := creates[0].Get("text"); got != "sunset" {
		t.Errorf("text = %q", got)
	}
	if creates[0].Has("is_carousel_item") {
		t.Error("a single image must not be a carousel item")
	}
	if res.ExternalID != "post-1" || res.URL != fallbackURL {
		t.Errorf("result = %+v, want post-1 and the fallback URL", res)
	}
}

func TestThreadsPublishCarousel(t *testing.T) {
	f := newPublishFake()
	c, _ := f.client(t)

	_, err := c.Publish(context.Background(), publishReq("carousel", nil,
		image("https://cdn.test/a.jpg"), image("https://cdn.test/b.jpg"), image("https://cdn.test/c.jpg")))
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	creates, publishes, polls := f.snapshot()
	if len(creates) != 4 || len(publishes) != 1 {
		t.Fatalf("creates = %d, publishes = %d, want 4 (3 children + parent) and 1", len(creates), len(publishes))
	}
	for i := 0; i < 3; i++ {
		if got := creates[i].Get("is_carousel_item"); got != "true" {
			t.Errorf("child %d is_carousel_item = %q", i, got)
		}
		if got := creates[i].Get("media_type"); got != "IMAGE" {
			t.Errorf("child %d media_type = %q", i, got)
		}
	}
	parent := creates[3]
	if got := parent.Get("media_type"); got != "CAROUSEL" {
		t.Errorf("parent media_type = %q, want CAROUSEL", got)
	}
	if got := parent.Get("children"); got != "cont-1,cont-2,cont-3" {
		t.Errorf("children = %q", got)
	}
	if got := parent.Get("text"); got != "carousel" {
		t.Errorf("parent text = %q", got)
	}
	for _, id := range []string{"cont-1", "cont-2", "cont-3", "cont-4"} {
		if polls[id] != 1 {
			t.Errorf("container %s polled %d times, want 1", id, polls[id])
		}
	}
}

func TestThreadsCarouselBounds(t *testing.T) {
	// The client rejects more than 20 images before making any HTTP call.
	c := newTestClient("", "http://graph.invalid.test")
	tooMany := make([]networks.MediaItem, 21)
	for i := range tooMany {
		tooMany[i] = image(fmt.Sprintf("https://cdn.test/%d.jpg", i))
	}
	_, err := c.Publish(context.Background(), publishReq("caption", nil, tooMany...))
	ne := networks.AsError(err)
	if ne.Kind != networks.KindPermanent || !strings.Contains(ne.Msg, "20") {
		t.Fatalf("21 images: kind %v, msg %q", ne.Kind, ne.Msg)
	}

	// The domain rules agree: 0 is a text post, 1-20 are fine, 21 and GIF fail.
	for _, n := range []int{0, 1, 2, 20} {
		media := make([]domain.Media, n)
		for i := range media {
			media[i] = domain.Media{Mime: "image/jpeg"}
		}
		if f := domain.ValidateForNetwork(domain.NetworkThreads, "caption", media); len(f) != 0 {
			t.Errorf("%d images: %v", n, f)
		}
	}
	media21 := make([]domain.Media, 21)
	for i := range media21 {
		media21[i] = domain.Media{Mime: "image/jpeg"}
	}
	if f := domain.ValidateForNetwork(domain.NetworkThreads, "caption", media21); len(f) != 1 || f["media"] == "" {
		t.Errorf("21 images: %v", f)
	}
	if f := domain.ValidateForNetwork(domain.NetworkThreads, "", []domain.Media{{Mime: "image/gif"}}); len(f) != 1 || f["media[0]"] == "" {
		t.Errorf("gif image: %v", f)
	}
}

func TestThreadsContainerPolling(t *testing.T) {
	t.Run("polls until finished", func(t *testing.T) {
		f := newPublishFake()
		f.status = func(_ string, poll int) (string, string) {
			if poll == 1 {
				return "IN_PROGRESS", ""
			}
			return "FINISHED", ""
		}
		c, _ := f.client(t)
		res, err := c.Publish(context.Background(), publishReq("hello", nil))
		if err != nil {
			t.Fatalf("Publish: %v", err)
		}
		_, _, polls := f.snapshot()
		if polls["cont-1"] != 2 {
			t.Errorf("polls = %d, want 2", polls["cont-1"])
		}
		if res.ExternalID != "post-1" {
			t.Errorf("ExternalID = %q", res.ExternalID)
		}
	})

	t.Run("error status is permanent", func(t *testing.T) {
		f := newPublishFake()
		f.status = func(_ string, _ int) (string, string) { return "ERROR", "image rejected" }
		c, _ := f.client(t)
		_, err := c.Publish(context.Background(), publishReq("hello", nil))
		ne := networks.AsError(err)
		if ne.Kind != networks.KindPermanent || !strings.Contains(ne.Msg, "image rejected") {
			t.Fatalf("kind %v, msg %q", ne.Kind, ne.Msg)
		}
	})

	t.Run("timeout is transient with state", func(t *testing.T) {
		f := newPublishFake()
		f.status = func(_ string, _ int) (string, string) { return "IN_PROGRESS", "" }
		srv := startFake(t, f.handler(t))
		c := New(Options{
			AppID: testAppID, AppSecret: testAppSecret, GraphBaseURL: srv.URL,
			Now: time.Now, PollInterval: time.Millisecond,
			PollTimeout: 30 * time.Millisecond, Sleep: fastSleep,
		})
		_, err := c.Publish(context.Background(), publishReq("hello", nil))
		ne := networks.AsError(err)
		if ne.Kind != networks.KindTransient || !strings.Contains(ne.Msg, "timed out") {
			t.Fatalf("kind %v, msg %q", ne.Kind, ne.Msg)
		}
		var st threadState
		if err := json.Unmarshal(ne.State, &st); err != nil {
			t.Fatalf("state %s: %v", ne.State, err)
		}
		if st.Container != "cont-1" {
			t.Fatalf("state container = %q, want cont-1", st.Container)
		}
	})
}

func TestThreadsResumesFromState(t *testing.T) {
	t.Run("published id short-circuits", func(t *testing.T) {
		var requests int
		srv := startFake(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests++
			writeJSON(w, http.StatusOK, `{}`)
		}))
		c := newTestClient("", srv.URL)
		res, err := c.Publish(context.Background(), publishReq("hello", json.RawMessage(`{"published_id":"post-42"}`)))
		if err != nil {
			t.Fatalf("Publish: %v", err)
		}
		if requests != 0 {
			t.Errorf("requests = %d, want 0", requests)
		}
		if res.ExternalID != "post-42" || res.URL != fallbackURL {
			t.Errorf("result = %+v", res)
		}
	})

	t.Run("existing container is not recreated", func(t *testing.T) {
		f := newPublishFake()
		c, _ := f.client(t)
		res, err := c.Publish(context.Background(), publishReq("hello", json.RawMessage(`{"container":"cont-1"}`)))
		if err != nil {
			t.Fatalf("Publish: %v", err)
		}
		creates, publishes, polls := f.snapshot()
		if len(creates) != 0 || len(publishes) != 1 || polls["cont-1"] != 1 {
			t.Fatalf("creates = %v, publishes = %d, polls = %v", creates, len(publishes), polls)
		}
		if res.ExternalID != "post-1" {
			t.Errorf("ExternalID = %q", res.ExternalID)
		}
	})

	t.Run("existing children are not recreated", func(t *testing.T) {
		f := newPublishFake()
		c, _ := f.client(t)
		_, err := c.Publish(context.Background(), publishReq("carousel",
			json.RawMessage(`{"children":["c-a","c-b"]}`),
			image("https://cdn.test/a.jpg"), image("https://cdn.test/b.jpg")))
		if err != nil {
			t.Fatalf("Publish: %v", err)
		}
		creates, _, _ := f.snapshot()
		if len(creates) != 1 {
			t.Fatalf("creates = %d, want only the parent", len(creates))
		}
		if got := creates[0].Get("children"); got != "c-a,c-b" {
			t.Errorf("children = %q", got)
		}
	})

	t.Run("publish failure keeps the container in state", func(t *testing.T) {
		f := newPublishFake()
		f.pubStatus = http.StatusInternalServerError
		f.pubBody = `{"error":{"code":2,"message":"temporary"}}`
		c, _ := f.client(t)
		_, err := c.Publish(context.Background(), publishReq("hello", nil))
		ne := networks.AsError(err)
		if ne.Kind != networks.KindTransient {
			t.Fatalf("kind = %v, want transient", ne.Kind)
		}
		var st threadState
		if err := json.Unmarshal(ne.State, &st); err != nil {
			t.Fatal(err)
		}
		if st.Container != "cont-1" {
			t.Fatalf("state = %s, want cont-1 kept", ne.State)
		}
	})
}

func TestThreadsImageRequiresPublicURL(t *testing.T) {
	for _, tc := range []struct {
		name  string
		media []networks.MediaItem
	}{
		{"empty public url", []networks.MediaItem{{LocalPath: "/media/a.jpg"}}},
		{"http instead of https", []networks.MediaItem{{PublicURL: "http://cdn.test/a.jpg"}}},
		{"second item missing", []networks.MediaItem{image("https://cdn.test/a.jpg"), {LocalPath: "/media/b.jpg"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient("", "http://graph.invalid.test")
			_, err := c.Publish(context.Background(), publishReq("text", nil, tc.media...))
			ne := networks.AsError(err)
			if ne.Kind != networks.KindPermanent || ne.Msg != mediaNotPublicMsg {
				t.Fatalf("kind %v, msg %q", ne.Kind, ne.Msg)
			}
		})
	}
}

func TestThreadsTextDoesNotNeedPublicURL(t *testing.T) {
	f := newPublishFake()
	c, _ := f.client(t)
	res, err := c.Publish(context.Background(), publishReq("text only", nil))
	if err != nil || res.ExternalID != "post-1" {
		t.Fatalf("text-only publish: %+v %v", res, err)
	}
	creates, _, _ := f.snapshot()
	if len(creates) != 1 || creates[0].Get("media_type") != "TEXT" || creates[0].Has("image_url") {
		t.Fatalf("text create = %v", creates)
	}
}

func TestThreadsReplyControl(t *testing.T) {
	for _, rc := range []string{"everyone", "accounts_you_follow", "mentioned_only"} {
		f := newPublishFake()
		c, _ := f.client(t)
		req := publishReq("hello", nil)
		req.ReplyControl = rc
		if _, err := c.Publish(context.Background(), req); err != nil {
			t.Fatalf("%s: %v", rc, err)
		}
		creates, _, _ := f.snapshot()
		if got := creates[0].Get("reply_control"); got != rc {
			t.Errorf("reply_control = %q, want %q", got, rc)
		}
	}

	f := newPublishFake()
	c, _ := f.client(t)
	if _, err := c.Publish(context.Background(), publishReq("hello", nil)); err != nil {
		t.Fatalf("empty reply control: %v", err)
	}
	creates, _, _ := f.snapshot()
	if creates[0].Has("reply_control") {
		t.Errorf("empty reply_control must be omitted: %v", creates[0])
	}

	c = newTestClient("", "http://graph.invalid.test")
	req := publishReq("hello", nil)
	req.ReplyControl = "everybody"
	_, err := c.Publish(context.Background(), req)
	ne := networks.AsError(err)
	if ne.Kind != networks.KindPermanent {
		t.Fatalf("invalid reply_control: kind %v, msg %q", ne.Kind, ne.Msg)
	}
}

func TestThreadsErrorMapping(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		header http.Header
		kind   networks.ErrKind
		retry  time.Duration
	}{
		{"http 429", http.StatusTooManyRequests, `{}`, http.Header{"Retry-After": []string{"5"}}, networks.KindRateLimited, 5 * time.Second},
		{"code 4", http.StatusBadRequest, `{"error":{"code":4,"message":"rate"}}`, nil, networks.KindRateLimited, 0},
		{"code 17", http.StatusBadRequest, `{"error":{"code":17,"message":"rate"}}`, nil, networks.KindRateLimited, 0},
		{"code 32", http.StatusBadRequest, `{"error":{"code":32,"message":"rate"}}`, nil, networks.KindRateLimited, 0},
		{"code 613", http.StatusBadRequest, `{"error":{"code":613,"message":"quota"}}`, nil, networks.KindRateLimited, 0},
		{"code 190", http.StatusBadRequest, `{"error":{"code":190,"message":"token expired"}}`, nil, networks.KindAuthRevoked, 0},
		{"code 1", http.StatusBadRequest, `{"error":{"code":1,"message":"try again"}}`, nil, networks.KindTransient, 0},
		{"code 2", http.StatusBadRequest, `{"error":{"code":2,"message":"try again"}}`, nil, networks.KindTransient, 0},
		{"500", http.StatusInternalServerError, `server error`, nil, networks.KindTransient, 0},
		{"503", http.StatusServiceUnavailable, `unavailable`, nil, networks.KindTransient, 0},
		{"code 100", http.StatusBadRequest, `{"error":{"code":100,"message":"invalid parameter"}}`, nil, networks.KindPermanent, 0},
		{"404", http.StatusNotFound, `not found`, nil, networks.KindPermanent, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := startFake(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for k, vals := range tc.header {
					for _, v := range vals {
						w.Header().Add(k, v)
					}
				}
				writeJSON(w, tc.status, tc.body)
			}))
			c := newTestClient("", srv.URL)
			_, err := c.Publish(context.Background(), publishReq("hello", nil))
			ne := networks.AsError(err)
			if ne.Kind != tc.kind || ne.RetryAfter != tc.retry {
				t.Fatalf("kind = %v retry = %v, want %v and %v (err %v)", ne.Kind, ne.RetryAfter, tc.kind, tc.retry, err)
			}
		})
	}
}

func TestThreadsTokensNotLogged(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	slog.SetDefault(logger)
	t.Cleanup(func() { slog.SetDefault(old) })

	srv := startFake(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusBadRequest,
			`{"error":{"code":2,"message":"rejected token `+testToken+`","type":"OAuthException"}}`)
	}))
	c := newTestClient("", srv.URL)
	_, err := c.Publish(context.Background(), publishReq("hello", nil))
	ne := networks.AsError(err)
	if ne.Kind != networks.KindTransient {
		t.Fatalf("kind = %v, want transient", ne.Kind)
	}
	if strings.Contains(ne.Error(), testToken) || strings.Contains(ne.Msg, testToken) {
		t.Errorf("error leaks the token: %s", ne.Error())
	}
	if strings.Contains(buf.String(), testToken) || strings.Contains(buf.String(), testAppSecret) {
		t.Errorf("logs leak credentials: %s", buf.String())
	}
}

func TestThreadsTextLimitCharacters(t *testing.T) {
	f := newPublishFake()
	c, _ := f.client(t)
	if _, err := c.Publish(context.Background(), publishReq(strings.Repeat("a", 500), nil)); err != nil {
		t.Fatalf("500 characters: %v", err)
	}
	c2 := newTestClient("", "http://graph.invalid.test")
	_, err := c2.Publish(context.Background(), publishReq(strings.Repeat("a", 501), nil))
	ne := networks.AsError(err)
	if ne.Kind != networks.KindPermanent {
		t.Fatalf("501 characters: kind %v, msg %q", ne.Kind, ne.Msg)
	}
}

func TestThreadsVietnameseTextLimit(t *testing.T) {
	f := newPublishFake()
	c, _ := f.client(t)
	if _, err := c.Publish(context.Background(), publishReq(strings.Repeat("ế", 500), nil)); err != nil {
		t.Fatalf("500 Vietnamese characters: %v", err)
	}
	c2 := newTestClient("", "http://graph.invalid.test")
	_, err := c2.Publish(context.Background(), publishReq(strings.Repeat("ế", 501), nil))
	ne := networks.AsError(err)
	if ne.Kind != networks.KindPermanent {
		t.Fatalf("501 Vietnamese characters: kind %v, msg %q", ne.Kind, ne.Msg)
	}
}

func TestThreadsEmojiCountsAsUTF8Bytes(t *testing.T) {
	f := newPublishFake()
	c, _ := f.client(t)
	if _, err := c.Publish(context.Background(), publishReq(strings.Repeat("a", 496)+"\U0001F680", nil)); err != nil {
		t.Fatalf("496 letters + emoji (500): %v", err)
	}
	c2 := newTestClient("", "http://graph.invalid.test")
	_, err := c2.Publish(context.Background(), publishReq(strings.Repeat("a", 497)+"\U0001F680", nil))
	ne := networks.AsError(err)
	if ne.Kind != networks.KindPermanent {
		t.Fatalf("497 letters + emoji (501): kind %v, msg %q", ne.Kind, ne.Msg)
	}
}
