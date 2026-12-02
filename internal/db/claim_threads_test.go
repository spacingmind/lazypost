package db

import (
	"context"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// staleThreadsTarget creates a threads target stuck in 'publishing' with an
// expired lease, carrying state when state is non-empty.
func staleThreadsTarget(t *testing.T, ctx context.Context, s *Store, state string) (postID, targetID int64) {
	t.Helper()
	ch, err := s.UpsertChannel(ctx, domain.Channel{
		Network: domain.NetworkThreads, DisplayName: "Test Threads", ExternalID: "th-1",
		Timezone: "UTC", MetaJSON: "{}",
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := domain.Post{Status: domain.PostScheduled, BaseText: "hello"}
	if err := s.InsertPost(ctx, &p); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertTargets(ctx, p.ID, []domain.Target{{
		PostID: p.ID, ChannelID: ch.ID, Status: domain.TargetPublishing,
	}}); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.queryRow(ctx, `SELECT id FROM post_targets WHERE post_id = ? AND channel_id = ?`, p.ID, ch.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.exec(ctx, `UPDATE post_targets SET claimed_by = 'worker-1', claimed_at = ?, attempts = 1, publish_state = ? WHERE id = ?`,
		unix(time.Now().Add(-time.Hour)), state, id); err != nil {
		t.Fatal(err)
	}
	return p.ID, id
}

func targetStatus(t *testing.T, ctx context.Context, s *Store, id int64) domain.TargetStatus {
	t.Helper()
	var st string
	if err := s.queryRow(ctx, `SELECT status FROM post_targets WHERE id = ?`, id).Scan(&st); err != nil {
		t.Fatal(err)
	}
	return domain.TargetStatus(st)
}

func TestRecoverStaleThreadsTargetResumesWithState(t *testing.T) {
	s, ctx := newStore(t)
	_, id := staleThreadsTarget(t, ctx, s, `{"container":"cont-1"}`)

	out, err := s.RecoverStaleTargets(ctx, time.Now(), 5*time.Minute, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 {
		t.Fatalf("recovered %d targets, want 1", len(out))
	}
	if out[0].TargetID != id || out[0].Failed {
		t.Fatalf("recovery = %+v, want target %d resumed", out[0], id)
	}
	if got := targetStatus(t, ctx, s, id); got != domain.TargetScheduled {
		t.Fatalf("status = %s, want scheduled", got)
	}
}

func TestRecoverStaleThreadsTargetWithoutStateFails(t *testing.T) {
	s, ctx := newStore(t)
	_, id := staleThreadsTarget(t, ctx, s, "")

	out, err := s.RecoverStaleTargets(ctx, time.Now(), 5*time.Minute, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 {
		t.Fatalf("recovered %d targets, want 1", len(out))
	}
	if out[0].TargetID != id || !out[0].Failed {
		t.Fatalf("recovery = %+v, want target %d failed", out[0], id)
	}
	if got := targetStatus(t, ctx, s, id); got != domain.TargetFailed {
		t.Fatalf("status = %s, want failed", got)
	}
}
