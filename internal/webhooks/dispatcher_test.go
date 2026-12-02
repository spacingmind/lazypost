package webhooks

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/ssrf"
)

func testBox(t *testing.T) *crypto.Box {
	t.Helper()
	box, err := crypto.NewBox(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatalf("NewBox: %v", err)
	}
	return box
}

func sealedSecret(t *testing.T, box *crypto.Box, secret string) []byte {
	t.Helper()
	enc, err := box.Seal([]byte(secret), "webhook")
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	return enc
}

func testEvent(at time.Time) domain.Event {
	return domain.Event{
		Type:   domain.EventPostPublished,
		PostID: 42,
		At:     at,
		Data:   map[string]any{"status": "published"},
	}
}

type recordedRequest struct {
	delivery  string
	event     string
	timestamp string
	signature string
	userAgent string
	content   string
	body      []byte
}

type requestLog struct {
	mu   sync.Mutex
	reqs []recordedRequest
}

func (l *requestLog) add(r recordedRequest) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reqs = append(l.reqs, r)
}

func (l *requestLog) all() []recordedRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]recordedRequest(nil), l.reqs...)
}

func TestWebhookDeliveryRetriesWithBackoff(t *testing.T) {
	box := testBox(t)
	secret := "whsec_retry"
	store := newFakeStore()

	var hits atomic.Int32
	log := &requestLog{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		log.add(recordedRequest{
			delivery:  r.Header.Get(HeaderDelivery),
			event:     r.Header.Get(HeaderEvent),
			timestamp: r.Header.Get(HeaderTimestamp),
			signature: r.Header.Get(HeaderSignature),
			userAgent: r.Header.Get("User-Agent"),
			content:   r.Header.Get("Content-Type"),
			body:      body,
		})
		if hits.Add(1) < 3 {
			http.Error(w, "try again", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	hookID := store.addWebhook(srv.URL, sealedSecret(t, box, secret), "*", true)

	now := time.Unix(1700000000, 0)
	clock := func() time.Time { return now }
	client := ssrf.NewClient(ssrf.Options{AllowPrivate: true, Timeout: 5 * time.Second})
	d := NewDispatcher(store, box, Options{Clock: clock, Client: client})

	ctx := context.Background()
	d.Emit(ctx, testEvent(now))
	if n, err := d.ProcessOnce(ctx); err != nil || n != 1 {
		t.Fatalf("ProcessOnce = %d, %v; want 1, nil", n, err)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}
	deliveries := store.all()
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(deliveries))
	}
	del := deliveries[0]
	if del.status != "pending" || del.Attempts != 1 {
		t.Fatalf("after first failure: status=%s attempts=%d", del.status, del.Attempts)
	}
	if want := now.Add(30 * time.Second); !del.next.Equal(want) {
		t.Fatalf("next attempt = %v, want %v", del.next, want)
	}

	// Not due yet.
	if n, _ := d.ProcessOnce(ctx); n != 0 {
		t.Fatalf("claimed %d deliveries before backoff elapsed", n)
	}
	now = now.Add(29 * time.Second)
	if n, _ := d.ProcessOnce(ctx); n != 0 {
		t.Fatalf("claimed %d deliveries one second early", n)
	}
	now = now.Add(1 * time.Second)
	if n, err := d.ProcessOnce(ctx); err != nil || n != 1 {
		t.Fatalf("second attempt = %d, %v", n, err)
	}
	if got := store.get(del.ID); got.Attempts != 2 || !got.next.Equal(now.Add(2*time.Minute)) {
		t.Fatalf("after second failure: attempts=%d next=%v", got.Attempts, got.next)
	}

	now = now.Add(2 * time.Minute)
	if n, err := d.ProcessOnce(ctx); err != nil || n != 1 {
		t.Fatalf("third attempt = %d, %v", n, err)
	}
	final := store.get(del.ID)
	if final.status != "delivered" || final.Attempts != 3 || final.lastStatus != http.StatusNoContent {
		t.Fatalf("final = status %s attempts %d code %d", final.status, final.Attempts, final.lastStatus)
	}
	if hits.Load() != 3 {
		t.Fatalf("hits = %d, want 3", hits.Load())
	}

	reqs := log.all()
	if len(reqs) != 3 {
		t.Fatalf("recorded %d requests, want 3", len(reqs))
	}
	first := reqs[0]
	if first.delivery != strconv.FormatInt(del.ID, 10) {
		t.Fatalf("delivery header = %q, want %d", first.delivery, del.ID)
	}
	if first.event != domain.EventPostPublished {
		t.Fatalf("event header = %q", first.event)
	}
	if first.userAgent != UserAgent || first.content != "application/json" {
		t.Fatalf("headers: ua=%q content-type=%q", first.userAgent, first.content)
	}
	ts, err := strconv.ParseInt(first.timestamp, 10, 64)
	if err != nil {
		t.Fatalf("timestamp header: %v", err)
	}
	if err := Verify([]byte(secret), first.timestamp, first.signature, first.body, time.Unix(ts, 0), 5*time.Minute); err != nil {
		t.Fatalf("delivery signature does not verify: %v", err)
	}
	var env payloadEnvelope
	if err := json.Unmarshal(first.body, &env); err != nil {
		t.Fatalf("body: %v", err)
	}
	if env.ID != del.ID || env.Event != domain.EventPostPublished {
		t.Fatalf("payload id=%d event=%q, want %d %q", env.ID, env.Event, del.ID, domain.EventPostPublished)
	}
	var data map[string]any
	if err := json.Unmarshal(env.Data, &data); err != nil {
		t.Fatalf("payload data: %v", err)
	}
	if data["post_id"] != float64(42) || data["status"] != "published" {
		t.Fatalf("payload data = %#v", data)
	}
	if env.CreatedAt == "" {
		t.Fatal("payload created_at is empty")
	}
	_ = hookID
}

func TestWebhookMaxAttemptsFails(t *testing.T) {
	box := testBox(t)
	store := newFakeStore()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	defer srv.Close()
	store.addWebhook(srv.URL, sealedSecret(t, box, "whsec_max"), "*", true)

	now := time.Unix(1700000000, 0)
	clock := func() time.Time { return now }
	client := ssrf.NewClient(ssrf.Options{AllowPrivate: true, Timeout: 5 * time.Second})
	d := NewDispatcher(store, box, Options{Clock: clock, Client: client})

	ctx := context.Background()
	d.Emit(ctx, testEvent(now))
	var id int64
	for i := 0; i < 6; i++ {
		n, err := d.ProcessOnce(ctx)
		if err != nil || n != 1 {
			t.Fatalf("attempt %d: n=%d err=%v", i+1, n, err)
		}
		if i < 5 {
			got := store.all()[0]
			if got.Attempts != i+1 {
				t.Fatalf("attempt %d: attempts = %d", i+1, got.Attempts)
			}
			want := now.Add(backoffFor(i + 1))
			if !got.next.Equal(want) {
				t.Fatalf("attempt %d: next = %v, want %v", i+1, got.next, want)
			}
			now = got.next
		}
		id = store.all()[0].ID
	}
	final := store.get(id)
	if final.status != "failed" || final.Attempts != 6 {
		t.Fatalf("final = status %s attempts %d, want failed 6", final.status, final.Attempts)
	}
	if hits.Load() != 6 {
		t.Fatalf("hits = %d, want 6", hits.Load())
	}
	if n, _ := d.ProcessOnce(ctx); n != 0 {
		t.Fatalf("failed delivery was claimed again (%d)", n)
	}
}

func TestWebhookEventFilter(t *testing.T) {
	box := testBox(t)
	store := newFakeStore()
	secret := sealedSecret(t, box, "whsec_filter")

	all := store.addWebhook("http://example.com/all", secret, "*", true)
	publishedOnly := store.addWebhook("http://example.com/published", secret, "post.published", true)
	createdAndFailed := store.addWebhook("http://example.com/subset", secret, "post.failed,post.created", true)
	inactive := store.addWebhook("http://example.com/inactive", secret, "*", false)

	d := NewDispatcher(store, box, Options{Client: ssrf.NewClient(ssrf.Options{AllowPrivate: true})})
	ctx := context.Background()
	d.Emit(ctx, domain.Event{Type: domain.EventPostCreated, PostID: 1, At: time.Unix(1700000000, 0)})

	if got := store.countForHook(all); got != 1 {
		t.Fatalf("wildcard deliveries = %d, want 1", got)
	}
	if got := store.countForHook(publishedOnly); got != 0 {
		t.Fatalf("published-only deliveries = %d, want 0", got)
	}
	if got := store.countForHook(createdAndFailed); got != 1 {
		t.Fatalf("subset deliveries = %d, want 1", got)
	}
	if got := store.countForHook(inactive); got != 0 {
		t.Fatalf("inactive deliveries = %d, want 0", got)
	}

	d.Emit(ctx, domain.Event{Type: domain.EventPostPublished, PostID: 2, At: time.Unix(1700000001, 0)})
	if got := store.countForHook(all); got != 2 {
		t.Fatalf("wildcard deliveries after publish = %d, want 2", got)
	}
	if got := store.countForHook(publishedOnly); got != 1 {
		t.Fatalf("published-only deliveries after publish = %d, want 1", got)
	}
	if got := store.countForHook(createdAndFailed); got != 1 {
		t.Fatalf("subset deliveries changed on publish = %d, want 1", got)
	}
}

func TestWebhookDeliveryBlockedByLoopbackTarget(t *testing.T) {
	box := testBox(t)
	store := newFakeStore()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store.addWebhook(srv.URL, sealedSecret(t, box, "whsec_loopback"), "*", true)

	// Default client: no AllowPrivate, so loopback is blocked.
	d := NewDispatcher(store, box, Options{Timeout: 3 * time.Second})
	ctx := context.Background()
	d.Emit(ctx, testEvent(time.Unix(1700000000, 0)))
	if n, err := d.ProcessOnce(ctx); err != nil || n != 1 {
		t.Fatalf("ProcessOnce = %d, %v", n, err)
	}
	del := store.all()[0]
	if del.status != "failed" {
		t.Fatalf("status = %s, want failed", del.status)
	}
	if del.Attempts != 1 {
		t.Fatalf("attempts = %d, want 1", del.Attempts)
	}
	if !strings.Contains(del.lastErr, "blocked") {
		t.Fatalf("last error = %q, want ssrf block message", del.lastErr)
	}
	if hits.Load() != 0 {
		t.Fatalf("blocked target was reached %d time(s)", hits.Load())
	}
}
