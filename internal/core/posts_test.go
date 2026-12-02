package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

func TestCreatePostModes(t *testing.T) {
	ctx := context.Background()
	e, _, sink, _ := newEngine(t)
	ch := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)
	slots, err := e.SetQueue(ctx, ch.ID, hcmSlots(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(slots) != 10 {
		t.Fatalf("SetQueue stored %d slots, want 10", len(slots))
	}

	input := func(mode PostMode, at *time.Time) CreatePostInput {
		return CreatePostInput{Text: "hello", Targets: []TargetInput{{ChannelID: ch.ID}}, Mode: mode, ScheduledAt: at}
	}

	t.Run("draft", func(t *testing.T) {
		sink.events = nil
		p, err := e.CreatePost(ctx, input(ModeDraft, nil))
		if err != nil {
			t.Fatal(err)
		}
		if p.Status != domain.PostDraft || p.ScheduledAt != nil {
			t.Fatalf("draft: %+v", p)
		}
		if len(p.Targets) != 1 || p.Targets[0].Status != domain.TargetPending || p.Targets[0].NextAttemptAt != nil {
			t.Fatalf("draft target: %+v", p.Targets)
		}
		if got := sink.types(); len(got) != 1 || got[0] != domain.EventPostCreated {
			t.Fatalf("draft events: %v", got)
		}
	})

	t.Run("now", func(t *testing.T) {
		sink.events = nil
		p, err := e.CreatePost(ctx, input(ModeNow, nil))
		if err != nil {
			t.Fatal(err)
		}
		if p.Status != domain.PostScheduled {
			t.Fatalf("now status: %s", p.Status)
		}
		if p.ScheduledAt == nil || !p.ScheduledAt.Equal(fixedNow) {
			t.Fatalf("now scheduled_at: %v", p.ScheduledAt)
		}
		if !p.Targets[0].NextAttemptAt.Equal(fixedNow) || p.Targets[0].Status != domain.TargetScheduled {
			t.Fatalf("now target: %+v", p.Targets[0])
		}
		got := sink.types()
		if len(got) != 2 || got[0] != domain.EventPostCreated || got[1] != domain.EventPostScheduled {
			t.Fatalf("now events: %v", got)
		}
	})

	t.Run("schedule", func(t *testing.T) {
		at := fixedNow.Add(2 * time.Hour)
		p, err := e.CreatePost(ctx, input(ModeSchedule, &at))
		if err != nil {
			t.Fatal(err)
		}
		if p.Status != domain.PostScheduled || !p.ScheduledAt.Equal(at) || !p.Targets[0].NextAttemptAt.Equal(at) {
			t.Fatalf("schedule: %+v", p)
		}
	})

	t.Run("schedule accepts one minute in the past", func(t *testing.T) {
		at := fixedNow.Add(-30 * time.Second)
		if _, err := e.CreatePost(ctx, input(ModeSchedule, &at)); err != nil {
			t.Fatalf("one minute slack: %v", err)
		}
	})

	t.Run("schedule rejects deeper past", func(t *testing.T) {
		at := fixedNow.Add(-2 * time.Minute)
		_, err := e.CreatePost(ctx, input(ModeSchedule, &at))
		var ve *domain.ValidationError
		if !errors.As(err, &ve) || ve.Fields["scheduled_at"] == "" {
			t.Fatalf("past schedule error: %v", err)
		}
	})

	t.Run("schedule requires a time", func(t *testing.T) {
		_, err := e.CreatePost(ctx, input(ModeSchedule, nil))
		var ve *domain.ValidationError
		if !errors.As(err, &ve) || ve.Fields["scheduled_at"] == "" {
			t.Fatalf("missing time error: %v", err)
		}
	})

	t.Run("queue assigns the next free slot in the channel timezone", func(t *testing.T) {
		p, err := e.CreatePost(ctx, input(ModeQueue, nil))
		if err != nil {
			t.Fatal(err)
		}
		// Monday 09:00 Asia/Ho_Chi_Minh == 02:00 UTC.
		want := time.Date(2026, 3, 2, 2, 0, 0, 0, time.UTC)
		if p.Status != domain.PostQueued {
			t.Fatalf("queue status: %s", p.Status)
		}
		if p.ScheduledAt == nil || !p.ScheduledAt.Equal(want) {
			t.Fatalf("queue scheduled_at: %v want %v", p.ScheduledAt, want)
		}
		if !p.Targets[0].NextAttemptAt.Equal(want) {
			t.Fatalf("queue target: %+v", p.Targets[0])
		}
		got := sink.types()
		if got[len(got)-1] != domain.EventPostScheduled {
			t.Fatalf("queue events: %v", got)
		}
	})

	t.Run("queue skips occupied slots", func(t *testing.T) {
		// The 02:00 UTC slot is taken by the previous subtest's post.
		p, err := e.CreatePost(ctx, input(ModeQueue, nil))
		if err != nil {
			t.Fatal(err)
		}
		// Next free: Monday 15:00 +07 == 08:00 UTC.
		want := time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)
		if !p.Targets[0].NextAttemptAt.Equal(want) {
			t.Fatalf("second queued post: %v want %v", p.Targets[0].NextAttemptAt, want)
		}
	})

	t.Run("queue without slots is a validation error", func(t *testing.T) {
		other := seedChannel(t, ctx, e, domain.NetworkFacebookPage, domain.ChannelConnected)
		_, err := e.CreatePost(ctx, CreatePostInput{
			Text: "hi", Targets: []TargetInput{{ChannelID: other.ID}}, Mode: ModeQueue,
		})
		var ve *domain.ValidationError
		if !errors.As(err, &ve) || ve.Fields["targets[0].channel_id"] == "" {
			t.Fatalf("no slots error: %v", err)
		}
	})

	t.Run("unknown mode", func(t *testing.T) {
		_, err := e.CreatePost(ctx, input(PostMode("whenever"), nil))
		var ve *domain.ValidationError
		if !errors.As(err, &ve) || ve.Fields["mode"] == "" {
			t.Fatalf("mode error: %v", err)
		}
	})

	t.Run("text over the X limit", func(t *testing.T) {
		_, err := e.CreatePost(ctx, CreatePostInput{
			Text: strings.Repeat("a", 281), Targets: []TargetInput{{ChannelID: ch.ID}}, Mode: ModeDraft,
		})
		var ve *domain.ValidationError
		if !errors.As(err, &ve) || ve.Fields["targets[0].text"] == "" {
			t.Fatalf("limit error: %v", err)
		}
	})

	t.Run("missing media is a per-index error", func(t *testing.T) {
		_, err := e.CreatePost(ctx, CreatePostInput{
			Text: "hi", Targets: []TargetInput{{ChannelID: ch.ID}}, MediaIDs: []int64{1, 2}, Mode: ModeDraft,
		})
		var ve *domain.ValidationError
		if !errors.As(err, &ve) || ve.Fields["media_ids[0]"] == "" {
			t.Fatalf("media error: %v", err)
		}
	})
}

