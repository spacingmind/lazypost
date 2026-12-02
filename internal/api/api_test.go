package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

func testHandler(t *testing.T, svc core.Service, opts Options) http.Handler {
	t.Helper()
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return New(svc, opts)
}

func jsonRequest(t *testing.T, method, target string, body any) *http.Request {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, target, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer lzp_test")
	return req
}

func serve(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func decodeBody[T any](t *testing.T, rr *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode response %q: %v", rr.Body.String(), err)
	}
	return v
}

func wantStatus(t *testing.T, rr *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rr.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rr.Code, want, rr.Body.String())
	}
}

func errorBodyOf(t *testing.T, rr *httptest.ResponseRecorder) errorBody {
	t.Helper()
	env := decodeBody[errorEnvelope](t, rr)
	return env.Error
}

func TestAPIRequiresBearer(t *testing.T) {
	svc := &fakeService{
		authenticateFn: func(_ context.Context, token string) (domain.APIToken, error) {
			if token != "lzp_good" {
				return domain.APIToken{}, domain.ErrUnauthorized
			}
			return domain.APIToken{ID: 7}, nil
		},
	}
	var logs bytes.Buffer
	h := testHandler(t, svc, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})

	rr := serve(h, httptest.NewRequest(http.MethodGet, "/api/v1/channels", nil))
	wantStatus(t, rr, http.StatusUnauthorized)
	if got := rr.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Fatalf("WWW-Authenticate = %q, want Bearer", got)
	}
	if got := errorBodyOf(t, rr).Code; got != "unauthorized" {
		t.Fatalf("code = %q, want unauthorized", got)
	}

	malformed := httptest.NewRequest(http.MethodGet, "/api/v1/channels", nil)
	malformed.Header.Set("Authorization", "Basic abc")
	wantStatus(t, serve(h, malformed), http.StatusUnauthorized)

	ok := httptest.NewRequest(http.MethodGet, "/api/v1/channels", nil)
	ok.Header.Set("Authorization", "Bearer lzp_good")
	wantStatus(t, serve(h, ok), http.StatusOK)

	if strings.Contains(logs.String(), "lzp_good") {
		t.Fatalf("request log leaked the bearer token: %s", logs.String())
	}
}

