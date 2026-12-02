package web

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

func TestThreadsConnectRedirect(t *testing.T) {
	srv, env := newRealServer(t, func(e *testEnv) {
		e.Cfg.PublishDryRun = true // the demo-channel form lists Threads
		e.Connector.accounts = []networks.Account{testAccount(domain.NetworkThreads, "th-1", "Maya", "long-lived", "long-lived")}
	})

	// Both the channel list and the connect page offer Threads.
	_, body := get(t, srv, "/channels")
	for _, want := range []string{`href="/oauth/threads/start"`, "Connect Threads", `<option value="threads">Threads</option>`} {
		if !strings.Contains(body, want) {
			t.Errorf("/channels is missing %q", want)
		}
	}
	if strings.Contains(body, "docs/threads-app.md") {
		t.Error("the not-configured hint must not show when Threads is configured")
	}
	if _, body = get(t, srv, "/oauth/connect"); !strings.Contains(body, `href="/oauth/threads/start"`) || !strings.Contains(body, "/oauth/threads/callback") {
		t.Errorf("/oauth/connect does not offer Threads: %s", body)
	}

	resp := startOAuth(t, srv, "/oauth/threads/start", "evil.example")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("start status %d", resp.StatusCode)
	}
	cap := env.Connector.captured()
	if cap.redirectURI != "http://app.example/oauth/threads/callback" {
		t.Fatalf("redirect_uri = %q", cap.redirectURI)
	}
	if cap.challenge != "" {
		t.Errorf("Threads OAuth has no PKCE, challenge = %q", cap.challenge)
	}
	network, verifierEnc, _, found := oauthStateRow(t, env, cap.state)
	if !found || network != "threads" || len(verifierEnc) != 0 {
		t.Fatalf("stored state: network=%q verifier=%d found=%v", network, len(verifierEnc), found)
	}

	// The callback on the same route stores a threads channel.
	resp, _ = get(t, srv, "/oauth/threads/callback?code=abc&state="+url.QueryEscape(cap.state))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback status %d", resp.StatusCode)
	}
	channels, err := env.Service.ListChannels(context.Background())
	if err != nil || len(channels) != 1 || channels[0].Network != domain.NetworkThreads || channels[0].Status != domain.ChannelConnected {
		t.Fatalf("channels: %+v %v", channels, err)
	}
	if _, body = get(t, srv, "/channels"); !strings.Contains(body, "Threads ·") {
		t.Errorf("the channel card should name the network: %s", body)
	}
}

func TestThreadsConnectDisabledHint(t *testing.T) {
	srv, _ := newRealServer(t, func(e *testEnv) { e.Connector = nil })
	_, body := get(t, srv, "/channels")
	for _, want := range []string{"docs/threads-app.md", "LAZYPOST_META_APP_ID", "LAZYPOST_META_APP_SECRET"} {
		if !strings.Contains(body, want) {
			t.Errorf("disabled hint is missing %q", want)
		}
	}
	if strings.Contains(body, `href="/oauth/threads/start"`) {
		t.Error("the connect link must be hidden when Threads is not configured")
	}
	if resp := startOAuth(t, srv, "/oauth/threads/start", ""); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("start without a connector: %d", resp.StatusCode)
	}
}

