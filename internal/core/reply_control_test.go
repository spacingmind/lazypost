package core

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

func replyControlOf(t *testing.T, p domain.Post, channelID int64) string {
	t.Helper()
	for _, tg := range p.Targets {
		if tg.ChannelID == channelID {
			return tg.ReplyControl
		}
	}
	t.Fatalf("post %d has no target for channel %d", p.ID, channelID)
	return ""
}

func TestReplyControlPersistsAndSurvivesApproval(t *testing.T) {
	e, _, _, _ := newEngine(t)
	ctx := context.Background()
	th := seedChannel(t, ctx, e, domain.NetworkThreads, domain.ChannelConnected)

	for _, want := range []string{"everyone", "accounts_you_follow", "mentioned_only", ""} {
		p, err := e.CreatePost(ctx, CreatePostInput{
			Text: "hello", Targets: []TargetInput{{ChannelID: th.ID, ReplyControl: want}}, Mode: ModeDraft,
		})
		if err != nil {
			t.Fatalf("reply_control %q: %v", want, err)
		}
		if got := replyControlOf(t, p, th.ID); got != want {
			t.Fatalf("created with %q, stored %q", want, got)
		}
		reloaded, err := e.GetPost(ctx, p.ID)
		if err != nil || replyControlOf(t, reloaded, th.ID) != want {
			t.Fatalf("reload with %q: %+v %v", want, reloaded.Targets, err)
		}
	}

	// A held post keeps it through edit-without-targets and approval.
	at := fixedNow.Add(time.Hour)
	held, err := e.CreatePost(ctx, CreatePostInput{
		Text: "held", Targets: []TargetInput{{ChannelID: th.ID, ReplyControl: "accounts_you_follow"}},
		Mode: ModeSchedule, ScheduledAt: &at, Source: SourceAPI,
	})
	if err != nil || held.Status != domain.PostPendingReview {
		t.Fatalf("held: %+v %v", held.Status, err)
	}
	mode := ModeSchedule
	edited, err := e.UpdatePost(ctx, held.ID, UpdatePostInput{Mode: &mode, ScheduledAt: &at, Source: SourceWeb})
	if err != nil {
		t.Fatal(err)
	}
	if got := replyControlOf(t, edited, th.ID); got != "accounts_you_follow" {
		t.Fatalf("reply_control lost on update: %q", got)
	}
	// Re-held by the gate if the edit came from the API again; approve either way.
	if edited.Status == domain.PostPendingReview {
		if edited, err = e.ApprovePost(ctx, held.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := replyControlOf(t, edited, th.ID); got != "accounts_you_follow" {
		t.Fatalf("reply_control lost on approval: %q", got)
	}

	// Replacing the target set is explicit: the new value wins.
	targets := []TargetInput{{ChannelID: th.ID, ReplyControl: "mentioned_only"}}
	replaced, err := e.UpdatePost(ctx, held.ID, UpdatePostInput{Targets: &targets})
	if err != nil || replyControlOf(t, replaced, th.ID) != "mentioned_only" {
		t.Fatalf("replace: %+v %v", replaced.Targets, err)
	}
}

func TestReplyControlValidation(t *testing.T) {
	e, _, _, _ := newEngine(t)
	ctx := context.Background()
	th := seedChannel(t, ctx, e, domain.NetworkThreads, domain.ChannelConnected)
	x := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)

	for name, tc := range map[string]struct {
		targets []TargetInput
		field   string
	}{
		"unknown value":   {[]TargetInput{{ChannelID: th.ID, ReplyControl: "friends"}}, "targets[0].reply_control"},
		"wrong case":      {[]TargetInput{{ChannelID: th.ID, ReplyControl: "Everyone"}}, "targets[0].reply_control"},
		"on X":            {[]TargetInput{{ChannelID: x.ID, ReplyControl: "everyone"}}, "targets[0].reply_control"},
		"second target":   {[]TargetInput{{ChannelID: th.ID}, {ChannelID: x.ID, ReplyControl: "mentioned_only"}}, "targets[1].reply_control"},
		"whitespace only": {[]TargetInput{{ChannelID: th.ID, ReplyControl: " "}}, "targets[0].reply_control"},
	} {
		_, err := e.CreatePost(ctx, CreatePostInput{Text: "hi", Targets: tc.targets, Mode: ModeDraft})
		var ve *domain.ValidationError
		if !errors.As(err, &ve) {
			t.Errorf("%s: err = %v, want a validation error", name, err)
			continue
		}
		if _, ok := ve.Fields[tc.field]; !ok {
			t.Errorf("%s: fields = %v, want %s", name, ve.Fields, tc.field)
		}
	}
	// The update path validates the same way.
	p, err := e.CreatePost(ctx, CreatePostInput{Text: "hi", Targets: []TargetInput{{ChannelID: th.ID}}, Mode: ModeDraft})
	if err != nil {
		t.Fatal(err)
	}
	bad := []TargetInput{{ChannelID: th.ID, ReplyControl: "nobody"}}
	if _, err := e.UpdatePost(ctx, p.ID, UpdatePostInput{Targets: &bad}); err == nil {
		t.Fatal("update accepted an unknown reply_control")
	}
}
