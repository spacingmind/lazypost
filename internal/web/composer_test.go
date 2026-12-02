package web

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/db/dbtest"
	"github.com/spacingmind/lazypost/internal/domain"
)

type postsEnv struct {
	srv   *httptest.Server
	store *db.Store
	eng   *core.Engine
	cfg   *config.Config
	now   time.Time
}

func newPostsEnv(t *testing.T, mut func(*config.Config), nowFn func() time.Time) *postsEnv {
	t.Helper()
	store := dbtest.Open(t)
	cfg := srvCfg(t)
	cfg.MediaDir = filepath.Join(t.TempDir(), "media")
	if mut != nil {
		mut(cfg)
	}
	box, err := crypto.NewBox(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	eng := core.New(store, box, cfg, nil, nil)
	env := &postsEnv{store: store, eng: eng, cfg: cfg}
	if nowFn == nil {
		env.now = time.Now().UTC()
		nowFn = func() time.Time { return env.now }
	}
	h, err := New(Deps{
		Service: eng,
		Store:   store,
		Box:     box,
		Cfg:     cfg,
		Auth:    fakeAuth{loggedIn: true},
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:     nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	env.srv = httptest.NewServer(h)
	t.Cleanup(env.srv.Close)
	return env
}

func (e *postsEnv) seedChannel(t *testing.T, net domain.Network, name, extID string, status domain.ChannelStatus) domain.Channel {
	t.Helper()
	ch, err := e.store.UpsertChannel(context.Background(), domain.Channel{
		Network:     net,
		DisplayName: name,
		Handle:      "@" + extID,
		ExternalID:  extID,
		Timezone:    "UTC",
	}, []byte("enc-access"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if status != domain.ChannelConnected {
		if err := e.store.SetChannelStatus(context.Background(), ch.ID, status); err != nil {
			t.Fatal(err)
		}
		ch.Status = status
	}
	return ch
}

func postsPostForm(t *testing.T, srv *httptest.Server, path string, vals url.Values) (reply, string) {
	t.Helper()
	if vals == nil {
		vals = url.Values{}
	}
	if vals.Get("csrf_token") == "" {
		vals.Set("csrf_token", "tok-123")
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+path, strings.NewReader(vals.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return reply{StatusCode: resp.StatusCode, Header: resp.Header}, string(b)
}

func postMultipart(t *testing.T, srv *httptest.Server, path, field, filename string, content []byte) (reply, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("csrf_token", "tok-123"); err != nil {
		t.Fatal(err)
	}
	fw, err := mw.CreateFormFile(field, filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+path, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return reply{StatusCode: resp.StatusCode, Header: resp.Header}, string(b)
}

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{R: 50, G: 120, B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestComposerListsOnlyConnectedChannels(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	conn := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)
	reauth := env.seedChannel(t, domain.NetworkInstagram, "Acme IG", "acme-ig", domain.ChannelNeedsReauth)
	disc := env.seedChannel(t, domain.NetworkFacebookPage, "Acme FB", "acme-fb", domain.ChannelDisconnected)

	resp, body := get(t, env.srv, "/compose")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	wantConnected := `name="channel_ids" value="` + strconv.FormatInt(conn.ID, 10) + `"`
	if !strings.Contains(body, wantConnected) {
		t.Errorf("expected connected channel checkbox %q in body", wantConnected)
	}
	for _, ch := range []domain.Channel{reauth, disc} {
		unwanted := `name="channel_ids" value="` + strconv.FormatInt(ch.ID, 10) + `"`
		if strings.Contains(body, unwanted) {
			t.Errorf("non-connected channel %s should not have active checkbox", ch.DisplayName)
		}
		if !strings.Contains(body, ch.DisplayName) {
			t.Errorf("expected non-connected channel %s to be listed disabled", ch.DisplayName)
		}
	}
	if !strings.Contains(body, "Needs re-authorization") || !strings.Contains(body, "Disconnected") {
		t.Errorf("expected disabled hints for reauth and disconnected channels")
	}
}

func TestComposerCharCounter(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)

	// URL counts as 23 weighted chars regardless of actual length.
	// "Check " (6) + URL (23) = 29 / 280.
	vals := url.Values{
		"channel_ids": {strconv.FormatInt(xCh.ID, 10)},
		"text":        {"Check https://example.com/very/long/path/that/exceeds/twenty/three/characters/easily"},
	}
	resp, body := postsPostForm(t, env.srv, "/compose/preview", vals)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if !strings.Contains(body, "29 / 280 chars") {
		t.Errorf("expected X weighted counter 29 / 280 chars, got:\n%s", body)
	}
	if strings.Contains(body, `class="counter over"`) {
		t.Errorf("valid post should not be marked over limit:\n%s", body)
	}

	// Over-limit X post (> 280 weighted chars) gets `over` class and validation message.
	vals.Set("text", strings.Repeat("a", 281))
	resp, body = postsPostForm(t, env.srv, "/compose/preview", vals)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if !strings.Contains(body, "281 / 280 chars") {
		t.Errorf("expected 281 / 280 chars, got:\n%s", body)
	}
	if !strings.Contains(body, `class="counter over"`) {
		t.Errorf("expected over-limit counter class, got:\n%s", body)
	}
}

func TestComposerPreviewPerChannelOverride(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)
	fbCh := env.seedChannel(t, domain.NetworkFacebookPage, "Acme FB", "acme-fb", domain.ChannelConnected)

	// Base text is too long for X (300 chars), but X has a short override ("Short").
	vals := url.Values{
		"channel_ids": {strconv.FormatInt(xCh.ID, 10), strconv.FormatInt(fbCh.ID, 10)},
		"text":        {strings.Repeat("b", 300)},
		"override_" + strconv.FormatInt(xCh.ID, 10): {"Short"},
	}
	resp, body := postsPostForm(t, env.srv, "/compose/preview", vals)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if !strings.Contains(body, "5 / 280 chars") {
		t.Errorf("expected X to use override length 5 / 280, got:\n%s", body)
	}
	if !strings.Contains(body, "300 / 63206 chars") {
		t.Errorf("expected FB to use base length 300 / 63206, got:\n%s", body)
	}
	if strings.Contains(body, `class="counter over"`) {
		t.Errorf("neither channel should be over limit:\n%s", body)
	}
}

func TestComposerCreatesDraft(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)

	vals := url.Values{
		"channel_ids": {strconv.FormatInt(xCh.ID, 10)},
		"text":        {"Hello draft world"},
		"action":      {"draft"},
	}
	resp, _ := postsPostForm(t, env.srv, "/compose", vals)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303 redirect, got %d", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "/posts/") {
		t.Fatalf("expected redirect to /posts/{id}, got %q", loc)
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(loc, "/posts/"), 10, 64)
	if err != nil {
		t.Fatalf("parse post id from %q: %v", loc, err)
	}
	post, err := env.eng.GetPost(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if post.Status != domain.PostDraft || post.BaseText != "Hello draft world" {
		t.Fatalf("unexpected post: %+v", post)
	}
}

func TestComposerSchedulesInDefaultTimezone(t *testing.T) {
	env := newPostsEnv(t, func(c *config.Config) {
		c.DefaultTZ = "Asia/Ho_Chi_Minh"
	}, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)

	// Pick a future local time in Asia/Ho_Chi_Minh (UTC+7): e.g. 2030-06-15 16:30 -> 2030-06-15 09:30 UTC.
	vals := url.Values{
		"channel_ids":  {strconv.FormatInt(xCh.ID, 10)},
		"text":         {"Scheduled in Saigon"},
		"scheduled_at": {"2030-06-15T16:30"},
		"action":       {"schedule"},
	}
	resp, body := postsPostForm(t, env.srv, "/compose", vals)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d:\n%s", resp.StatusCode, body)
	}
	id, _ := strconv.ParseInt(strings.TrimPrefix(resp.Header.Get("Location"), "/posts/"), 10, 64)
	post, err := env.eng.GetPost(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if post.Status != domain.PostScheduled || post.ScheduledAt == nil {
		t.Fatalf("expected scheduled post, got %+v", post)
	}
	wantUTC := time.Date(2030, 6, 15, 9, 30, 0, 0, time.UTC)
	if !post.ScheduledAt.Equal(wantUTC) {
		t.Fatalf("scheduled_at = %v, want %v", post.ScheduledAt.UTC(), wantUTC)
	}
}

func TestComposerQueueMode(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)
	_, err := env.eng.SetQueue(context.Background(), xCh.ID, []domain.QueueSlot{
		{Weekday: time.Monday, TimeOfDay: "09:00"},
		{Weekday: time.Wednesday, TimeOfDay: "15:00"},
		{Weekday: time.Friday, TimeOfDay: "12:00"},
	})
	if err != nil {
		t.Fatal(err)
	}

	vals := url.Values{
		"channel_ids": {strconv.FormatInt(xCh.ID, 10)},
		"text":        {"Queued post"},
		"action":      {"queue"},
	}
	resp, body := postsPostForm(t, env.srv, "/compose", vals)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d:\n%s", resp.StatusCode, body)
	}
	id, _ := strconv.ParseInt(strings.TrimPrefix(resp.Header.Get("Location"), "/posts/"), 10, 64)
	post, err := env.eng.GetPost(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if post.Status != domain.PostQueued || post.ScheduledAt == nil {
		t.Fatalf("expected queued post with scheduled_at, got %+v", post)
	}
}

func TestComposerPublishNow(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)

	vals := url.Values{
		"channel_ids": {strconv.FormatInt(xCh.ID, 10)},
		"text":        {"Publish immediately"},
		"action":      {"now"},
	}
	resp, body := postsPostForm(t, env.srv, "/compose", vals)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("expected 303, got %d:\n%s", resp.StatusCode, body)
	}
	id, _ := strconv.ParseInt(strings.TrimPrefix(resp.Header.Get("Location"), "/posts/"), 10, 64)
	post, err := env.eng.GetPost(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if post.Status != domain.PostScheduled || post.ScheduledAt == nil {
		t.Fatalf("expected scheduled (publish now) post, got %+v", post)
	}
}

func TestComposerValidationErrorsKeepInput(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)

	// Too-long text for X + missing scheduled_at for schedule mode.
	longText := strings.Repeat("z", 290)
	vals := url.Values{
		"channel_ids": {strconv.FormatInt(xCh.ID, 10)},
		"text":        {longText},
		"action":      {"schedule"},
	}
	resp, body := postsPostForm(t, env.srv, "/compose", vals)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d", resp.StatusCode)
	}
	if !strings.Contains(body, longText) {
		t.Error("expected user's base text to be preserved on validation error")
	}
	if !strings.Contains(body, "required for mode") {
		t.Errorf("expected scheduled_at validation message in body:\n%s", body)
	}
	if !strings.Contains(body, "weighted characters") {
		t.Errorf("expected X length validation message in body:\n%s", body)
	}
}

func TestComposerEditPrefills(t *testing.T) {
	env := newPostsEnv(t, func(c *config.Config) {
		c.DefaultTZ = "Asia/Ho_Chi_Minh"
	}, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)
	lbl, err := env.eng.CreateLabel(context.Background(), "Launch", "#3b5bdb")
	if err != nil {
		t.Fatal(err)
	}
	ov := "Custom X copy"
	sched := time.Date(2030, 7, 1, 10, 0, 0, 0, time.UTC) // 17:00 in Asia/Ho_Chi_Minh
	post, err := env.eng.CreatePost(context.Background(), core.CreatePostInput{
		Text:        "Base launch copy",
		Targets:     []core.TargetInput{{ChannelID: xCh.ID, Text: &ov}},
		LabelIDs:    []int64{lbl.ID},
		Mode:        core.ModeSchedule,
		ScheduledAt: &sched,
	})
	if err != nil {
		t.Fatal(err)
	}

	resp, body := get(t, env.srv, "/compose?edit="+strconv.FormatInt(post.ID, 10))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, want := range []string{
		`name="edit_id" value="` + strconv.FormatInt(post.ID, 10) + `"`,
		"Base launch copy",
		"Custom X copy",
		"2030-07-01T17:00",
		"Launch",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("edit form missing %q", want)
		}
	}

	// Updating via POST /compose updates the existing post.
	vals := url.Values{
		"edit_id":      {strconv.FormatInt(post.ID, 10)},
		"channel_ids":  {strconv.FormatInt(xCh.ID, 10)},
		"text":         {"Updated launch copy"},
		"scheduled_at": {"2030-07-02T18:00"},
		"action":       {"schedule"},
	}
	resp, _ = postsPostForm(t, env.srv, "/compose", vals)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/posts/"+strconv.FormatInt(post.ID, 10) {
		t.Fatalf("unexpected update redirect: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	updated, err := env.eng.GetPost(context.Background(), post.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.BaseText != "Updated launch copy" {
		t.Fatalf("base text = %q, want Updated launch copy", updated.BaseText)
	}
}