func TestComposerThreadsLimitAndReplyControl(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	th := env.seedChannel(t, domain.NetworkThreads, "Maya Threads", "maya-th", domain.ChannelConnected)
	x := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)
	thID := strconv.FormatInt(th.ID, 10)

	// The select shows on Threads channels only, with an empty default.
	_, body := get(t, env.srv, "/compose")
	if n := strings.Count(body, `name="reply_control_`); n != 1 || !strings.Contains(body, `name="reply_control_`+thID+`"`) {
		t.Fatalf("expected exactly one reply_control select (Threads), got %d", n)
	}
	for _, want := range []string{`<option value="" selected>`, `value="everyone"`, `value="accounts_you_follow"`, `value="mentioned_only"`, `<span class="badge info">Threads</span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("composer is missing %q", want)
		}
	}

	// Live preview: 500 Vietnamese letters pass, 501 fail. Every letter is one
	// code point but two or three bytes, so a byte count would reject them.
	for _, tc := range []struct {
		n    int
		over bool
	}{{500, false}, {501, true}} {
		_, preview := postsPostForm(t, env.srv, "/compose/preview", url.Values{
			"channel_ids": {thID},
			"text":        {strings.Repeat("ệ", tc.n)},
		})
		if want := strconv.Itoa(tc.n) + " / 500 chars"; !strings.Contains(preview, want) {
			t.Errorf("%d letters: expected %q in:\n%s", tc.n, want, preview)
		}
		if got := strings.Contains(preview, `class="counter over"`); got != tc.over {
			t.Errorf("%d letters: over-limit marker = %v, want %v", tc.n, got, tc.over)
		}
	}
	// An emoji counts as its UTF-8 bytes (4), not as one character.
	_, preview := postsPostForm(t, env.srv, "/compose/preview", url.Values{
		"channel_ids": {thID},
		"text":        {strings.Repeat("a", 496) + "🙂"},
	})
	if !strings.Contains(preview, "500 / 500 chars") {
		t.Errorf("emoji should weigh 4: %s", preview)
	}

	// Saving keeps reply_control, and the editor selects it again.
	resp, saved := postsPostForm(t, env.srv, "/compose", url.Values{
		"action": {"draft"}, "text": {"hello"}, "channel_ids": {thID},
		"reply_control_" + thID: {"accounts_you_follow"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save status %d: %s", resp.StatusCode, saved)
	}
	page, err := env.eng.ListPosts(context.Background(), core.ListPostsFilter{})
	if err != nil || len(page.Posts) != 1 || page.Posts[0].Targets[0].ReplyControl != "accounts_you_follow" {
		t.Fatalf("stored post: %+v %v", page.Posts, err)
	}
	_, edit := get(t, env.srv, "/compose?edit="+strconv.FormatInt(page.Posts[0].ID, 10))
	if !strings.Contains(edit, `<option value="accounts_you_follow" selected>`) {
		t.Errorf("editor lost the reply_control: %s", edit)
	}

	// An unknown value and a non-Threads channel are validation errors.
	resp, body = postsPostForm(t, env.srv, "/compose", url.Values{
		"action": {"draft"}, "text": {"hello"}, "channel_ids": {thID},
		"reply_control_" + thID: {"nobody"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "reply_control must be everyone, accounts_you_follow or mentioned_only") {
		t.Errorf("bad value: %d %s", resp.StatusCode, body)
	}
	xID := strconv.FormatInt(x.ID, 10)
	resp, body = postsPostForm(t, env.srv, "/compose", url.Values{
		"action": {"draft"}, "text": {"hello"}, "channel_ids": {xID},
		"reply_control_" + xID: {"everyone"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "only supported on Threads") {
		t.Errorf("reply_control on X: %d %s", resp.StatusCode, body)
	}
	// A 501-letter Threads post is refused by the server as well.
	resp, _ = postsPostForm(t, env.srv, "/compose", url.Values{
		"action": {"draft"}, "text": {strings.Repeat("ệ", 501)}, "channel_ids": {thID},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("501 letters accepted: %d", resp.StatusCode)
	}
}

// heldPost creates a post the review gate holds (an API post), via the engine.
func (e *postsEnv) heldPost(t *testing.T, ch domain.Channel, text string) domain.Post {
	t.Helper()
	p, err := e.eng.CreatePost(context.Background(), core.CreatePostInput{
		Text: text, Targets: []core.TargetInput{{ChannelID: ch.ID}}, Mode: core.ModeNow, Source: core.SourceAPI,
	})
	if err != nil {
		t.Fatal(err)
	}
	if p.Status != domain.PostPendingReview {
		t.Fatalf("post %d is %s, want pending_review", p.ID, p.Status)
	}
	return p
}

func (e *postsEnv) post(t *testing.T, id int64) domain.Post {
	t.Helper()
	p, err := e.eng.GetPost(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func reviewPath(id int64, action string) string {
	return "/review/" + strconv.FormatInt(id, 10) + "/" + action
}

func TestReviewQueueBadgeAndApprove(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	ch := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)

	_, body := get(t, env.srv, "/review")
	if !strings.Contains(body, "Nothing is waiting for review.") || strings.Contains(body, "nav-badge") {
		t.Fatalf("empty queue must show no badge:\n%s", body)
	}
	if _, body = get(t, env.srv, "/posts"); strings.Contains(body, "nav-badge") {
		t.Fatal("the badge must be hidden at 0")
	}

	first := env.heldPost(t, ch, "first held post")
	second := env.heldPost(t, ch, "second held post")
	// A web post is not held under the default gate and stays out of the queue.
	if _, err := env.eng.CreatePost(context.Background(), core.CreatePostInput{
		Text: "web post", Targets: []core.TargetInput{{ChannelID: ch.ID}}, Mode: core.ModeDraft,
	}); err != nil {
		t.Fatal(err)
	}

	_, body = get(t, env.srv, "/review")
	for _, want := range []string{"first held post", "second held post", "Acme X", `<span class="nav-badge" aria-label="2 waiting for review">2</span>`, "Approve", "Reject", "/compose?edit=" + strconv.FormatInt(first.ID, 10)} {
		if !strings.Contains(body, want) {
			t.Errorf("/review is missing %q", want)
		}
	}
	if strings.Contains(body, "web post") {
		t.Error("a draft must not be listed for review")
	}
	// The badge is in the nav of every page.
	if _, body = get(t, env.srv, "/posts"); !strings.Contains(body, `aria-label="2 waiting for review">2</span>`) {
		t.Error("nav badge missing on /posts")
	}

	resp, _ := postsPostForm(t, env.srv, reviewPath(first.ID, "approve"), nil)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/review" {
		t.Fatalf("approve: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	got := env.post(t, first.ID)
	if got.Status != domain.PostScheduled || len(got.Targets) != 1 || got.Targets[0].Status != domain.TargetScheduled {
		t.Fatalf("approved post: %s %+v", got.Status, got.Targets)
	}
	if st := env.post(t, second.ID).Status; st != domain.PostPendingReview {
		t.Fatalf("the other post changed to %s", st)
	}
	_, body = get(t, env.srv, "/review")
	if strings.Contains(body, "first held post") || !strings.Contains(body, `aria-label="1 waiting for review">1</span>`) {
		t.Errorf("approved post still listed or badge not updated:\n%s", body)
	}

	// Approving again is a conflict, an unknown post is a 404.
	if resp, _ = postsPostForm(t, env.srv, reviewPath(first.ID, "approve"), nil); resp.StatusCode != http.StatusConflict {
		t.Errorf("re-approve: %d", resp.StatusCode)
	}
	if resp, _ = postsPostForm(t, env.srv, reviewPath(9999, "approve"), nil); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown post: %d", resp.StatusCode)
	}
	if resp, _ = get(t, env.srv, reviewPath(second.ID, "approve")); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET approve: %d", resp.StatusCode)
	}
}

func TestReviewEditThenApprove(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	ch := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)
	held := env.heldPost(t, ch, "draft by an agent")
	id := strconv.FormatInt(held.ID, 10)
	chID := strconv.FormatInt(ch.ID, 10)

	// The editor offers a save that keeps the post in review.
	_, body := get(t, env.srv, "/compose?edit="+id)
	if !strings.Contains(body, `value="save"`) || strings.Contains(body, `value="now"`) || !strings.Contains(body, "waiting for review") {
		t.Fatalf("editor for a held post:\n%s", body)
	}
	if !strings.Contains(body, "draft by an agent") {
		t.Fatal("editor is not pre-filled")
	}

	resp, out := postsPostForm(t, env.srv, "/compose", url.Values{
		"action": {"save"}, "edit_id": {id}, "text": {"edited by a human"}, "channel_ids": {chID},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d %s", resp.StatusCode, out)
	}
	edited := env.post(t, held.ID)
	if edited.Status != domain.PostPendingReview || edited.BaseText != "edited by a human" {
		t.Fatalf("after the edit: status=%s text=%q", edited.Status, edited.BaseText)
	}
	if edited.ScheduledAt == nil || held.ScheduledAt == nil || !edited.ScheduledAt.Equal(*held.ScheduledAt) {
		t.Fatalf("the requested timing changed: %v -> %v", held.ScheduledAt, edited.ScheduledAt)
	}
	if _, body = get(t, env.srv, "/review"); !strings.Contains(body, "edited by a human") {
		t.Fatal("the queue shows the old text")
	}

	if resp, _ = postsPostForm(t, env.srv, reviewPath(held.ID, "approve"), nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("approve: %d", resp.StatusCode)
	}
	approved := env.post(t, held.ID)
	if approved.Status != domain.PostScheduled || approved.BaseText != "edited by a human" {
		t.Fatalf("approved: status=%s text=%q", approved.Status, approved.BaseText)
	}
	if approved.Targets[0].Status != domain.TargetScheduled || approved.Targets[0].NextAttemptAt == nil {
		t.Fatalf("target after approval: %+v", approved.Targets[0])
	}
}

func TestReviewSaveAndApprove(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	ch := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)
	held := env.heldPost(t, ch, "draft by an agent")
	id := strconv.FormatInt(held.ID, 10)

	_, body := get(t, env.srv, "/compose?edit="+id)
	if !strings.Contains(body, `value="save_approve"`) {
		t.Fatalf("editor has no save-and-approve action:\n%s", body)
	}
	resp, out := postsPostForm(t, env.srv, "/compose", url.Values{
		"action": {"save_approve"}, "edit_id": {id}, "text": {"fixed and approved"}, "channel_ids": {strconv.FormatInt(ch.ID, 10)},
	})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/review" {
		t.Fatalf("save_approve: %d %s %s", resp.StatusCode, resp.Header.Get("Location"), out)
	}
	got := env.post(t, held.ID)
	if got.Status != domain.PostScheduled || got.BaseText != "fixed and approved" {
		t.Fatalf("after save_approve: status=%s text=%q", got.Status, got.BaseText)
	}
	if got.ScheduledAt == nil || held.ScheduledAt == nil || !got.ScheduledAt.Equal(*held.ScheduledAt) {
		t.Fatalf("timing changed: %v -> %v", held.ScheduledAt, got.ScheduledAt)
	}
	// A second submit on a post that is no longer held is a conflict, not a re-approval.
	resp, _ = postsPostForm(t, env.srv, "/compose", url.Values{
		"action": {"save_approve"}, "edit_id": {id}, "text": {"again"}, "channel_ids": {strconv.FormatInt(ch.ID, 10)},
	})
	if resp.StatusCode == http.StatusSeeOther && resp.Header.Get("Location") == "/review" && env.post(t, held.ID).BaseText == "again" {
		t.Fatalf("second save_approve re-approved a post that was no longer held: %d", resp.StatusCode)
	}
}

func TestReviewRejectNote(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	ch := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)
	held := env.heldPost(t, ch, "not this one")
	other := env.heldPost(t, ch, "keep waiting")

	resp, _ := postsPostForm(t, env.srv, reviewPath(held.ID, "reject"), url.Values{"note": {"  off brand  "}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/review" {
		t.Fatalf("reject: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	status, _, note, err := env.store.ReviewState(context.Background(), held.ID)
	if err != nil || status != domain.PostRejected || note != "off brand" {
		t.Fatalf("after reject: %s %q %v", status, note, err)
	}
	if got := env.post(t, held.ID); got.Targets[0].Status != domain.TargetPending || got.Targets[0].NextAttemptAt != nil {
		t.Fatalf("target should be released: %+v", got.Targets[0])
	}
	if _, body := get(t, env.srv, "/review"); strings.Contains(body, "not this one") || !strings.Contains(body, "keep waiting") {
		t.Errorf("queue after reject:\n%s", body)
	}

	// The note is optional.
	if resp, _ = postsPostForm(t, env.srv, reviewPath(other.ID, "reject"), nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reject without a note: %d", resp.StatusCode)
	}
	if st, _, note, _ := env.store.ReviewState(context.Background(), other.ID); st != domain.PostRejected || note != "" {
		t.Fatalf("reject without a note: %s %q", st, note)
	}
	// A rejected post cannot be rejected or approved again.
	if resp, _ = postsPostForm(t, env.srv, reviewPath(other.ID, "approve"), nil); resp.StatusCode != http.StatusConflict {
		t.Errorf("approve after reject: %d", resp.StatusCode)
	}
	// An oversized note is refused instead of stored.
	again := env.heldPost(t, ch, "third")
	if resp, _ = postsPostForm(t, env.srv, reviewPath(again.ID, "reject"), url.Values{"note": {strings.Repeat("x", 1001)}}); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("long note: %d", resp.StatusCode)
	}
	if st := env.post(t, again.ID).Status; st != domain.PostPendingReview {
		t.Errorf("post changed to %s", st)
	}
}

func TestReviewApproveRequiresCSRF(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	ch := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)
	held := env.heldPost(t, ch, "wait for me")

	for _, action := range []string{"approve", "reject"} {
		for name, send := range map[string]func() reply{
			"wrong token": func() reply {
				resp, _ := postsPostForm(t, env.srv, reviewPath(held.ID, action), url.Values{"csrf_token": {"stolen"}})
				return resp
			},
			"no token": func() reply { return postWithoutCSRF(t, env.srv.URL+reviewPath(held.ID, action)) },
		} {
			if resp := send(); resp.StatusCode != http.StatusForbidden {
				t.Errorf("%s with %s: status %d, want 403", action, name, resp.StatusCode)
			}
			if st := env.post(t, held.ID).Status; st != domain.PostPendingReview {
				t.Fatalf("%s with %s changed the post to %s", action, name, st)
			}
		}
	}
	// The forms on the page carry the token.
	if _, body := get(t, env.srv, "/review"); strings.Count(body, `name="csrf_token" value="tok-123"`) < 3 {
		t.Errorf("approve and reject forms must carry the csrf token:\n%s", body)
	}
}

// postWithoutCSRF sends a POST with an empty form body, so no csrf_token at all.
func postWithoutCSRF(t *testing.T, target string) reply {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, target, strings.NewReader(""))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	return reply{StatusCode: resp.StatusCode, Header: resp.Header}
}

func TestSettingsReviewRequiredFor(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	ch := env.seedChannel(t, domain.NetworkX, "Acme X", "acme-x", domain.ChannelConnected)
	ctx := context.Background()

	_, body := get(t, env.srv, "/settings")
	for _, want := range []string{`action="/settings/review"`, `<option value="api" selected>`, "/oauth/threads/callback"} {
		if !strings.Contains(body, want) {
			t.Errorf("settings is missing %q", want)
		}
	}

	resp, _ := postsPostForm(t, env.srv, "/settings/review", url.Values{"review_required_for": {"all"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	if v, found, err := env.eng.GetSetting(ctx, core.SettingReviewRequiredFor); err != nil || !found || v != "all" {
		t.Fatalf("stored value: %q %v %v", v, found, err)
	}
	if _, body = get(t, env.srv, "/settings"); !strings.Contains(body, `<option value="all" selected>`) {
		t.Error("the page does not show the saved value")
	}
	// The new value is in effect: even a web post now waits for review.
	web, err := env.eng.CreatePost(ctx, core.CreatePostInput{
		Text: "web", Targets: []core.TargetInput{{ChannelID: ch.ID}}, Mode: core.ModeNow,
	})
	if err != nil || web.Status != domain.PostPendingReview {
		t.Fatalf("web post under review_required_for=all: %+v %v", web.Status, err)
	}

	// Another valid value, and the field the form did not send stays as it was.
	if resp, _ = postsPostForm(t, env.srv, "/settings/review", url.Values{"review_required_for": {"none"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save none: %d", resp.StatusCode)
	}
	if v, _, _ := env.eng.GetSetting(ctx, core.SettingAgentCanApprove); v != "false" {
		t.Errorf("agent_can_approve changed to %q", v)
	}

	// An invalid value is refused and nothing changes.
	resp, body = postsPostForm(t, env.srv, "/settings/review", url.Values{"review_required_for": {"sometimes"}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Choose none, api or all") {
		t.Fatalf("invalid value: %d %s", resp.StatusCode, body)
	}
	if v, _, _ := env.eng.GetSetting(ctx, core.SettingReviewRequiredFor); v != "none" {
		t.Errorf("invalid value was stored: %q", v)
	}
	// POST + CSRF.
	if resp = postWithoutCSRF(t, env.srv.URL+"/settings/review"); resp.StatusCode != http.StatusForbidden {
		t.Errorf("without csrf: %d", resp.StatusCode)
	}
	if resp, _ = get(t, env.srv, "/settings/review"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET: %d", resp.StatusCode)
	}
}

func TestSettingsAgentCanApprove(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	ctx := context.Background()

	_, body := get(t, env.srv, "/settings")
	if !strings.Contains(body, `<option value="false" selected>`) {
		t.Errorf("agent_can_approve must default to false:\n%s", body)
	}
	if resp, _ := postsPostForm(t, env.srv, "/settings/review", url.Values{"agent_can_approve": {"true"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	if v, found, err := env.eng.GetSetting(ctx, core.SettingAgentCanApprove); err != nil || !found || v != "true" {
		t.Fatalf("stored value: %q %v %v", v, found, err)
	}
	if v, _, _ := env.eng.GetSetting(ctx, core.SettingReviewRequiredFor); v != "api" {
		t.Errorf("review_required_for changed to %q", v)
	}
	if _, body = get(t, env.srv, "/settings"); !strings.Contains(body, `<option value="true" selected>`) {
		t.Error("the page does not show the saved value")
	}
	if resp, _ := postsPostForm(t, env.srv, "/settings/review", url.Values{"agent_can_approve": {"false"}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save false: %d", resp.StatusCode)
	}
	if v, _, _ := env.eng.GetSetting(ctx, core.SettingAgentCanApprove); v != "false" {
		t.Errorf("value after false: %q", v)
	}
	resp, body := postsPostForm(t, env.srv, "/settings/review", url.Values{"agent_can_approve": {"yes"}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "Choose true or false") {
		t.Fatalf("invalid value: %d %s", resp.StatusCode, body)
	}
	// A bad second field does not apply the first one.
	resp, _ = postsPostForm(t, env.srv, "/settings/review", url.Values{"review_required_for": {"all"}, "agent_can_approve": {"maybe"}})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("mixed: %d", resp.StatusCode)
	}
	if v, _, _ := env.eng.GetSetting(ctx, core.SettingReviewRequiredFor); v != "api" {
		t.Errorf("half-applied: review_required_for = %q", v)
	}
}
