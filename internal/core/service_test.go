package core

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

func TestQueueServiceNextFreeSlot(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := newEngine(t)
	ch := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)
	if _, err := e.SetQueue(ctx, ch.ID, hcmSlots(t)); err != nil {
		t.Fatal(err)
	}

	// With nothing scheduled: Monday 09:00 Asia/Ho_Chi_Minh == 02:00 UTC.
	got, err := e.NextFreeSlot(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 3, 2, 2, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("next free slot: %v want %v", got, want)
	}

	// A queued post occupies it; the next call skips to 15:00.
	if _, err := e.CreatePost(ctx, CreatePostInput{
		Text: "hi", Targets: []TargetInput{{ChannelID: ch.ID}}, Mode: ModeQueue,
	}); err != nil {
		t.Fatal(err)
	}
	got, err = e.NextFreeSlot(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	want = time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC)
	if !got.Equal(want) {
		t.Fatalf("after one queued post: %v want %v", got, want)
	}

	// A channel without slots errors.
	other := seedChannel(t, ctx, e, domain.NetworkFacebookPage, domain.ChannelConnected)
	if _, err := e.NextFreeSlot(ctx, other.ID); err == nil {
		t.Fatal("no slots must error")
	}
}

func TestSetQueueValidation(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := newEngine(t)
	ch := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)

	bad := [][]domain.QueueSlot{
		{{Weekday: time.Saturday + 2, TimeOfDay: "09:00"}}, // weekday out of range
		{{Weekday: time.Monday, TimeOfDay: "9:00"}},        // not HH:MM
		{{Weekday: time.Monday, TimeOfDay: "24:00"}},       // hour out of range
		{{Weekday: time.Monday, TimeOfDay: "09:60"}},       // minute out of range
		{ // duplicate slot
			{Weekday: time.Monday, TimeOfDay: "09:00"},
			{Weekday: time.Monday, TimeOfDay: "09:00"},
		},
	}
	for _, slots := range bad {
		if _, err := e.SetQueue(ctx, ch.ID, slots); err == nil {
			t.Fatalf("SetQueue must reject %+v", slots)
		}
	}

	// Good slots round-trip, and clearing works.
	stored, err := e.SetQueue(ctx, ch.ID, []domain.QueueSlot{
		{Weekday: time.Wednesday, TimeOfDay: "12:30"},
		{Weekday: time.Monday, TimeOfDay: "08:00"},
	})
	if err != nil || len(stored) != 2 || stored[0].ID == 0 {
		t.Fatalf("set: %+v %v", stored, err)
	}
	got, err := e.GetQueue(ctx, ch.ID)
	if err != nil || len(got) != 2 || got[0].TimeOfDay != "08:00" {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := e.SetQueue(ctx, ch.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ = e.GetQueue(ctx, ch.ID); len(got) != 0 {
		t.Fatalf("clear: %+v", got)
	}
	if _, err := e.GetQueue(ctx, 999); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown channel: %v", err)
	}
}

