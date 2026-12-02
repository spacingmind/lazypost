package web

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

func TestPostsListFilters(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "X Main", "x-main", domain.ChannelConnected)
	fbCh := env.seedChannel(t, domain.NetworkFacebookPage, "FB Page", "fb-page", domain.ChannelConnected)
	lblLaunch, err := env.eng.CreateLabel(context.Background(), "Launch", "#111")
	if err != nil {
		t.Fatal(err)
	}
	lblNews, err := env.eng.CreateLabel(context.Background(), "News", "#222")
	if err != nil {
		t.Fatal(err)
	}

	future := time.Now().UTC().Add(2 * time.Hour)
	_, err = env.eng.CreatePost(context.Background(), core.CreatePostInput{
		Text:     "Alpha draft on X",
		Targets:  []core.TargetInput{{ChannelID: xCh.ID}},
		LabelIDs: []int64{lblLaunch.ID},
		Mode:     core.ModeDraft,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.eng.CreatePost(context.Background(), core.CreatePostInput{
		Text:        "Beta scheduled on FB",
		Targets:     []core.TargetInput{{ChannelID: fbCh.ID}},
		LabelIDs:    []int64{lblNews.ID},
		Mode:        core.ModeSchedule,
		ScheduledAt: &future,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Filter by status=draft
	resp, body := get(t, env.srv, "/posts?status=draft")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if !strings.Contains(body, "Alpha draft on X") || strings.Contains(body, "Beta scheduled on FB") {
		t.Fatalf("status=draft filter failed:\n%s", body)
	}

	// Filter by channel=fbCh
	resp, body = get(t, env.srv, "/posts?channel="+strconv.FormatInt(fbCh.ID, 10))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if !strings.Contains(body, "Beta scheduled on FB") || strings.Contains(body, "Alpha draft on X") {
		t.Fatalf("channel filter failed:\n%s", body)
	}

	// Filter by label=lblLaunch
	resp, body = get(t, env.srv, "/posts?label="+strconv.FormatInt(lblLaunch.ID, 10))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if !strings.Contains(body, "Alpha draft on X") || strings.Contains(body, "Beta scheduled on FB") {
		t.Fatalf("label filter failed:\n%s", body)
	}
}

func TestPostsListPaginationCursor(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "X Main", "x-main", domain.ChannelConnected)

	// Default page size is 50; create 55 drafts so a second page exists.
	for i := 1; i <= 55; i++ {
		_, err := env.eng.CreatePost(context.Background(), core.CreatePostInput{
			Text:    fmt.Sprintf("Paginated post #%02d", i),
			Targets: []core.TargetInput{{ChannelID: xCh.ID}},
			Mode:    core.ModeDraft,
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	resp, body := get(t, env.srv, "/posts?status=draft")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("page 1 status %d", resp.StatusCode)
	}
	if !strings.Contains(body, "Older posts") {
		t.Fatalf("expected Older posts pagination link on page 1")
	}

	re := regexp.MustCompile(`href="(/posts\?[^"]*cursor=[^"]+)"`)
	m := re.FindStringSubmatch(body)
	if len(m) < 2 {
		t.Fatalf("could not find cursor link in body")
	}
	nextPath := strings.ReplaceAll(m[1], "&amp;", "&")
	if !strings.Contains(nextPath, "status=draft") {
		t.Errorf("pagination link must keep active filters, got %q", nextPath)
	}

	resp2, body2 := get(t, env.srv, nextPath)
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("page 2 status %d", resp2.StatusCode)
	}
	if !strings.Contains(body2, "Paginated post #01") {
		t.Errorf("expected oldest post on page 2")
	}
	if strings.Contains(body2, "Older posts") {
		t.Errorf("did not expect Older posts link on final page")
	}
}

func TestPostsActionsCancelRetryDelete(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "X Main", "x-main", domain.ChannelConnected)

	// 1) Scheduled post -> cancel via POST; GET must be 405.
	future := time.Now().UTC().Add(time.Hour)
	schedPost, err := env.eng.CreatePost(context.Background(), core.CreatePostInput{
		Text:        "To be canceled",
		Targets:     []core.TargetInput{{ChannelID: xCh.ID}},
		Mode:        core.ModeSchedule,
		ScheduledAt: &future,
	})
	if err != nil {
		t.Fatal(err)
	}

	getCancel, _ := get(t, env.srv, fmt.Sprintf("/posts/%d/cancel", schedPost.ID))
	if getCancel.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /posts/{id}/cancel = %d, want 405", getCancel.StatusCode)
	}
	postCancel, _ := postsPostForm(t, env.srv, fmt.Sprintf("/posts/%d/cancel", schedPost.ID), url.Values{})
	if postCancel.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST cancel = %d, want 303", postCancel.StatusCode)
	}
	got, err := env.eng.GetPost(context.Background(), schedPost.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.PostCanceled {
		t.Fatalf("after cancel status = %s, want canceled", got.Status)
	}

	// 2) Failed post -> Retry button shown only when failed; POST /retry re-queues; GET -> 405.
	failPost, err := env.eng.CreatePost(context.Background(), core.CreatePostInput{
		Text:    "Will fail then retry",
		Targets: []core.TargetInput{{ChannelID: xCh.ID}},
		Mode:    core.ModeNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(time.Minute)
	claimed, err := env.store.ClaimDueTargets(context.Background(), now, "w1", 10)
	if err != nil || len(claimed) == 0 {
		t.Fatalf("claim: %v (len=%d)", err, len(claimed))
	}
	if _, _, err := env.store.FailTarget(context.Background(), failPost.Targets[0].ID, now, "rate limit", ""); err != nil {
		t.Fatal(err)
	}

	// Verify Retry button is shown on failed post and NOT on canceled post.
	_, detailFail := get(t, env.srv, fmt.Sprintf("/posts/%d", failPost.ID))
	if !strings.Contains(detailFail, "Retry failed") {
		t.Errorf("expected Retry failed button on failed post")
	}
	_, detailCanceled := get(t, env.srv, fmt.Sprintf("/posts/%d", schedPost.ID))
	if strings.Contains(detailCanceled, "Retry failed") {
		t.Errorf("did not expect Retry failed button on non-failed post")
	}

	getRetry, _ := get(t, env.srv, fmt.Sprintf("/posts/%d/retry", failPost.ID))
	if getRetry.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /posts/{id}/retry = %d, want 405", getRetry.StatusCode)
	}
	postRetry, _ := postsPostForm(t, env.srv, fmt.Sprintf("/posts/%d/retry", failPost.ID), url.Values{})
	if postRetry.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST retry = %d, want 303", postRetry.StatusCode)
	}
	retried, err := env.eng.GetPost(context.Background(), failPost.ID)
	if err != nil {
		t.Fatal(err)
	}
	if retried.Targets[0].Status != domain.TargetScheduled {
		t.Fatalf("retried target status = %s, want scheduled", retried.Targets[0].Status)
	}

	// 3) Delete via POST; GET -> 405.
	getDel, _ := get(t, env.srv, fmt.Sprintf("/posts/%d/delete", schedPost.ID))
	if getDel.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET /posts/{id}/delete = %d, want 405", getDel.StatusCode)
	}
	postDel, _ := postsPostForm(t, env.srv, fmt.Sprintf("/posts/%d/delete", schedPost.ID), url.Values{})
	if postDel.StatusCode != http.StatusSeeOther || postDel.Header.Get("Location") != "/posts" {
		t.Fatalf("POST delete = %d %s", postDel.StatusCode, postDel.Header.Get("Location"))
	}
	if _, err := env.eng.GetPost(context.Background(), schedPost.ID); err == nil {
		t.Fatalf("expected deleted post to be gone")
	}
}