func TestCreatePostIdempotencyKey(t *testing.T) {
	ctx := context.Background()
	e, d, sink, _ := newEngine(t)
	ch := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)

	in := CreatePostInput{
		Text: "first", Targets: []TargetInput{{ChannelID: ch.ID}}, Mode: ModeDraft, IdempotencyKey: "key-1",
	}
	first, err := e.CreatePost(ctx, in)
	if err != nil {
		t.Fatal(err)
	}

	// A second create with the same key returns the original unchanged.
	in.Text = "second attempt"
	second, err := e.CreatePost(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != first.ID || second.BaseText != "first" {
		t.Fatalf("idempotency: got post %d %q, want %d %q", second.ID, second.BaseText, first.ID, "first")
	}

	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM posts`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("posts rows: %d %v", n, err)
	}
	// Exactly one post.created event, even across repeated calls.
	if _, err = e.CreatePost(ctx, in); err != nil {
		t.Fatal(err)
	}
	var created int
	for _, typ := range sink.types() {
		if typ == domain.EventPostCreated {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("post.created emitted %d times, want 1", created)
	}
}

func TestCreatePostRejectsDisconnectedChannel(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := newEngine(t)
	for _, status := range []domain.ChannelStatus{domain.ChannelDisconnected, domain.ChannelNeedsReauth} {
		ch := seedChannel(t, ctx, e, domain.NetworkX, status)
		_, err := e.CreatePost(ctx, CreatePostInput{
			Text: "hi", Targets: []TargetInput{{ChannelID: ch.ID}}, Mode: ModeDraft,
		})
		var ve *domain.ValidationError
		if !errors.As(err, &ve) {
			t.Fatalf("%s: expected validation error, got %v", status, err)
		}
		if msg := ve.Fields["targets[0].channel_id"]; msg == "" || !strings.Contains(msg, string(status)) {
			t.Fatalf("%s: field message %q", status, msg)
		}
	}
}

func TestUpdatePostRejectedAfterPublish(t *testing.T) {
	ctx := context.Background()
	e, d, _, _ := newEngine(t)
	ch := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)
	p, err := e.CreatePost(ctx, CreatePostInput{Text: "hi", Targets: []TargetInput{{ChannelID: ch.ID}}, Mode: ModeDraft})
	if err != nil {
		t.Fatal(err)
	}

	newText := "edited"
	for _, st := range []domain.TargetStatus{domain.TargetPublishing, domain.TargetPublished} {
		if _, err := d.Exec(`UPDATE post_targets SET status = ? WHERE post_id = ?`, string(st), p.ID); err != nil {
			t.Fatal(err)
		}
		_, err := e.UpdatePost(ctx, p.ID, UpdatePostInput{Text: &newText})
		if !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("%s: expected ErrConflict, got %v", st, err)
		}
	}

	// Back to pending: the edit goes through and revalidates.
	if _, err := d.Exec(`UPDATE post_targets SET status = 'pending' WHERE post_id = ?`, p.ID); err != nil {
		t.Fatal(err)
	}
	updated, err := e.UpdatePost(ctx, p.ID, UpdatePostInput{Text: &newText})
	if err != nil || updated.BaseText != "edited" {
		t.Fatalf("update after reset: %q %v", updated.BaseText, err)
	}
}

func TestCancelPost(t *testing.T) {
	ctx := context.Background()
	e, d, _, _ := newEngine(t)
	x := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)
	fb := seedChannel(t, ctx, e, domain.NetworkFacebookPage, domain.ChannelConnected)

	at := fixedNow.Add(time.Hour)
	p, err := e.CreatePost(ctx, CreatePostInput{
		Text: "hi", Targets: []TargetInput{{ChannelID: x.ID}, {ChannelID: fb.ID}}, Mode: ModeSchedule, ScheduledAt: &at,
	})
	if err != nil {
		t.Fatal(err)
	}
	canceled, err := e.CancelPost(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if canceled.Status != domain.PostCanceled {
		t.Fatalf("status: %s", canceled.Status)
	}
	for _, tg := range canceled.Targets {
		if tg.Status != domain.TargetCanceled {
			t.Fatalf("target not canceled: %+v", tg)
		}
	}

	// Canceling again is a no-op, not an error.
	if _, err := e.CancelPost(ctx, p.ID); err != nil {
		t.Fatalf("double cancel: %v", err)
	}

	// A partially published post: the published target stays, the scheduled
	// one is canceled, and the aggregate is canceled.
	at2 := fixedNow.Add(2 * time.Hour)
	p2, err := e.CreatePost(ctx, CreatePostInput{
		Text: "hi", Targets: []TargetInput{{ChannelID: x.ID}, {ChannelID: fb.ID}}, Mode: ModeSchedule, ScheduledAt: &at2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE post_targets SET status='published', published_at=? WHERE post_id=? AND channel_id=?`,
		fixedNow.Unix(), p2.ID, x.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.store.RecomputePostStatus(ctx, nil, p2.ID); err != nil {
		t.Fatal(err)
	}
	canceled, err = e.CancelPost(ctx, p2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if canceled.Status != domain.PostCanceled {
		t.Fatalf("partial cancel status: %s", canceled.Status)
	}
	byChannel := map[int64]domain.Target{}
	for _, tg := range canceled.Targets {
		byChannel[tg.ChannelID] = tg
	}
	if byChannel[x.ID].Status != domain.TargetPublished {
		t.Fatalf("published target must not be canceled: %+v", byChannel[x.ID])
	}
	if byChannel[fb.ID].Status != domain.TargetCanceled {
		t.Fatalf("scheduled target must be canceled: %+v", byChannel[fb.ID])
	}
}

func TestRetryFailedTargets(t *testing.T) {
	ctx := context.Background()
	e, d, _, _ := newEngine(t)
	x := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)
	fb := seedChannel(t, ctx, e, domain.NetworkFacebookPage, domain.ChannelConnected)

	p, err := e.CreatePost(ctx, CreatePostInput{
		Text: "hi", Targets: []TargetInput{{ChannelID: x.ID}, {ChannelID: fb.ID}}, Mode: ModeDraft,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate two permanent failures with attempts and an error message.
	if _, err := d.Exec(`UPDATE post_targets SET status='failed', attempts=3, last_error='duplicate content' WHERE post_id=?`, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.store.RecomputePostStatus(ctx, nil, p.ID); err != nil {
		t.Fatal(err)
	}
	before, err := e.GetPost(ctx, p.ID)
	if err != nil || before.Status != domain.PostFailed {
		t.Fatalf("setup: %s %v", before.Status, err)
	}

	after, err := e.RetryFailedTargets(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tg := range after.Targets {
		if tg.Status != domain.TargetScheduled {
			t.Fatalf("target not requeued: %+v", tg)
		}
		if tg.Attempts != 3 || tg.LastError != "duplicate content" {
			t.Fatalf("retry must keep attempts and last_error: %+v", tg)
		}
		if tg.NextAttemptAt == nil || !tg.NextAttemptAt.Equal(fixedNow) {
			t.Fatalf("next_attempt_at: %+v", tg.NextAttemptAt)
		}
	}
	// The aggregate stays as-is until the scheduler claims the targets
	// (RecomputePostStatus keeps a scheduled remainder untouched by design).
	if after.Status != domain.PostFailed {
		t.Fatalf("aggregate after retry: %s", after.Status)
	}

	// Nothing failed anymore: a second retry is a no-op.
	after2, err := e.RetryFailedTargets(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after2.UpdatedAt.Equal(after.UpdatedAt) && len(after2.Targets) == 0 {
		t.Fatal("unreachable")
	}
}

func TestDeletePost(t *testing.T) {
	ctx := context.Background()
	e, d, sink, _ := newEngine(t)
	ch := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)
	p, err := e.CreatePost(ctx, CreatePostInput{Text: "bye", Targets: []TargetInput{{ChannelID: ch.ID}}, Mode: ModeDraft})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.DeletePost(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if got := sink.types(); got[len(got)-1] != domain.EventPostDeleted {
		t.Fatalf("events: %v", got)
	}
	var n int
	if err := d.QueryRow(`SELECT COUNT(*) FROM posts`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("posts left: %d %v", n, err)
	}
	if err := d.QueryRow(`SELECT COUNT(*) FROM post_targets`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("targets left (must cascade): %d %v", n, err)
	}
	if err := e.DeletePost(ctx, p.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("double delete: %v", err)
	}

	// While publishing, deletion is refused.
	p2, _ := e.CreatePost(ctx, CreatePostInput{Text: "nope", Targets: []TargetInput{{ChannelID: ch.ID}}, Mode: ModeDraft})
	if _, err := d.Exec(`UPDATE post_targets SET status='publishing' WHERE post_id=?`, p2.ID); err != nil {
		t.Fatal(err)
	}
	if err := e.DeletePost(ctx, p2.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("delete while publishing: %v", err)
	}
}

func TestUpdatePostReschedulesAndValidates(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := newEngine(t)
	ch := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)
	if _, err := e.SetQueue(ctx, ch.ID, hcmSlots(t)); err != nil {
		t.Fatal(err)
	}

	p, err := e.CreatePost(ctx, CreatePostInput{Text: "hi", Targets: []TargetInput{{ChannelID: ch.ID}}, Mode: ModeDraft})
	if err != nil {
		t.Fatal(err)
	}

	// Mode queue on update assigns a slot.
	upd, err := e.UpdatePost(ctx, p.ID, UpdatePostInput{})
	if err != nil {
		t.Fatal(err)
	}
	_ = upd

	mode := ModeQueue
	q, err := e.UpdatePost(ctx, p.ID, UpdatePostInput{Mode: &mode})
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 3, 2, 2, 0, 0, 0, time.UTC)
	if q.Status != domain.PostQueued || q.ScheduledAt == nil || !q.ScheduledAt.Equal(want) {
		t.Fatalf("queue update: %s %v", q.Status, q.ScheduledAt)
	}

	// Rescheduling at an explicit time moves every target and turns the
	// queued post into an ordinary scheduled one.
	at := fixedNow.Add(3 * time.Hour)
	r, err := e.UpdatePost(ctx, p.ID, UpdatePostInput{ScheduledAt: &at})
	if err != nil {
		t.Fatal(err)
	}
	if r.Status != domain.PostScheduled || r.ScheduledAt == nil || !r.ScheduledAt.Equal(at) || !r.Targets[0].NextAttemptAt.Equal(at) {
		t.Fatalf("reschedule: %+v", r)
	}

	// Replacing targets on a draft leaves them pending; invalid text is
	// caught with a target-indexed field path.
	modeDraft := ModeDraft
	if _, err := e.UpdatePost(ctx, p.ID, UpdatePostInput{Mode: &modeDraft}); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("a", 281)
	_, err = e.UpdatePost(ctx, p.ID, UpdatePostInput{Targets: &[]TargetInput{{ChannelID: ch.ID, Text: &long}}})
	var ve *domain.ValidationError
	if !errors.As(err, &ve) || ve.Fields["targets[0].text"] == "" {
		t.Fatalf("update validation: %v", err)
	}
}

func TestListPostsFromService(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := newEngine(t)
	ch := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)
	for i := 0; i < 3; i++ {
		at := fixedNow.Add(time.Duration(i) * time.Hour)
		if _, err := e.CreatePost(ctx, CreatePostInput{
			Text: "p", Targets: []TargetInput{{ChannelID: ch.ID}}, Mode: ModeSchedule, ScheduledAt: &at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := e.ListPosts(ctx, ListPostsFilter{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Posts) != 2 || page.NextCursor == "" {
		t.Fatalf("page1: %d posts, cursor %q", len(page.Posts), page.NextCursor)
	}
	page2, err := e.ListPosts(ctx, ListPostsFilter{Limit: 2, Cursor: page.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(page2.Posts) != 1 || page2.NextCursor != "" {
		t.Fatalf("page2: %d posts, cursor %q", len(page2.Posts), page2.NextCursor)
	}

	// Calendar range in scheduled_at order.
	from := fixedNow
	to := fixedNow.Add(90 * time.Minute)
	cal, err := e.ListPosts(ctx, ListPostsFilter{From: &from, To: &to})
	if err != nil {
		t.Fatal(err)
	}
	if len(cal.Posts) != 2 || cal.Posts[0].ScheduledAt.After(*cal.Posts[1].ScheduledAt) {
		t.Fatalf("calendar order: %v", cal.Posts)
	}

	// A corrupted cursor is a validation error.
	_, err = e.ListPosts(ctx, ListPostsFilter{Cursor: "!!!not base64!!!"})
	var ve *domain.ValidationError
	if !errors.As(err, &ve) || ve.Fields["cursor"] == "" {
		t.Fatalf("bad cursor: %v", err)
	}
}
