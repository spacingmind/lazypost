package core

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// reviewEngine returns an engine with one connected channel and queue slots,
// plus the fixed clock used by the other core tests.
func reviewEngine(t *testing.T) (*Engine, context.Context, domain.Channel, *recSink) {
	t.Helper()
	e, _, sink, _ := newEngine(t)
	ctx := context.Background()
	ch := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)
	if _, err := e.SetQueue(ctx, ch.ID, hcmSlots(t)); err != nil {
		t.Fatal(err)
	}
	return e, ctx, ch, sink
}

func reviewCreate(t *testing.T, e *Engine, ctx context.Context, ch domain.Channel, source, mode string, at *time.Time) domain.Post {
	t.Helper()
	p, err := e.CreatePost(ctx, CreatePostInput{
		Text:        "review me",
		Targets:     []TargetInput{{ChannelID: ch.ID}},
		Mode:        PostMode(mode),
		ScheduledAt: at,
		Source:      source,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReviewGateDefaultIsAPI(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	value, found, err := e.GetSetting(ctx, SettingReviewRequiredFor)
	if err != nil || !found || value != ReviewAPI {
		t.Fatalf("default review_required_for = %q, found=%v, err=%v", value, found, err)
	}

	if p := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeNow), nil); p.Status != domain.PostPendingReview {
		t.Fatalf("api post status = %s, want pending_review", p.Status)
	}
	if p := reviewCreate(t, e, ctx, ch, SourceMCP, string(ModeNow), nil); p.Status != domain.PostPendingReview {
		t.Fatalf("mcp post status = %s, want pending_review", p.Status)
	}
	if p := reviewCreate(t, e, ctx, ch, SourceWeb, string(ModeNow), nil); p.Status != domain.PostScheduled {
		t.Fatalf("web post status = %s, want scheduled", p.Status)
	}
	if p := reviewCreate(t, e, ctx, ch, "", string(ModeNow), nil); p.Status != domain.PostScheduled {
		t.Fatalf("empty source should mean web, got %s", p.Status)
	}
}

func TestReviewGateNoneNeverPends(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	if err := e.SetSetting(ctx, SettingReviewRequiredFor, ReviewNone); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{SourceWeb, SourceAPI, SourceMCP} {
		if p := reviewCreate(t, e, ctx, ch, source, string(ModeNow), nil); p.Status != domain.PostScheduled {
			t.Fatalf("source %s: status = %s, want scheduled", source, p.Status)
		}
	}
}

func TestReviewGateAllIncludesWeb(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	if err := e.SetSetting(ctx, SettingReviewRequiredFor, ReviewAll); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{SourceWeb, "", SourceAPI, SourceMCP} {
		if p := reviewCreate(t, e, ctx, ch, source, string(ModeNow), nil); p.Status != domain.PostPendingReview {
			t.Fatalf("source %q: status = %s, want pending_review", source, p.Status)
		}
	}
}

func TestReviewDraftIsNeverGated(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	if err := e.SetSetting(ctx, SettingReviewRequiredFor, ReviewAll); err != nil {
		t.Fatal(err)
	}
	p := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeDraft), nil)
	if p.Status != domain.PostDraft || p.ScheduledAt != nil {
		t.Fatalf("gated draft: %+v", p)
	}
	if len(p.Targets) != 1 || p.Targets[0].Status != domain.TargetPending || p.Targets[0].NextAttemptAt != nil {
		t.Fatalf("gated draft target: %+v", p.Targets)
	}
}

func TestApproveKeepsScheduleTime(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	at := fixedNow.Add(2 * time.Hour)
	created := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeSchedule), &at)
	if created.Status != domain.PostPendingReview || !created.Targets[0].NextAttemptAt.Equal(at) {
		t.Fatalf("gated schedule: %+v", created)
	}

	approved, err := e.ApprovePost(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if approved.Status != domain.PostScheduled || !approved.ScheduledAt.Equal(at) {
		t.Fatalf("approved post: %+v", approved)
	}
	if !approved.Targets[0].NextAttemptAt.Equal(at) || approved.Targets[0].Status != domain.TargetScheduled {
		t.Fatalf("approved target: %+v", approved.Targets[0])
	}
}