func TestAPIRejectsRevokedToken(t *testing.T) {
	var seen string
	svc := &fakeService{
		authenticateFn: func(_ context.Context, token string) (domain.APIToken, error) {
			seen = token
			return domain.APIToken{}, fmt.Errorf("authenticate: %w", domain.ErrUnauthorized)
		},
	}
	h := testHandler(t, svc, Options{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/channels", nil)
	req.Header.Set("Authorization", "Bearer lzp_revoked")
	rr := serve(h, req)
	wantStatus(t, rr, http.StatusUnauthorized)
	if seen != "lzp_revoked" {
		t.Fatalf("service saw token %q", seen)
	}
}

func TestAPICreatePostSchedule(t *testing.T) {
	scheduled := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	var captured core.CreatePostInput
	svc := &fakeService{
		createPostFn: func(_ context.Context, in core.CreatePostInput) (domain.Post, error) {
			captured = in
			override := "short version"
			return domain.Post{
				ID:          42,
				Status:      domain.PostScheduled,
				BaseText:    "base text",
				ScheduledAt: &scheduled,
				Targets: []domain.Target{{
					ID: 11, ChannelID: 7, TextOverride: &override, Status: domain.TargetScheduled,
				}},
				CreatedAt: scheduled.Add(-time.Hour),
				UpdatedAt: scheduled.Add(-time.Minute),
			}, nil
		},
	}
	h := testHandler(t, svc, Options{})

	body := map[string]any{
		"text":         "base text",
		"targets":      []map[string]any{{"channel_id": 7, "text": "short version"}},
		"media_ids":    []int64{},
		"label_ids":    []int64{},
		"mode":         "schedule",
		"scheduled_at": scheduled.Format(time.RFC3339),
	}
	rr := serve(h, jsonRequest(t, http.MethodPost, "/api/v1/posts", body))
	wantStatus(t, rr, http.StatusCreated)
	if got := rr.Header().Get("Location"); got != "/api/v1/posts/42" {
		t.Fatalf("Location = %q", got)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Fatalf("Content-Type = %q", got)
	}
	if got := rr.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}

	post := decodeBody[postDTO](t, rr)
	if post.ID != 42 || post.Status != domain.PostScheduled || post.Text != "base text" {
		t.Fatalf("unexpected post: %+v", post)
	}
	if post.ScheduledAt == nil || !post.ScheduledAt.Equal(scheduled) {
		t.Fatalf("scheduled_at = %v, want %v", post.ScheduledAt, scheduled)
	}
	if len(post.Targets) != 1 || post.Targets[0].Text != "short version" || post.Targets[0].ChannelID != 7 {
		t.Fatalf("unexpected targets: %+v", post.Targets)
	}
	if post.Media == nil || post.Labels == nil {
		t.Fatalf("media/labels should be arrays, got %+v", post)
	}

	if captured.Mode != core.ModeSchedule {
		t.Fatalf("mode = %q, want schedule", captured.Mode)
	}
	if captured.ScheduledAt == nil || !captured.ScheduledAt.Equal(scheduled) {
		t.Fatalf("input scheduled_at = %v, want %v", captured.ScheduledAt, scheduled)
	}
	if len(captured.Targets) != 1 || captured.Targets[0].ChannelID != 7 {
		t.Fatalf("unexpected targets input: %+v", captured.Targets)
	}
	if captured.Targets[0].Text == nil || *captured.Targets[0].Text != "short version" {
		t.Fatalf("unexpected target override: %+v", captured.Targets[0])
	}
}

func TestAPIValidationErrorIs422(t *testing.T) {
	svc := &fakeService{
		createPostFn: func(context.Context, core.CreatePostInput) (domain.Post, error) {
			return domain.Post{}, &domain.ValidationError{Fields: map[string]string{
				"targets[0].text": "text is too long for x",
			}}
		},
	}
	h := testHandler(t, svc, Options{})
	body := map[string]any{"text": "hello", "targets": []map[string]any{{"channel_id": 1}}}
	rr := serve(h, jsonRequest(t, http.MethodPost, "/api/v1/posts", body))
	wantStatus(t, rr, http.StatusUnprocessableEntity)

	eb := errorBodyOf(t, rr)
	if eb.Code != "validation_failed" {
		t.Fatalf("code = %q", eb.Code)
	}
	if eb.Fields["targets[0].text"] != "text is too long for x" {
		t.Fatalf("fields = %+v", eb.Fields)
	}
}

func TestAPINotFoundAndConflictMapping(t *testing.T) {
	svc := &fakeService{
		getPostFn: func(_ context.Context, id int64) (domain.Post, error) {
			return domain.Post{}, fmt.Errorf("load post %d: %w", id, domain.ErrNotFound)
		},
		deletePostFn: func(_ context.Context, id int64) error {
			return fmt.Errorf("delete post %d: %w", id, domain.ErrConflict)
		},
		getChannelFn: func(_ context.Context, id int64) (domain.Channel, error) {
			return domain.Channel{}, fmt.Errorf("channel %d: %w", id, domain.ErrUnauthorized)
		},
	}
	h := testHandler(t, svc, Options{})

	rr := serve(h, jsonRequest(t, http.MethodGet, "/api/v1/posts/99", nil))
	wantStatus(t, rr, http.StatusNotFound)
	if got := errorBodyOf(t, rr).Code; got != "not_found" {
		t.Fatalf("code = %q", got)
	}

	rr = serve(h, jsonRequest(t, http.MethodDelete, "/api/v1/posts/99", nil))
	wantStatus(t, rr, http.StatusConflict)
	if got := errorBodyOf(t, rr).Code; got != "conflict" {
		t.Fatalf("code = %q", got)
	}

	rr = serve(h, jsonRequest(t, http.MethodGet, "/api/v1/channels/99", nil))
	wantStatus(t, rr, http.StatusUnauthorized)
}

func TestAPIListPostsPagination(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	to := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	var filters []core.ListPostsFilter
	svc := &fakeService{
		listPostsFn: func(_ context.Context, f core.ListPostsFilter) (core.PostPage, error) {
			filters = append(filters, f)
			if f.Cursor == "" {
				return core.PostPage{
					Posts:      []domain.Post{{ID: 1, Status: domain.PostDraft, BaseText: "first"}},
					NextCursor: "next-page",
				}, nil
			}
			return core.PostPage{Posts: []domain.Post{{ID: 2, Status: domain.PostDraft}}}, nil
		},
	}
	h := testHandler(t, svc, Options{})

	q := url.Values{}
	q.Add("status", "draft,scheduled")
	q.Add("status", "failed")
	q.Set("channel_id", "7")
	q.Set("label_id", "9")
	q.Set("from", from.Format(time.RFC3339))
	q.Set("to", to.Format(time.RFC3339))
	q.Set("limit", "25")
	rr := serve(h, jsonRequest(t, http.MethodGet, "/api/v1/posts?"+q.Encode(), nil))
	wantStatus(t, rr, http.StatusOK)

	page := decodeBody[postsPageDTO](t, rr)
	if page.NextCursor != "next-page" || len(page.Posts) != 1 {
		t.Fatalf("unexpected page: %+v", page)
	}
	f := filters[0]
	if len(f.Statuses) != 3 || f.Statuses[0] != domain.PostDraft || f.Statuses[1] != domain.PostScheduled || f.Statuses[2] != domain.PostFailed {
		t.Fatalf("statuses = %+v", f.Statuses)
	}
	if f.ChannelID != 7 || f.LabelID != 9 || f.Limit != 25 {
		t.Fatalf("filter = %+v", f)
	}
	if f.From == nil || !f.From.Equal(from) || f.To == nil || !f.To.Equal(to) {
		t.Fatalf("range = %v..%v", f.From, f.To)
	}

	rr = serve(h, jsonRequest(t, http.MethodGet, "/api/v1/posts?cursor=next-page", nil))
	wantStatus(t, rr, http.StatusOK)
	if filters[1].Cursor != "next-page" {
		t.Fatalf("cursor = %q", filters[1].Cursor)
	}

	rr = serve(h, jsonRequest(t, http.MethodGet, "/api/v1/posts?from=not-a-time", nil))
	wantStatus(t, rr, http.StatusBadRequest)
}

func TestAPIIdempotencyKeyHeader(t *testing.T) {
	var keys []string
	svc := &fakeService{
		createPostFn: func(_ context.Context, in core.CreatePostInput) (domain.Post, error) {
			keys = append(keys, in.IdempotencyKey)
			return domain.Post{ID: 1}, nil
		},
	}
	h := testHandler(t, svc, Options{})

	body := map[string]any{"text": "hi", "targets": []map[string]any{{"channel_id": 1}}}
	req := jsonRequest(t, http.MethodPost, "/api/v1/posts", body)
	req.Header.Set("Idempotency-Key", "header-key")
	wantStatus(t, serve(h, req), http.StatusCreated)

	body["idempotency_key"] = "body-key"
	req = jsonRequest(t, http.MethodPost, "/api/v1/posts", body)
	req.Header.Set("Idempotency-Key", "header-key")
	wantStatus(t, serve(h, req), http.StatusCreated)

	if len(keys) != 2 || keys[0] != "header-key" || keys[1] != "body-key" {
		t.Fatalf("keys = %+v", keys)
	}
}

func multipartFile(t *testing.T, field, filename string, content []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile(field, filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	return &buf, mw.FormDataContentType()
}

func TestAPIMediaUploadMultipart(t *testing.T) {
	svc := &fakeService{
		uploadMediaFn: func(_ context.Context, r io.Reader, filename string) (domain.Media, error) {
			data, err := io.ReadAll(r)
			if err != nil {
				return domain.Media{}, err
			}
			if filename != "photo.png" || string(data) != "hello" {
				return domain.Media{}, fmt.Errorf("unexpected upload %q %q", filename, data)
			}
			return domain.Media{
				ID: 3, Mime: "image/png", Size: 5, Width: 1, Height: 1, Checksum: "abc",
			}, nil
		},
	}
	h := testHandler(t, svc, Options{MaxUploadBytes: 1024})

	body, contentType := multipartFile(t, "file", "photo.png", []byte("hello"))
	req := httptest.NewRequest(http.MethodPost, "/api/v1/media", body)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer lzp_test")
	rr := serve(h, req)
	wantStatus(t, rr, http.StatusCreated)
	if got := rr.Header().Get("Location"); got != "/api/v1/media/3" {
		t.Fatalf("Location = %q", got)
	}
	media := decodeBody[mediaDTO](t, rr)
	if media.ID != 3 || media.Mime != "image/png" || media.Size != 5 || media.Checksum != "abc" {
		t.Fatalf("unexpected media: %+v", media)
	}

	small := testHandler(t, svc, Options{MaxUploadBytes: 256})
	body, contentType = multipartFile(t, "file", "photo.png", bytes.Repeat([]byte("x"), 2048))
	req = httptest.NewRequest(http.MethodPost, "/api/v1/media", body)
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer lzp_test")
	rr = serve(small, req)
	wantStatus(t, rr, http.StatusRequestEntityTooLarge)
}

func TestAPIMediaImportURL(t *testing.T) {
	var gotURL string
	svc := &fakeService{
		importMediaFn: func(_ context.Context, rawURL string) (domain.Media, error) {
			gotURL = rawURL
			return domain.Media{ID: 5, Mime: "image/jpeg", Size: 12, Width: 2, Height: 3, Checksum: "def"}, nil
		},
	}
	h := testHandler(t, svc, Options{})
	rr := serve(h, jsonRequest(t, http.MethodPost, "/api/v1/media/import", map[string]string{"url": "https://example.com/a.jpg"}))
	wantStatus(t, rr, http.StatusCreated)
	if gotURL != "https://example.com/a.jpg" {
		t.Fatalf("service saw url %q", gotURL)
	}
	if got := rr.Header().Get("Location"); got != "/api/v1/media/5" {
		t.Fatalf("Location = %q", got)
	}
	if media := decodeBody[mediaDTO](t, rr); media.ID != 5 || media.Width != 2 {
		t.Fatalf("unexpected media: %+v", media)
	}

	rr = serve(h, jsonRequest(t, http.MethodPost, "/api/v1/media/import", map[string]string{"url": "  "}))
	wantStatus(t, rr, http.StatusUnprocessableEntity)
}

func TestAPIQueueRoutes(t *testing.T) {
	var putChannel int64
	var putSlots []domain.QueueSlot
	next := time.Date(2026, 5, 4, 9, 0, 0, 0, time.UTC)
	svc := &fakeService{
		getQueueFn: func(_ context.Context, channelID int64) ([]domain.QueueSlot, error) {
			return []domain.QueueSlot{{ID: 1, ChannelID: channelID, Weekday: time.Monday, TimeOfDay: "09:00"}}, nil
		},
		setQueueFn: func(_ context.Context, channelID int64, slots []domain.QueueSlot) ([]domain.QueueSlot, error) {
			putChannel = channelID
			putSlots = slots
			return slots, nil
		},
		nextSlotFn: func(_ context.Context, channelID int64) (time.Time, error) {
			return next, nil
		},
	}
	h := testHandler(t, svc, Options{})

	rr := serve(h, jsonRequest(t, http.MethodGet, "/api/v1/channels/3/queue", nil))
	wantStatus(t, rr, http.StatusOK)
	queue := decodeBody[queueDTO](t, rr)
	if len(queue.Slots) != 1 || queue.Slots[0].Weekday != 1 || queue.Slots[0].Time != "09:00" {
		t.Fatalf("unexpected queue: %+v", queue)
	}

	rr = serve(h, jsonRequest(t, http.MethodPut, "/api/v1/channels/3/queue", map[string]any{
		"slots": []map[string]any{{"weekday": 5, "time": "15:30"}},
	}))
	wantStatus(t, rr, http.StatusOK)
	if putChannel != 3 || len(putSlots) != 1 || putSlots[0].Weekday != time.Friday || putSlots[0].TimeOfDay != "15:30" {
		t.Fatalf("service saw channel=%d slots=%+v", putChannel, putSlots)
	}

	rr = serve(h, jsonRequest(t, http.MethodGet, "/api/v1/channels/3/queue/next", nil))
	wantStatus(t, rr, http.StatusOK)
	slot := decodeBody[nextSlotDTO](t, rr)
	if !slot.NextAt.Equal(next) {
		t.Fatalf("next_at = %v, want %v", slot.NextAt, next)
	}
}

func TestAPIWebhookCRUDSecretOnlyOnCreate(t *testing.T) {
	created := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	existing := domain.Webhook{ID: 4, URL: "https://example.com/hook", Events: []string{"post.created"}, Active: true, CreatedAt: created}
	var updated struct {
		url    string
		events []string
		active bool
	}
	svc := &fakeService{
		listWebhooksFn: func(context.Context) ([]domain.Webhook, error) {
			return []domain.Webhook{existing}, nil
		},
		createWebhookFn: func(_ context.Context, in core.CreateWebhookInput) (domain.Webhook, string, error) {
			wh := existing
			wh.ID = 9
			wh.URL = in.URL
			wh.Events = in.Events
			return wh, "topsecret", nil
		},
		updateWebhookFn: func(_ context.Context, id int64, rawURL string, events []string, active bool) (domain.Webhook, error) {
			updated.url = rawURL
			updated.events = events
			updated.active = active
			wh := existing
			wh.ID = id
			wh.URL = rawURL
			wh.Events = events
			wh.Active = active
			return wh, nil
		},
	}
	h := testHandler(t, svc, Options{})

	rr := serve(h, jsonRequest(t, http.MethodGet, "/api/v1/webhooks", nil))
	wantStatus(t, rr, http.StatusOK)
	if strings.Contains(rr.Body.String(), "secret") {
		t.Fatalf("list response leaked a secret: %s", rr.Body.String())
	}

	rr = serve(h, jsonRequest(t, http.MethodPost, "/api/v1/webhooks", map[string]any{
		"url": "https://example.com/hook", "events": []string{"post.created"},
	}))
	wantStatus(t, rr, http.StatusCreated)
	if got := rr.Header().Get("Location"); got != "/api/v1/webhooks/9" {
		t.Fatalf("Location = %q", got)
	}
	if !strings.Contains(rr.Body.String(), `"secret":"topsecret"`) {
		t.Fatalf("create response missing secret: %s", rr.Body.String())
	}

	rr = serve(h, jsonRequest(t, http.MethodPatch, "/api/v1/webhooks/4", map[string]any{
		"url": "https://example.com/new", "events": []string{"post.published"}, "active": false,
	}))
	wantStatus(t, rr, http.StatusOK)
	if strings.Contains(rr.Body.String(), "secret") {
		t.Fatalf("update response leaked a secret: %s", rr.Body.String())
	}
	if updated.url != "https://example.com/new" || updated.active || len(updated.events) != 1 || updated.events[0] != "post.published" {
		t.Fatalf("update input = %+v", updated)
	}

	rr = serve(h, jsonRequest(t, http.MethodPatch, "/api/v1/webhooks/4", map[string]any{"active": true}))
	wantStatus(t, rr, http.StatusOK)
	if !updated.active || updated.url != "https://example.com/hook" {
		t.Fatalf("partial update merged wrong: %+v", updated)
	}

	rr = serve(h, jsonRequest(t, http.MethodDelete, "/api/v1/webhooks/4", nil))
	wantStatus(t, rr, http.StatusNoContent)
}

func TestAPIRateLimit(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	svc := &fakeService{}
	h := testHandler(t, svc, Options{RateLimitPerMinute: 1, Now: func() time.Time { return now }})

	rr := serve(h, jsonRequest(t, http.MethodGet, "/api/v1/channels", nil))
	wantStatus(t, rr, http.StatusOK)

	rr = serve(h, jsonRequest(t, http.MethodGet, "/api/v1/channels", nil))
	wantStatus(t, rr, http.StatusTooManyRequests)
	if got := errorBodyOf(t, rr).Code; got != "rate_limited" {
		t.Fatalf("code = %q", got)
	}
	retry, err := time.ParseDuration(rr.Header().Get("Retry-After") + "s")
	if err != nil || retry < time.Second {
		t.Fatalf("Retry-After = %q", rr.Header().Get("Retry-After"))
	}
}

func TestAPIUnknownFieldsRejected(t *testing.T) {
	called := false
	svc := &fakeService{
		createPostFn: func(context.Context, core.CreatePostInput) (domain.Post, error) {
			called = true
			return domain.Post{ID: 1}, nil
		},
	}
	h := testHandler(t, svc, Options{})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/posts", strings.NewReader(`{"text":"x","bogus":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer lzp_test")
	rr := serve(h, req)
	wantStatus(t, rr, http.StatusBadRequest)
	if got := errorBodyOf(t, rr).Code; got != "bad_request" {
		t.Fatalf("code = %q", got)
	}
	if called {
		t.Fatal("service was called for a request with an unknown field")
	}
}

func TestAPIInternalErrorsDoNotLeak(t *testing.T) {
	svc := &fakeService{
		getPostFn: func(context.Context, int64) (domain.Post, error) {
			return domain.Post{}, errors.New("dial secret-db:5432: connection refused")
		},
	}
	var logs bytes.Buffer
	h := testHandler(t, svc, Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	rr := serve(h, jsonRequest(t, http.MethodGet, "/api/v1/posts/1", nil))
	wantStatus(t, rr, http.StatusInternalServerError)
	eb := errorBodyOf(t, rr)
	if eb.Code != "internal" || eb.Message != "internal server error" {
		t.Fatalf("unexpected error body: %+v", eb)
	}
	if strings.Contains(rr.Body.String(), "secret-db") {
		t.Fatalf("response leaked internal detail: %s", rr.Body.String())
	}
	if !strings.Contains(logs.String(), "secret-db") {
		t.Fatalf("expected the real error in logs, got %s", logs.String())
	}
}

func TestOpenAPIDocCoversAllRoutes(t *testing.T) {
	h := testHandler(t, &fakeService{}, Options{})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/openapi.json", nil)
	rr := serve(h, req)
	wantStatus(t, rr, http.StatusOK)

	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			SecuritySchemes map[string]json.RawMessage `json:"securitySchemes"`
		} `json:"components"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &doc); err != nil {
		t.Fatalf("parse openapi: %v", err)
	}
	if _, ok := doc.Components.SecuritySchemes["bearerAuth"]; !ok {
		t.Fatal("openapi document has no bearerAuth security scheme")
	}

	known := map[string]bool{
		http.MethodGet: true, http.MethodPost: true, http.MethodPut: true,
		http.MethodPatch: true, http.MethodDelete: true,
	}
	registered := make(map[string]bool, len(routeTable))
	for _, rt := range routeTable {
		key := rt.Method + " " + rt.Pattern
		registered[key] = true
		if _, ok := doc.Paths[rt.Pattern]; !ok {
			t.Errorf("route %s missing path %s in openapi", key, rt.Pattern)
			continue
		}
		if _, ok := doc.Paths[rt.Pattern][strings.ToLower(rt.Method)]; !ok {
			t.Errorf("route %s missing operation in openapi", key)
		}
	}

	documented := 0
	for path, item := range doc.Paths {
		for method := range item {
			if !known[strings.ToUpper(method)] {
				continue
			}
			documented++
			key := strings.ToUpper(method) + " " + path
			if !registered[key] {
				t.Errorf("openapi documents %s but no route is registered", key)
			}
		}
	}
	if documented != len(routeTable) {
		t.Fatalf("openapi documents %d operations, route table has %d", documented, len(routeTable))
	}
}

func TestAPIApproveAndReject(t *testing.T) {
	var approved, rejected int64
	var note string
	var created core.CreatePostInput
	svc := &fakeService{
		createPostFn: func(_ context.Context, in core.CreatePostInput) (domain.Post, error) {
			created = in
			return domain.Post{ID: 5, Status: domain.PostPendingReview, BaseText: in.Text}, nil
		},
		getSettingFn: func(_ context.Context, key string) (string, bool, error) {
			if key == core.SettingAgentCanApprove {
				return "true", true, nil
			}
			return "", false, nil
		},
		approvePostFn: func(_ context.Context, id int64) (domain.Post, error) {
			if id == 99 {
				return domain.Post{}, domain.ErrNotFound
			}
			if id == 6 {
				return domain.Post{}, fmt.Errorf("post 6 is scheduled, not pending_review: %w", domain.ErrConflict)
			}
			approved = id
			return domain.Post{ID: id, Status: domain.PostScheduled}, nil
		},
		rejectPostFn: func(_ context.Context, id int64, n string) (domain.Post, error) {
			if id == 6 {
				return domain.Post{}, fmt.Errorf("post 6 is scheduled, not pending_review: %w", domain.ErrConflict)
			}
			rejected, note = id, n
			return domain.Post{ID: id, Status: domain.PostRejected}, nil
		},
	}
	h := testHandler(t, svc, Options{})

	// Posts created over REST are tagged with the api source, so the gate applies.
	rr := serve(h, jsonRequest(t, http.MethodPost, "/api/v1/posts", map[string]any{
		"text": "hi", "targets": []map[string]any{{"channel_id": 1}}, "mode": "draft",
	}))
	wantStatus(t, rr, http.StatusCreated)
	if created.Source != core.SourceAPI {
		t.Fatalf("create source = %q, want api", created.Source)
	}
	if got := decodeBody[postDTO](t, rr); got.Status != domain.PostPendingReview {
		t.Fatalf("create status = %s", got.Status)
	}

	rr = serve(h, jsonRequest(t, http.MethodPost, "/api/v1/posts/5/approve", nil))
	wantStatus(t, rr, http.StatusOK)
	if got := decodeBody[postDTO](t, rr); got.ID != 5 || got.Status != domain.PostScheduled || approved != 5 {
		t.Fatalf("approve: %+v approved=%d", got, approved)
	}

	rr = serve(h, jsonRequest(t, http.MethodPost, "/api/v1/posts/7/reject", map[string]any{"note": "not now"}))
	wantStatus(t, rr, http.StatusOK)
	if got := decodeBody[postDTO](t, rr); got.Status != domain.PostRejected || rejected != 7 || note != "not now" {
		t.Fatalf("reject: %+v rejected=%d note=%q", got, rejected, note)
	}
	// The body is optional.
	wantStatus(t, serve(h, jsonRequest(t, http.MethodPost, "/api/v1/posts/8/reject", nil)), http.StatusOK)
	if rejected != 8 || note != "" {
		t.Fatalf("empty-body reject: id=%d note=%q", rejected, note)
	}
	wantStatus(t, serve(h, jsonRequest(t, http.MethodPost, "/api/v1/posts/7/reject", map[string]any{"bogus": 1})), http.StatusBadRequest)

	// Errors map to the usual statuses.
	wantStatus(t, serve(h, jsonRequest(t, http.MethodPost, "/api/v1/posts/6/approve", nil)), http.StatusConflict)
	wantStatus(t, serve(h, jsonRequest(t, http.MethodPost, "/api/v1/posts/6/reject", nil)), http.StatusConflict)
	wantStatus(t, serve(h, jsonRequest(t, http.MethodPost, "/api/v1/posts/99/approve", nil)), http.StatusNotFound)
	wantStatus(t, serve(h, jsonRequest(t, http.MethodPost, "/api/v1/posts/abc/approve", nil)), http.StatusBadRequest)

	// Both routes need a bearer token.
	for _, path := range []string{"/api/v1/posts/5/approve", "/api/v1/posts/5/reject"} {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		svc.authenticateFn = func(context.Context, string) (domain.APIToken, error) {
			return domain.APIToken{}, domain.ErrUnauthorized
		}
		wantStatus(t, serve(h, req), http.StatusUnauthorized)
	}
}

func TestAPITargetReplyControl(t *testing.T) {
	var captured core.CreatePostInput
	svc := &fakeService{
		createPostFn: func(_ context.Context, in core.CreatePostInput) (domain.Post, error) {
			captured = in
			return domain.Post{
				ID: 5, Status: domain.PostDraft, BaseText: "hi",
				Targets: []domain.Target{
					{ID: 1, ChannelID: 7, Status: domain.TargetPending, ReplyControl: "accounts_you_follow"},
					{ID: 2, ChannelID: 8, Status: domain.TargetPending},
				},
			}, nil
		},
	}
	h := testHandler(t, svc, Options{})
	rr := serve(h, jsonRequest(t, http.MethodPost, "/api/v1/posts", map[string]any{
		"text": "hi", "mode": "draft",
		"targets": []map[string]any{{"channel_id": 7, "reply_control": "accounts_you_follow"}, {"channel_id": 8}},
	}))
	wantStatus(t, rr, http.StatusCreated)
	if len(captured.Targets) != 2 || captured.Targets[0].ReplyControl != "accounts_you_follow" || captured.Targets[1].ReplyControl != "" {
		t.Fatalf("targets input: %+v", captured.Targets)
	}
	var raw struct {
		Targets []map[string]any `json:"targets"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if raw.Targets[0]["reply_control"] != "accounts_you_follow" {
		t.Errorf("response target 0: %v", raw.Targets[0])
	}
	if _, present := raw.Targets[1]["reply_control"]; present {
		t.Errorf("an unset reply_control must be omitted: %v", raw.Targets[1])
	}

	// The OpenAPI document describes it on both request and response schemas.
	rr = serve(h, httptest.NewRequest(http.MethodGet, "/api/v1/openapi.json", nil))
	if !strings.Contains(rr.Body.String(), `"reply_control"`) {
		t.Errorf("openapi.json does not mention reply_control (status %d)", rr.Code)
	}
}