func TestChannelsService(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := newEngine(t)
	ch := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)

	list, err := e.ListChannels(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %d %v", len(list), err)
	}
	got, err := e.GetChannel(ctx, ch.ID)
	if err != nil || got.Status != domain.ChannelConnected {
		t.Fatalf("get: %+v %v", got, err)
	}

	// Timezone validation.
	if err := e.SetChannelTimezone(ctx, ch.ID, "Mars/Olympus_Mons"); err == nil {
		t.Fatal("invalid timezone must be rejected")
	}
	if err := e.SetChannelTimezone(ctx, ch.ID, "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	got, _ = e.GetChannel(ctx, ch.ID)
	if got.Timezone != "Europe/Berlin" {
		t.Fatalf("timezone: %q", got.Timezone)
	}

	// Disconnect: no longer targetable.
	if err := e.DisconnectChannel(ctx, ch.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.CreatePost(ctx, CreatePostInput{
		Text: "hi", Targets: []TargetInput{{ChannelID: ch.ID}}, Mode: ModeDraft,
	}); err == nil {
		t.Fatal("disconnected channel must not be targetable")
	}
}

func TestLabelsService(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := newEngine(t)
	ch := seedChannel(t, ctx, e, domain.NetworkX, domain.ChannelConnected)

	l, err := e.CreateLabel(ctx, " campaign ", "#0f0")
	if err != nil {
		t.Fatal(err)
	}
	if l.Name != "campaign" {
		t.Fatalf("name trimmed: %q", l.Name)
	}
	if _, err := e.CreateLabel(ctx, "campaign", ""); err == nil {
		t.Fatal("duplicate name must be rejected")
	}
	if _, err := e.CreateLabel(ctx, "  ", ""); err == nil {
		t.Fatal("empty name must be rejected")
	}

	// Labels attach to posts and survive reads.
	p, err := e.CreatePost(ctx, CreatePostInput{
		Text: "hi", Targets: []TargetInput{{ChannelID: ch.ID}}, Mode: ModeDraft, LabelIDs: []int64{l.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Labels) != 1 || p.Labels[0].Name != "campaign" {
		t.Fatalf("labels: %+v", p.Labels)
	}

	// Update and delete.
	upd, err := e.UpdateLabel(ctx, l.ID, "spring", "#00f")
	if err != nil || upd.Name != "spring" {
		t.Fatalf("update: %+v %v", upd, err)
	}
	if _, err := e.CreateLabel(ctx, "spring2", ""); err != nil {
		t.Fatal(err)
	}
	list, err := e.ListLabels(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list: %+v %v", list, err)
	}
	if err := e.DeleteLabel(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	// The post's label link cascaded away.
	p, err = e.GetPost(ctx, p.ID)
	if err != nil || len(p.Labels) != 0 {
		t.Fatalf("label cascade: %+v %v", p.Labels, err)
	}
}

// TestDisconnectChannelErasesCredentials: disconnecting an account must not
// leave its (encrypted) tokens in the database; reconnecting stores new ones.
func TestDisconnectChannelErasesCredentials(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := newEngine(t)
	exp := time.Now().Add(time.Hour).UTC()
	ch, err := e.store.UpsertChannel(ctx, domain.Channel{
		Network: domain.NetworkX, DisplayName: "x", ExternalID: "x-secret", Timezone: "UTC", TokenExpiresAt: &exp,
	}, []byte("sealed-access-token"), []byte("sealed-refresh-token"))
	if err != nil {
		t.Fatal(err)
	}
	if acc, ref, _, err := e.store.ChannelTokens(ctx, ch.ID); err != nil || len(acc) == 0 || len(ref) == 0 {
		t.Fatalf("setup: tokens must be stored: %v", err)
	}

	if err := e.DisconnectChannel(ctx, ch.ID); err != nil {
		t.Fatal(err)
	}
	acc, ref, gotExp, err := e.store.ChannelTokens(ctx, ch.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(acc) != 0 || len(ref) != 0 || gotExp != nil {
		t.Fatalf("disconnect left credentials behind: access=%d refresh=%d expires=%v", len(acc), len(ref), gotExp)
	}
	got, _ := e.GetChannel(ctx, ch.ID)
	if got.Status != domain.ChannelDisconnected {
		t.Fatalf("status = %s", got.Status)
	}
	if err := e.DisconnectChannel(ctx, 999999); err == nil {
		t.Fatal("disconnecting an unknown channel must fail")
	}

	// OAuth reconnect restores a working channel.
	if _, err := e.store.UpsertChannel(ctx, domain.Channel{
		Network: domain.NetworkX, DisplayName: "x", ExternalID: "x-secret", Timezone: "UTC",
	}, []byte("new-access"), []byte("new-refresh")); err != nil {
		t.Fatal(err)
	}
	if acc, _, _, _ := e.store.ChannelTokens(ctx, ch.ID); string(acc) != "new-access" {
		t.Fatalf("reconnect must store new tokens, got %q", acc)
	}
	if back, _ := e.GetChannel(ctx, ch.ID); back.Status != domain.ChannelConnected {
		t.Fatalf("reconnect status = %s", back.Status)
	}
}