func TestPostDetailShowsTargetErrorsEscaped(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	xCh := env.seedChannel(t, domain.NetworkX, "X Main", "x-main", domain.ChannelConnected)
	fbCh := env.seedChannel(t, domain.NetworkFacebookPage, "FB Page", "fb-page", domain.ChannelConnected)

	post, err := env.eng.CreatePost(context.Background(), core.CreatePostInput{
		Text:    "Detail test post",
		Targets: []core.TargetInput{{ChannelID: xCh.ID}, {ChannelID: fbCh.ID}},
		Mode:    core.ModeNow,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Add(time.Minute)
	if _, err := env.store.ClaimDueTargets(context.Background(), now, "w1", 10); err != nil {
		t.Fatal(err)
	}
	// Fail X target with XSS payload in LastError.
	if _, _, err := env.store.FailTarget(context.Background(), post.Targets[0].ID, now, `bad <img src=x onerror=alert(1)>`, ""); err != nil {
		t.Fatal(err)
	}
	// Complete FB target with non-https external URL to confirm it is not rendered as a link.
	if _, _, err := env.store.CompleteTarget(context.Background(), post.Targets[1].ID, "ext-fb", "javascript:alert(1)", now); err != nil {
		t.Fatal(err)
	}

	resp, body := get(t, env.srv, fmt.Sprintf("/posts/%d", post.ID))
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if strings.Contains(body, "<img src=x") {
		t.Fatalf("target last_error was not escaped:\n%s", body)
	}
	if !strings.Contains(body, `&lt;img src=x onerror=alert(1)&gt;`) {
		t.Fatalf("expected escaped target last_error in detail page:\n%s", body)
	}
	if strings.Contains(body, "javascript:alert(1)") {
		t.Fatalf("non-https external URL must not be rendered as a link:\n%s", body)
	}
}

func TestPostsStateChangingRoutesRejectGET(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	routes := []string{
		"/compose/preview",
		"/compose/media",
		"/posts/1/cancel",
		"/posts/1/retry",
		"/posts/1/delete",
		"/labels/1/update",
		"/labels/1/delete",
	}
	for _, p := range routes {
		resp, _ := get(t, env.srv, p)
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("GET %s = %d, want 405", p, resp.StatusCode)
		}
	}
}

func TestPostsTemplatesEscapeUserContent(t *testing.T) {
	env := newPostsEnv(t, nil, nil)
	xCh := env.seedChannel(t, domain.NetworkX, `<b>Chan</b>`, "xss-ch", domain.ChannelConnected)
	xss := `<script>alert(1)</script>`
	future := time.Now().UTC().Add(2 * time.Hour)
	post, err := env.eng.CreatePost(context.Background(), core.CreatePostInput{
		Text:        xss,
		Targets:     []core.TargetInput{{ChannelID: xCh.ID}},
		Mode:        core.ModeSchedule,
		ScheduledAt: &future,
	})
	if err != nil {
		t.Fatal(err)
	}

	pages := []string{
		"/posts",
		fmt.Sprintf("/posts/%d", post.ID),
		fmt.Sprintf("/compose?edit=%d", post.ID),
		fmt.Sprintf("/calendar?month=%s", future.UTC().Format("2006-01")),
	}
	for _, p := range pages {
		resp, body := get(t, env.srv, p)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d", p, resp.StatusCode)
		}
		if strings.Contains(body, xss) {
			t.Errorf("GET %s rendered unescaped script tag!", p)
		}
		if strings.Contains(body, "<b>Chan</b>") {
			t.Errorf("GET %s rendered unescaped channel name!", p)
		}
		if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
			t.Errorf("GET %s missing escaped post text", p)
		}
	}
}
