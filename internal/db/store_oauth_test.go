package db

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

func TestOAuthStateInsertConsumeSingleUse(t *testing.T) {
	st, ctx := newStore(t)
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	verifier := []byte("encrypted-verifier-blob")
	if err := st.InsertOAuthState(ctx, "state-1", "x", verifier, now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := st.ConsumeOAuthState(ctx, "state-1", now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "state-1" || got.Network != "x" || string(got.VerifierEnc) != string(verifier) {
		t.Fatalf("unexpected state row: %+v", got)
	}
	if want := now.Add(10 * time.Minute); !got.ExpiresAt.Equal(want) {
		t.Errorf("expires = %v, want %v", got.ExpiresAt, want)
	}
	if _, err := st.ConsumeOAuthState(ctx, "state-1", now.Add(time.Minute)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("replayed state: %v", err)
	}
	if _, err := st.ConsumeOAuthState(ctx, "unknown", now); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown state: %v", err)
	}
}

func TestOAuthStateExpiryAndPurge(t *testing.T) {
	st, ctx := newStore(t)
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if err := st.InsertOAuthState(ctx, "expired", "x", nil, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertOAuthState(ctx, "live", "facebook_page", nil, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ConsumeOAuthState(ctx, "expired", now.Add(time.Minute)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expired state was consumed: %v", err)
	}
	if err := st.PurgeExpiredOAuthStates(ctx, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := st.ConsumeOAuthState(ctx, "live", now)
	if err != nil || got.Network != "facebook_page" || got.VerifierEnc != nil {
		t.Fatalf("live state after purge: %+v %v", got, err)
	}
}

func TestOAuthStateConcurrentConsumeHasOneWinner(t *testing.T) {
	st, ctx := newStore(t)
	now := time.Now()
	if err := st.InsertOAuthState(ctx, "race", "x", nil, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	var winners atomic.Int64
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := st.ConsumeOAuthState(ctx, "race", now); err == nil {
				winners.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatalf("consumers that won: %d, want 1", got)
	}
}
