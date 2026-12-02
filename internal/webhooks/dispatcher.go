package webhooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/ssrf"
)

const (
	defaultInterval    = 5 * time.Second
	defaultTimeout     = 10 * time.Second
	defaultMaxAttempts = 6
	defaultClaimLimit  = 25
)

// backoffSchedule is the delay after the first, second, ... failed attempt.
// Six attempts total: the initial send plus five retries.
var backoffSchedule = []time.Duration{
	30 * time.Second,
	2 * time.Minute,
	10 * time.Minute,
	1 * time.Hour,
	6 * time.Hour,
}

// Options configures a Dispatcher.
type Options struct {
	// Interval is how often Run polls for due deliveries. Default 5s.
	Interval time.Duration
	// Timeout bounds one HTTP delivery. Default 10s.
	Timeout time.Duration
	// MaxAttempts is the total number of sends before a delivery fails.
	// Default 6.
	MaxAttempts int
	// ClaimLimit is the batch size per claim. Default 25.
	ClaimLimit int
	// Clock is injected for tests. Default time.Now.
	Clock func() time.Time
	// Client is the HTTP client used to deliver. Default is an SSRF-safe
	// client with the configured timeout.
	Client *http.Client
}

// Dispatcher fans domain events out to webhook deliveries and sends them.
// It implements core.EventSink.
type Dispatcher struct {
	store       Store
	box         *crypto.Box
	client      *http.Client
	interval    time.Duration
	maxAttempts int
	claimLimit  int
	now         func() time.Time
	signal      chan struct{}
}

// Worker is the background delivery loop; a Dispatcher is its worker. Run
// polls until the context is canceled.
type Worker = Dispatcher

var _ core.EventSink = (*Dispatcher)(nil)

// NewDispatcher builds a dispatcher. box must be the same box the service used
// to seal webhook secrets with associated data "webhook".
func NewDispatcher(store Store, box *crypto.Box, opts Options) *Dispatcher {
	if opts.Interval <= 0 {
		opts.Interval = defaultInterval
	}
	if opts.Timeout <= 0 {
		opts.Timeout = defaultTimeout
	}
	if opts.MaxAttempts <= 0 {
		opts.MaxAttempts = defaultMaxAttempts
	}
	if opts.ClaimLimit <= 0 {
		opts.ClaimLimit = defaultClaimLimit
	}
	if opts.Clock == nil {
		opts.Clock = time.Now
	}
	if opts.Client == nil {
		opts.Client = ssrf.NewClient(ssrf.Options{Timeout: opts.Timeout})
	}
	return &Dispatcher{
		store:       store,
		box:         box,
		client:      opts.Client,
		interval:    opts.Interval,
		maxAttempts: opts.MaxAttempts,
		claimLimit:  opts.ClaimLimit,
		now:         opts.Clock,
		signal:      make(chan struct{}, 1),
	}
}

// Emit inserts a pending delivery per matching active webhook. It does only
// local database work and then nudges Run through a buffered channel; it never
// waits for a remote receiver, and a full signal channel is dropped because
// Run will poll again.
func (d *Dispatcher) Emit(ctx context.Context, ev domain.Event) {
	hooks, err := d.store.ListActiveWebhooksForEvent(ctx, ev.Type)
	if err != nil || len(hooks) == 0 {
		return
	}
	at := ev.At
	if at.IsZero() {
		at = d.now()
	}
	payload, err := encodePayload(0, ev.Type, at, eventData(ev))
	if err != nil {
		return
	}
	inserted := false
	for _, h := range hooks {
		if _, err := d.store.InsertDelivery(ctx, h.ID, ev.Type, payload); err != nil {
			continue
		}
		inserted = true
	}
	if !inserted {
		return
	}
	select {
	case d.signal <- struct{}{}:
	default: // a wake-up is already queued
	}
}

// Run polls for due deliveries until ctx is canceled, waking early when Emit
// signals new work.
func (d *Dispatcher) Run(ctx context.Context) {
	ticker := time.NewTicker(d.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-d.signal:
		}
		d.drain(ctx)
	}
}

func (d *Dispatcher) drain(ctx context.Context) {
	for ctx.Err() == nil {
		n, err := d.ProcessOnce(ctx)
		if err != nil || n == 0 {
			return
		}
	}
}

// ProcessOnce claims and delivers one batch. It is exported so tests and
// operators can drive the worker deterministically; Run calls it in a loop.
func (d *Dispatcher) ProcessOnce(ctx context.Context) (int, error) {
	due, err := d.store.ClaimDueDeliveries(ctx, d.now(), d.claimLimit)
	if err != nil {
		return 0, err
	}
	for _, del := range due {
		if ctx.Err() != nil {
			break
		}
		d.deliver(ctx, del)
	}
	return len(due), nil
}

func (d *Dispatcher) deliver(ctx context.Context, del Delivery) {
	secret, err := d.box.Open(del.SecretEnc, "webhook")
	if err != nil {
		_ = d.store.MarkFailed(ctx, del.ID, del.Attempts+1, 0, "decrypt webhook secret: "+err.Error())
		return
	}
	body, err := withDeliveryID(del.Payload, del.ID)
	if err != nil {
		_ = d.store.MarkFailed(ctx, del.ID, del.Attempts+1, 0, "encode payload: "+err.Error())
		return
	}
	timestamp := d.now().Unix()
	signature := Sign(secret, timestamp, body)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, del.URL, bytes.NewReader(body))
	if err != nil {
		_ = d.store.MarkFailed(ctx, del.ID, del.Attempts+1, 0, "build request: "+err.Error())
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", UserAgent)
	req.Header.Set(HeaderEvent, del.Event)
	req.Header.Set(HeaderDelivery, strconv.FormatInt(del.ID, 10))
	req.Header.Set(HeaderTimestamp, strconv.FormatInt(timestamp, 10))
	req.Header.Set(HeaderSignature, signature)

	resp, err := d.client.Do(req)
	if err != nil {
		if errors.Is(err, ssrf.ErrBlocked) {
			// The target is unsafe; retrying cannot fix it.
			_ = d.store.MarkFailed(ctx, del.ID, del.Attempts+1, 0, "blocked by ssrf guard: "+err.Error())
			return
		}
		d.retry(ctx, del, 0, err.Error())
		return
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		_ = d.store.MarkDelivered(ctx, del.ID, resp.StatusCode, d.now())
		return
	}
	d.retry(ctx, del, resp.StatusCode, fmt.Sprintf("unexpected status %d", resp.StatusCode))
}

// retry records a failed attempt and either schedules the next one or gives
// up. A non-2xx response always retries until MaxAttempts, including 4xx
// (receivers fix things), except the SSRF-block case handled by the caller.
func (d *Dispatcher) retry(ctx context.Context, del Delivery, statusCode int, errMsg string) {
	attempts := del.Attempts + 1
	if attempts >= d.maxAttempts {
		_ = d.store.MarkFailed(ctx, del.ID, attempts, statusCode, errMsg)
		return
	}
	next := d.now().Add(backoffFor(attempts))
	_ = d.store.MarkRetry(ctx, del.ID, attempts, next, statusCode, errMsg)
}

// backoffFor returns the delay after the given failed attempt number (1-based).
func backoffFor(attempts int) time.Duration {
	if attempts <= 0 {
		attempts = 1
	}
	if attempts > len(backoffSchedule) {
		attempts = len(backoffSchedule)
	}
	return backoffSchedule[attempts-1]
}