func TestApproveKeepsQueueSlot(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	created := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeQueue), nil)
	if created.Status != domain.PostPendingReview || created.Targets[0].NextAttemptAt == nil {
		t.Fatalf("gated queue post: %+v", created)
	}
	slot := *created.Targets[0].NextAttemptAt

	approved, err := e.ApprovePost(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if approved.Status != domain.PostQueued || !approved.ScheduledAt.Equal(slot) || !approved.Targets[0].NextAttemptAt.Equal(slot) {
		t.Fatalf("approved queue post: %+v", approved)
	}

	// The slot is still occupied after approval: another queue post gets the
	// next free one.
	second := reviewCreate(t, e, ctx, ch, SourceWeb, string(ModeQueue), nil)
	if second.Targets[0].NextAttemptAt == nil || second.Targets[0].NextAttemptAt.Equal(slot) {
		t.Fatalf("queue slot was released by approval: %+v", second.Targets[0])
	}
}

func TestApproveNowBecomesDue(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	created := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeNow), nil)
	if created.Status != domain.PostPendingReview || !created.Targets[0].NextAttemptAt.Equal(fixedNow) {
		t.Fatalf("gated now post: %+v", created)
	}
	if claimed, err := e.store.ClaimDueTargets(ctx, fixedNow.Add(time.Second), "w1", 10); err != nil || len(claimed) != 0 {
		t.Fatalf("pending_review must not be claimed: n=%d err=%v", len(claimed), err)
	}

	approved, err := e.ApprovePost(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if approved.Status != domain.PostScheduled {
		t.Fatalf("approved status = %s", approved.Status)
	}
	claimed, err := e.store.ClaimDueTargets(ctx, fixedNow.Add(time.Second), "w2", 10)
	if err != nil || len(claimed) != 1 || claimed[0].TargetID != created.Targets[0].ID {
		t.Fatalf("approved now post must be due: %+v err=%v", claimed, err)
	}
}

func TestRejectReleasesSlot(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	created := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeQueue), nil)
	slot := *created.Targets[0].NextAttemptAt

	rejected, err := e.RejectPost(ctx, created.ID, "not this week")
	if err != nil {
		t.Fatal(err)
	}
	if rejected.Status != domain.PostRejected {
		t.Fatalf("rejected status = %s", rejected.Status)
	}
	status, mode, note, err := e.store.ReviewState(ctx, created.ID)
	if err != nil || mode != "" || note != "not this week" {
		t.Fatalf("review state = %s %q %q err=%v", status, mode, note, err)
	}
	if len(rejected.Targets) != 1 || rejected.Targets[0].Status != domain.TargetPending || rejected.Targets[0].NextAttemptAt != nil {
		t.Fatalf("rejected target: %+v", rejected.Targets)
	}
	if claimed, err := e.store.ClaimDueTargets(ctx, fixedNow.Add(24*time.Hour), "w1", 10); err != nil || len(claimed) != 0 {
		t.Fatalf("rejected target must not be claimed: n=%d err=%v", len(claimed), err)
	}

	// With the slot freed, a fresh queue post can take it.
	next := reviewCreate(t, e, ctx, ch, SourceWeb, string(ModeQueue), nil)
	if next.Targets[0].NextAttemptAt == nil || !next.Targets[0].NextAttemptAt.Equal(slot) {
		t.Fatalf("slot not released: got %v, want %v", next.Targets[0].NextAttemptAt, slot)
	}
}

