package webhooks

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/ssrf"
)

func openWebhookDB(t *testing.T) *sql.DB {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "webhooks.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := db.Migrate(context.Background(), d); err != nil {
		t.Fatalf("db.Migrate: %v", err)
	}
	return d
}

func insertWebhookRow(t *testing.T, d *sql.DB, url string, events string, active bool) int64 {
	t.Helper()
	activeInt := 0
	if active {
		activeInt = 1
	}
	res, err := d.Exec(`INSERT INTO webhooks (workspace_id, url, secret_enc, events, active)
		VALUES (1, ?, ?, ?, ?)`, url, []byte("sealed:"+url), events, activeInt)
	if err != nil {
		t.Fatalf("insert webhook: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatalf("last insert id: %v", err)
	}
	return id
}

func TestSQLStoreClaimLeasesAndFilters(t *testing.T) {
	d := openWebhookDB(t)
	store := NewSQLStore(d)
	ctx := context.Background()

	allID := insertWebhookRow(t, d, "https://example.com/all", "*", true)
	inactiveID := insertWebhookRow(t, d, "https://example.com/off", "*", false)
	publishedID := insertWebhookRow(t, d, "https://example.com/pub", "post.published", true)
	_ = inactiveID

	active, err := store.ListActiveWebhooksForEvent(ctx, "post.created")
	if err != nil {
		t.Fatalf("ListActive(post.created): %v", err)
	}
	if len(active) != 1 || active[0].ID != allID {
		t.Fatalf("post.created active = %+v, want only %d", active, allID)
	}
	active, err = store.ListActiveWebhooksForEvent(ctx, "post.published")
	if err != nil {
		t.Fatalf("ListActive(post.published): %v", err)
	}
	if len(active) != 2 || active[0].ID != allID || active[1].ID != publishedID {
		t.Fatalf("post.published active = %+v, want %d and %d", active, allID, publishedID)
	}

	now := time.Now()
	firstID, err := store.InsertDelivery(ctx, allID, "post.created", []byte(`{"id":0}`))
	if err != nil {
		t.Fatalf("InsertDelivery: %v", err)
	}
	secondID, err := store.InsertDelivery(ctx, publishedID, "post.published", []byte(`{"id":0}`))
	if err != nil {
		t.Fatalf("InsertDelivery: %v", err)
	}

	claimed, err := store.ClaimDueDeliveries(ctx, now, 10)
	if err != nil {
		t.Fatalf("ClaimDueDeliveries: %v", err)
	}
	if len(claimed) != 2 {
		t.Fatalf("claimed %d deliveries, want 2", len(claimed))
	}
	if claimed[0].ID != firstID || claimed[1].ID != secondID {
		t.Fatalf("claimed ids = %d,%d want %d,%d", claimed[0].ID, claimed[1].ID, firstID, secondID)
	}
	if claimed[0].URL != "https://example.com/all" || string(claimed[0].SecretEnc) != "sealed:https://example.com/all" {
		t.Fatalf("claim did not join webhook target: %+v", claimed[0])
	}
	if claimed[0].Event != "post.created" {
		t.Fatalf("event = %q", claimed[0].Event)
	}

	// Leased: a second worker cannot claim the same rows.
	if again, err := store.ClaimDueDeliveries(ctx, now, 10); err != nil || len(again) != 0 {
		t.Fatalf("second claim = %d, %v; want 0, nil", len(again), err)
	}
	// After the two minute lease they are due again.
	leased, err := store.ClaimDueDeliveries(ctx, now.Add(3*time.Minute), 10)
	if err != nil {
		t.Fatalf("claim after lease: %v", err)
	}
	if len(leased) != 2 {
		t.Fatalf("claim after lease = %d, want 2", len(leased))
	}

	deliveredAt := now.Add(3*time.Minute + time.Second)
	if err := store.MarkDelivered(ctx, secondID, http.StatusNoContent, deliveredAt); err != nil {
		t.Fatalf("MarkDelivered: %v", err)
	}

	retryAt := now.Add(10 * time.Minute)
	if err := store.MarkRetry(ctx, firstID, 1, retryAt, http.StatusInternalServerError, "boom"); err != nil {
		t.Fatalf("MarkRetry: %v", err)
	}
	retried, err := store.ClaimDueDeliveries(ctx, retryAt, 10)
	if err != nil {
		t.Fatalf("claim retried: %v", err)
	}
	if len(retried) != 1 || retried[0].ID != firstID || retried[0].Attempts != 1 {
		t.Fatalf("retried claim = %+v", retried)
	}

	if err := store.MarkFailed(ctx, firstID, 6, http.StatusBadGateway, "gave up"); err != nil {
		t.Fatalf("MarkFailed: %v", err)
	}

	var status string
	var attempts, code int
	var lastErr string
	var delivered sql.NullInt64
	if err := d.QueryRow(`SELECT status, attempts, last_status_code, last_error, delivered_at
		FROM webhook_deliveries WHERE id = ?`, secondID).Scan(&status, &attempts, &code, &lastErr, &delivered); err != nil {
		t.Fatalf("query delivered: %v", err)
	}
	if status != "delivered" || attempts != 1 || code != http.StatusNoContent || !delivered.Valid {
		t.Fatalf("delivered row = %s attempts=%d code=%d delivered=%v", status, attempts, code, delivered)
	}
	if err := d.QueryRow(`SELECT status, attempts, last_status_code, last_error
		FROM webhook_deliveries WHERE id = ?`, firstID).Scan(&status, &attempts, &code, &lastErr); err != nil {
		t.Fatalf("query failed: %v", err)
	}
	if status != "failed" || attempts != 6 || code != http.StatusBadGateway || lastErr != "gave up" {
		t.Fatalf("failed row = %s attempts=%d code=%d err=%q", status, attempts, code, lastErr)
	}
}

func TestWebhookWorkersDoNotDoubleDeliver(t *testing.T) {
	d := openWebhookDB(t)
	store := NewSQLStore(d)
	box := testBox(t)
	ctx := context.Background()

	hookID := insertWebhookRow(t, d, "https://example.com/hook", "*", true)
	const total = 40
	for i := 0; i < total; i++ {
		payload, err := encodePayload(0, "post.published", time.Unix(1700000000, 0), map[string]any{"post_id": i})
		if err != nil {
			t.Fatalf("encode payload: %v", err)
		}
		if _, err := store.InsertDelivery(ctx, hookID, "post.published", payload); err != nil {
			t.Fatalf("InsertDelivery: %v", err)
		}
	}

	var mu sync.Mutex
	counts := map[string]int{}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		id := r.Header.Get(HeaderDelivery)
		mu.Lock()
		counts[id]++
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	if _, err := d.Exec(`UPDATE webhooks SET url = ?, secret_enc = ? WHERE id = ?`,
		srv.URL, sealedSecret(t, box, "whsec_workers"), hookID); err != nil {
		t.Fatalf("update webhook: %v", err)
	}

	client := ssrf.NewClient(ssrf.Options{AllowPrivate: true, Timeout: 5 * time.Second})
	opts := Options{Client: client, Timeout: 5 * time.Second, ClaimLimit: 7}
	workers := []*Dispatcher{
		NewDispatcher(store, box, opts),
		NewDispatcher(store, box, opts),
	}

	var wg sync.WaitGroup
	errs := make(chan error, len(workers))
	for _, w := range workers {
		wg.Add(1)
		go func(w *Dispatcher) {
			defer wg.Done()
			for {
				n, err := w.ProcessOnce(ctx)
				if err != nil {
					errs <- err
					return
				}
				if n == 0 {
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("worker: %v", err)
	}

	if hits.Load() != total {
		t.Fatalf("server hits = %d, want %d", hits.Load(), total)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(counts) != total {
		t.Fatalf("distinct delivery ids = %d, want %d", len(counts), total)
	}
	for id, n := range counts {
		if n != 1 {
			t.Fatalf("delivery %s sent %d times", id, n)
		}
	}

	var delivered int
	if err := d.QueryRow(`SELECT COUNT(*) FROM webhook_deliveries WHERE status = 'delivered' AND attempts = 1`).Scan(&delivered); err != nil {
		t.Fatalf("count delivered: %v", err)
	}
	if delivered != total {
		t.Fatalf("delivered rows = %d, want %d", delivered, total)
	}
}