func TestComposerRejectsPublishedEdit(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)
	post, err := env.eng.CreatePost(context.Background(), core.CreatePostInput{
		Text:    "Already published",
		Targets: []core.TargetInput{{ChannelID: xCh.ID}},
		Mode:    core.ModeNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := env.store.CompleteTarget(context.Background(), post.Targets[0].ID, "ext-1", "https://x.com/i/status/1", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	resp, body := get(t, env.srv, "/compose?edit="+strconv.FormatInt(post.ID, 10))
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 for editing published post, got %d", resp.StatusCode)
	}
	if !strings.Contains(body, "Published posts cannot be edited") {
		t.Errorf("expected friendly message, got:\n%s", body)
	}
}

func TestMediaUploadAndServe(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	pngBytes := makeTestPNG(t, 16, 12)

	// Upload a valid PNG.
	resp, body := postMultipart(t, env.srv, "/compose/media", "file", "photo.png", pngBytes)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload status %d: %s", resp.StatusCode, body)
	}
	if !strings.Contains(body, `name="media_ids" value="1"`) || !strings.Contains(body, `src="/media/1/file"`) {
		t.Fatalf("expected fragment with hidden media_ids and img src, got:\n%s", body)
	}
	if !strings.Contains(body, "16×12") {
		t.Errorf("expected dimensions in fragment:\n%s", body)
	}

	// GET /media/1/file returns the exact bytes with nosniff + inline + private cache.
	getResp, gotBytes := get(t, env.srv, "/media/1/file")
	if getResp.StatusCode != http.StatusOK {
		t.Fatalf("GET media status %d", getResp.StatusCode)
	}
	if !bytes.Equal([]byte(gotBytes), pngBytes) {
		t.Fatalf("media bytes mismatch: got %d bytes, want %d", len(gotBytes), len(pngBytes))
	}
	if getResp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q", getResp.Header.Get("X-Content-Type-Options"))
	}
	if getResp.Header.Get("Content-Disposition") != "inline" {
		t.Errorf("Content-Disposition = %q", getResp.Header.Get("Content-Disposition"))
	}
	if getResp.Header.Get("Content-Type") != "image/png" {
		t.Errorf("Content-Type = %q", getResp.Header.Get("Content-Type"))
	}

	// Non-image upload is rejected inline.
	resp, body = postMultipart(t, env.srv, "/compose/media", "file", "evil.txt", []byte("not an image at all"))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected inline error fragment (200), got %d", resp.StatusCode)
	}
	if strings.Contains(body, `name="media_ids"`) || !strings.Contains(body, "not a supported image type") {
		t.Fatalf("expected inline rejection without media_ids, got:\n%s", body)
	}

	// Unknown media ID -> 404.
	notFoundResp, _ := get(t, env.srv, "/media/99999/file")
	if notFoundResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown media id, got %d", notFoundResp.StatusCode)
	}
}