func TestApproveRejectConflictUnlessPending(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	// Web posts skip the default gate, so neither transition is allowed.
	plain := reviewCreate(t, e, ctx, ch, SourceWeb, string(ModeNow), nil)
	if _, err := e.ApprovePost(ctx, plain.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("approve of a scheduled post: %v", err)
	}
	if _, err := e.RejectPost(ctx, plain.ID, ""); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("reject of a scheduled post: %v", err)
	}

	held := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeNow), nil)
	if _, err := e.ApprovePost(ctx, held.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ApprovePost(ctx, held.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("second approve: %v", err)
	}
	if _, err := e.RejectPost(ctx, held.ID, ""); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("reject after approve: %v", err)
	}
	if _, err := e.ApprovePost(ctx, 999999); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("approve of a missing post: %v", err)
	}
}

func TestReviewWebhookEvents(t *testing.T) {
	e, ctx, ch, sink := reviewEngine(t)
	for _, event := range []string{domain.EventPostPendingReview, domain.EventPostApproved, domain.EventPostRejected} {
		if !slices.Contains(domain.AllEvents, event) {
			t.Fatalf("AllEvents is missing %q", event)
		}
	}

	at := fixedNow.Add(time.Hour)
	p := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeSchedule), &at)
	if got := sink.types(); !reflect.DeepEqual(got, []string{domain.EventPostCreated, domain.EventPostPendingReview}) {
		t.Fatalf("create events = %v", got)
	}
	sink.events = nil
	if _, err := e.ApprovePost(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if got := sink.types(); !reflect.DeepEqual(got, []string{domain.EventPostApproved, domain.EventPostScheduled}) {
		t.Fatalf("approve events = %v", got)
	}

	sink.events = nil
	other := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeNow), nil)
	sink.events = nil
	if _, err := e.RejectPost(ctx, other.ID, ""); err != nil {
		t.Fatal(err)
	}
	if got := sink.types(); !reflect.DeepEqual(got, []string{domain.EventPostRejected}) {
		t.Fatalf("reject events = %v", got)
	}
}

func TestRecomputeKeepsPendingReview(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	p := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeQueue), nil)
	if p.Status != domain.PostPendingReview || p.Targets[0].Status != domain.TargetScheduled {
		t.Fatalf("setup: %s / %s", p.Status, p.Targets[0].Status)
	}
	if err := e.store.RecomputePostStatus(ctx, nil, p.ID); err != nil {
		t.Fatal(err)
	}
	got, err := e.GetPost(ctx, p.ID)
	if err != nil || got.Status != domain.PostPendingReview {
		t.Fatalf("after recompute: status=%s err=%v, want pending_review", got.Status, err)
	}
}

// A draft that API/MCP schedules later must pass the gate too, otherwise an
// agent could save a draft and promote it past the review.
func TestReviewGateAppliesWhenSchedulingExistingDraft(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	draft := reviewCreate(t, e, ctx, ch, SourceMCP, string(ModeDraft), nil)
	mode := ModeNow
	held, err := e.UpdatePost(ctx, draft.ID, UpdatePostInput{Mode: &mode, Source: SourceMCP})
	if err != nil || held.Status != domain.PostPendingReview {
		t.Fatalf("mcp scheduling a draft: status=%s err=%v", held.Status, err)
	}
	if _, requested, _, err := e.store.ReviewState(ctx, draft.ID); err != nil || requested != string(ModeNow) {
		t.Fatalf("requested mode = %q err=%v", requested, err)
	}
	approved, err := e.ApprovePost(ctx, draft.ID)
	if err != nil || approved.Status != domain.PostScheduled {
		t.Fatalf("approve: %s %v", approved.Status, err)
	}

	// The web composer (empty source) is not gated by default.
	other := reviewCreate(t, e, ctx, ch, "", string(ModeDraft), nil)
	got, err := e.UpdatePost(ctx, other.ID, UpdatePostInput{Mode: &mode})
	if err != nil || got.Status != domain.PostScheduled {
		t.Fatalf("web scheduling a draft: status=%s err=%v", got.Status, err)
	}
}

// Canceling a held post must not leave it pending_review with canceled
// targets, or a later approval would resurrect it.
func TestCancelPendingReviewPost(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	p := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeNow), nil)
	canceled, err := e.CancelPost(ctx, p.ID)
	if err != nil || canceled.Status != domain.PostCanceled {
		t.Fatalf("cancel: status=%s err=%v", canceled.Status, err)
	}
	if _, err := e.ApprovePost(ctx, p.ID); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("approve of a canceled post: %v", err)
	}
}

func TestEditingApprovedPostGoesBackToReview(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	at := fixedNow.Add(2 * time.Hour)
	created := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeSchedule), &at)
	if _, err := e.ApprovePost(ctx, created.ID); err != nil {
		t.Fatal(err)
	}

	text := "sneaky new text nobody reviewed"
	edited, err := e.UpdatePost(ctx, created.ID, UpdatePostInput{Text: &text, Source: SourceAPI})
	if err != nil {
		t.Fatal(err)
	}
	if edited.Status != domain.PostPendingReview {
		t.Fatalf("a content edit from the API of an approved post must return to review, got %s", edited.Status)
	}
	if edited.ScheduledAt == nil || !edited.ScheduledAt.Equal(at) {
		t.Fatalf("the requested time changed: %v", edited.ScheduledAt)
	}

	// The same approval path releases it again with the original timing.
	approved, err := e.ApprovePost(ctx, created.ID)
	if err != nil || approved.Status != domain.PostScheduled || approved.BaseText != text {
		t.Fatalf("approve after edit: %+v %v", approved, err)
	}

	// A human edit in the web UI is not gated under the default setting.
	web := "edited by the admin"
	got, err := e.UpdatePost(ctx, created.ID, UpdatePostInput{Text: &web, Source: SourceWeb})
	if err != nil || got.Status != domain.PostScheduled {
		t.Fatalf("web edit: %s %v", got.Status, err)
	}
	// Label-only edits never change what is published.
	if got, err = e.UpdatePost(ctx, created.ID, UpdatePostInput{LabelIDs: &[]int64{}, Source: SourceAPI}); err != nil || got.Status != domain.PostScheduled {
		t.Fatalf("label edit: %s %v", got.Status, err)
	}
}

func TestEditingApprovedQueuePostKeepsItsSlot(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	created := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeQueue), nil)
	slot := *created.Targets[0].NextAttemptAt
	if _, err := e.ApprovePost(ctx, created.ID); err != nil {
		t.Fatal(err)
	}

	text := "queue edit"
	edited, err := e.UpdatePost(ctx, created.ID, UpdatePostInput{
		Text: &text, Targets: &[]TargetInput{{ChannelID: ch.ID}}, Source: SourceAPI,
	})
	if err != nil {
		t.Fatal(err)
	}
	if edited.Status != domain.PostPendingReview || !edited.Targets[0].NextAttemptAt.Equal(slot) {
		t.Fatalf("after the edit: status=%s slot=%v want %v", edited.Status, edited.Targets[0].NextAttemptAt, slot)
	}
	approved, err := e.ApprovePost(ctx, created.ID)
	if err != nil || approved.Status != domain.PostQueued || !approved.Targets[0].NextAttemptAt.Equal(slot) {
		t.Fatalf("approve: %+v %v", approved, err)
	}
}

func TestEditingHeldQueuePostKeepsItsSlot(t *testing.T) {
	e, ctx, ch, _ := reviewEngine(t)
	held := reviewCreate(t, e, ctx, ch, SourceAPI, string(ModeQueue), nil)
	slot := *held.Targets[0].NextAttemptAt

	// The composer always sends the whole target set: "Save and approve" must
	// not bump the post to the next free slot.
	text := "edited while held"
	edited, err := e.UpdatePost(ctx, held.ID, UpdatePostInput{
		Text: &text, Targets: &[]TargetInput{{ChannelID: ch.ID}}, Source: SourceWeb,
	})
	if err != nil {
		t.Fatal(err)
	}
	if edited.Status != domain.PostPendingReview || !edited.Targets[0].NextAttemptAt.Equal(slot) {
		t.Fatalf("held edit: status=%s slot=%v want %v", edited.Status, edited.Targets[0].NextAttemptAt, slot)
	}
}
