// Package scheduler is the publishing engine: it claims due post targets
// atomically, publishes them through the network clients, and records the
// result (published, retry with backoff, or failed).
//
// Guarantees:
//   - a target is claimed with one atomic UPDATE, so two workers (goroutines
//     or processes sharing the database) never publish the same target;
//   - a target that already has an external id is never claimed again;
//   - transient errors retry with exponential backoff up to MaxAttempts,
//     permanent errors fail fast, revoked credentials mark the channel
//     needs_reauth;
//   - a worker that dies mid-publish is detected by lease expiry: resumable
//     targets continue, others fail loudly instead of risking a double post.
package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

// Options configures a Scheduler. Zero values get the documented defaults.
type Options struct {
	Interval    time.Duration // poll interval, default 5s
	Workers     int           // max concurrent publishes, default 2
	MaxAttempts int           // attempts before a retryable error fails the target, default 5
	LeaseTTL    time.Duration // claim age after which a publishing target is considered abandoned, default 10m
	PublishTime time.Duration // upper bound for one publish call, default 3m (< LeaseTTL)
	RefreshSkew time.Duration // refresh tokens that expire within this window, default 5m
	WorkerID    string        // identifies this scheduler in claims; default host-pid-random

	MediaDir           string // LAZYPOST_MEDIA_DIR, joined with media paths
	PublicMediaBaseURL string // LAZYPOST_PUBLIC_MEDIA_BASE_URL, no trailing slash

	Now    func() time.Time // injected in tests
	Jitter func() float64   // returns a value in [-1, 1]; scales backoff by +/-20%
	Logger *slog.Logger
}

func (o *Options) defaults() {
	if o.Interval <= 0 {
		o.Interval = 5 * time.Second
	}
	if o.Workers <= 0 {
		o.Workers = 2
	}
	if o.MaxAttempts <= 0 {
		o.MaxAttempts = 5
	}
	if o.LeaseTTL <= 0 {
		o.LeaseTTL = 10 * time.Minute
	}
	if o.PublishTime <= 0 {
		o.PublishTime = 3 * time.Minute
	}
	if o.RefreshSkew <= 0 {
		o.RefreshSkew = 5 * time.Minute
	}
	if o.WorkerID == "" {
		host, _ := os.Hostname()
		o.WorkerID = fmt.Sprintf("%s-%d-%04x", host, os.Getpid(), rand.IntN(1<<16)) //nolint:gosec // identifier, not a secret
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Jitter == nil {
		o.Jitter = func() float64 { return rand.Float64()*2 - 1 } //nolint:gosec // backoff jitter, not security sensitive
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
}

// Scheduler publishes due targets. Build it with New and call Run, or call
// Tick directly (tests, one-shot use).
type Scheduler struct {
	store *db.Store
	box   *crypto.Box
	reg   networks.Registry
	sink  core.EventSink
	opts  Options

	sem chan struct{}
	wg  sync.WaitGroup

	// refreshLocks serializes token refreshes per channel: X rotates refresh
	// tokens, so two workers refreshing the same channel at once would make
	// the second one fail with invalid_grant.
	refreshLocks sync.Map // channel id -> *sync.Mutex

	lastPrune       time.Time
	lastRefreshScan time.Time
	refreshScanning atomic.Bool
}

// New builds a scheduler. sink may be nil.
func New(store *db.Store, box *crypto.Box, reg networks.Registry, sink core.EventSink, opts Options) *Scheduler {
	opts.defaults()
	if sink == nil {
		sink = core.NopSink{}
	}
	return &Scheduler{store: store, box: box, reg: reg, sink: sink, opts: opts, sem: make(chan struct{}, opts.Workers)}
}

// Backoff is the delay before retry number attempt (1-based) without jitter:
// 30s, 1m, 2m, 4m, ... capped at one hour.
func Backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	d := 30 * time.Second
	for i := 1; i < attempt && d < time.Hour; i++ {
		d *= 2
	}
	if d > time.Hour {
		d = time.Hour
	}
	return d
}

// Run polls until ctx is canceled, then waits for in-flight publishes to
// finish (bounded by PublishTime) so results are never lost.
func (s *Scheduler) Run(ctx context.Context) error {
	t := time.NewTicker(s.opts.Interval)
	defer t.Stop()
	for {
		if _, err := s.dispatch(ctx); err != nil && ctx.Err() == nil {
			s.opts.Logger.Error("scheduler tick failed", "error", err)
		}
		select {
		case <-ctx.Done():
			s.wg.Wait()
			return nil
		case <-t.C:
		}
	}
}

// Tick runs one scheduling pass: recover abandoned claims, claim due targets
// and publish them, returning when this scheduler has no work in flight. It
// returns the number of targets claimed.
func (s *Scheduler) Tick(ctx context.Context) (int, error) {
	n, err := s.dispatch(ctx)
	s.wg.Wait()
	return n, err
}

func (s *Scheduler) dispatch(ctx context.Context) (int, error) {
	now := s.opts.Now().UTC()
	dbctx := context.WithoutCancel(ctx)

	stale, err := s.store.RecoverStaleTargets(dbctx, now, s.opts.LeaseTTL, s.opts.MaxAttempts)
	if err != nil {
		return 0, fmt.Errorf("recover stale targets: %w", err)
	}
	for _, st := range stale {
		s.opts.Logger.Warn("recovered abandoned target", "target_id", st.TargetID, "failed", st.Failed)
		s.audit(dbctx, "publish.recovered", st.TargetID, fmt.Sprintf("failed=%v", st.Failed))
		if st.Failed {
			s.emit(dbctx, domain.EventPostFailed, st.PostID, map[string]any{"target_id": st.TargetID, "error": "interrupted while publishing"})
		}
	}
	if now.Sub(s.lastPrune) > time.Hour {
		s.lastPrune = now
		if _, err := s.store.PruneAuditEvents(dbctx, now.AddDate(0, 0, -90)); err != nil {
			s.opts.Logger.Warn("audit prune failed", "error", err)
		}
	}

	if now.Sub(s.lastRefreshScan) > refreshScanEvery && s.refreshScanning.CompareAndSwap(false, true) {
		s.lastRefreshScan = now
		s.wg.Add(1)
		go func() {
			defer func() { s.refreshScanning.Store(false); s.wg.Done() }()
			s.refreshExpiring(dbctx, now)
		}()
	}

	free := cap(s.sem) - len(s.sem)
	if free <= 0 || ctx.Err() != nil {
		return 0, nil
	}
	claimed, err := s.store.ClaimDueTargets(dbctx, now, s.opts.WorkerID, free)
	if err != nil {
		return 0, fmt.Errorf("claim due targets: %w", err)
	}
	for _, c := range claimed {
		s.sem <- struct{}{}
		s.wg.Add(1)
		go func(c db.ClaimedTarget) {
			defer func() { <-s.sem; s.wg.Done() }()
			s.process(ctx, c)
		}(c)
	}
	return len(claimed), nil
}

// process publishes one claimed target and records the outcome. The publish
// call is detached from ctx cancellation (bounded by PublishTime) so that a
// shutdown never abandons a request halfway and loses the result.
func (s *Scheduler) process(ctx context.Context, c db.ClaimedTarget) {
	base := context.WithoutCancel(ctx)
	pubCtx, cancel := context.WithTimeout(base, s.opts.PublishTime)
	defer cancel()

	ch, res, perr := s.attempt(pubCtx, c)
	s.record(base, c, ch, res, perr)
}

// attempt loads everything needed and calls the network client. It never
// panics: a panicking client is reported as a transient error.
func (s *Scheduler) attempt(ctx context.Context, c db.ClaimedTarget) (ch domain.Channel, res networks.PublishResult, perr *networks.Error) {
	defer func() {
		if r := recover(); r != nil {
			s.opts.Logger.Error("publisher panicked", "target_id", c.TargetID, "panic", fmt.Sprint(r))
			perr = &networks.Error{Kind: networks.KindTransient, Msg: "publisher crashed unexpectedly"}
		}
	}()

	var (
		post domain.Post
		err  error
	)
	if ch, err = s.store.GetChannel(ctx, c.ChannelID); err != nil {
		return ch, res, readError("channel", err)
	}
	if post, err = s.store.PostByID(ctx, c.PostID); err != nil {
		return ch, res, readError("post", err)
	}
	if ch.Status != domain.ChannelConnected {
		return ch, res, &networks.Error{
			Kind: networks.KindPermanent,
			Msg:  fmt.Sprintf("channel is %s; reconnect it and retry", ch.Status),
		}
	}
	pub, err := s.reg.Publisher(ch.Network)
	if err != nil {
		return ch, res, &networks.Error{Kind: networks.KindPermanent, Msg: err.Error()}
	}
	tokens, nerr := s.loadTokens(ctx, ch)
	if nerr != nil {
		return ch, res, nerr
	}

	refreshed := false
	if tokens, refreshed, nerr = s.refreshIfNeeded(ctx, pub, ch, tokens); nerr != nil {
		return ch, res, nerr
	}

	req := networks.PublishRequest{
		Channel: ch,
		Tokens:  tokens,
		Text:    textFor(post, c),
		Media:   s.mediaItems(post),
		State:   stateBytes(c.PublishState),
		// reply_control comes from the post's stored target; it is ignored by
		// every network but Threads.
		ReplyControl: replyControlFor(post, c.TargetID),
	}
	res, err = pub.Publish(ctx, req)
	if err == nil {
		return ch, res, nil
	}
	pe := networks.AsError(err)
	// A 401 with an access token we did not just refresh may only mean the
	// access token expired early: try one refresh and one more publish
	// before giving up on the channel.
	if pe.Kind == networks.KindAuthRevoked && !refreshed {
		if rf, ok := pub.(networks.TokenRefresher); ok && tokens.Refresh != "" {
			nt, nerr := s.refresh(ctx, rf, ch, tokens)
			if nerr != nil {
				return ch, res, nerr
			}
			req.Tokens = nt
			if pe.State != nil {
				req.State = pe.State
			}
			res, err = pub.Publish(ctx, req)
			if err == nil {
				return ch, res, nil
			}
			pe = networks.AsError(err)
		}
	}
	return ch, networks.PublishResult{}, pe
}

// readError classifies a failed database read: a missing row is permanent, any
// other error (busy database, timeout) is transient and retried.
func readError(what string, err error) *networks.Error {
	if errors.Is(err, domain.ErrNotFound) {
		return &networks.Error{Kind: networks.KindPermanent, Msg: what + " no longer exists", Err: err}
	}
	return &networks.Error{Kind: networks.KindTransient, Msg: "temporary database error while loading the " + what, Err: err}
}

func (s *Scheduler) loadTokens(ctx context.Context, ch domain.Channel) (networks.Tokens, *networks.Error) {
	accessEnc, refreshEnc, exp, err := s.store.ChannelTokens(ctx, ch.ID)
	if err != nil {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindTransient, Msg: "cannot read channel credentials", Err: err}
	}
	access, err := s.box.OpenString(accessEnc, "channel-token")
	if err != nil {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindPermanent, Msg: "channel credentials cannot be decrypted (wrong LAZYPOST_MASTER_KEY?); reconnect the channel", Err: err}
	}
	refresh, err := s.box.OpenString(refreshEnc, "channel-refresh")
	if err != nil {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindPermanent, Msg: "channel credentials cannot be decrypted (wrong LAZYPOST_MASTER_KEY?); reconnect the channel", Err: err}
	}
	return networks.Tokens{Access: access, Refresh: refresh, ExpiresAt: exp}, nil
}

// refreshIfNeeded refreshes tokens that are expired or about to expire when
// the publisher supports it.
func (s *Scheduler) refreshIfNeeded(ctx context.Context, pub networks.Publisher, ch domain.Channel, t networks.Tokens) (networks.Tokens, bool, *networks.Error) {
	rf, ok := pub.(networks.TokenRefresher)
	if !ok || t.Refresh == "" || t.ExpiresAt == nil || s.opts.Now().Add(s.opts.RefreshSkew).Before(*t.ExpiresAt) {
		return t, false, nil
	}
	nt, nerr := s.refresh(ctx, rf, ch, t)
	if nerr != nil {
		return t, false, nerr
	}
	return nt, true, nil
}

// refreshScanEvery is how often the scheduler looks for long-lived tokens
// that are close to expiry.
const refreshScanEvery = time.Hour

// refreshExpiring refreshes the tokens of connected channels whose network
// asks for proactive refresh (Threads) and that expire within its window. A
// refused refresh marks the channel needs_reauth; a transient failure is just
// retried at the next scan.
func (s *Scheduler) refreshExpiring(ctx context.Context, now time.Time) {
	channels, err := s.store.ListChannels(ctx)
	if err != nil {
		s.opts.Logger.Warn("token refresh scan: cannot list channels", "error", err)
		return
	}
	for _, ch := range channels {
		if ch.Status != domain.ChannelConnected {
			continue
		}
		pub, err := s.reg.Publisher(ch.Network)
		if err != nil {
			continue
		}
		pr, ok := pub.(networks.ProactiveRefresher)
		if !ok {
			continue
		}
		tokens, nerr := s.loadTokens(ctx, ch)
		if nerr != nil || tokens.Access == "" || tokens.ExpiresAt == nil || now.Add(pr.RefreshWindow()).Before(*tokens.ExpiresAt) {
			continue
		}
		rctx, cancel := context.WithTimeout(ctx, s.opts.PublishTime)
		_, nerr = s.refresh(rctx, pr, ch, tokens)
		cancel()
		if nerr == nil {
			continue
		}
		s.opts.Logger.Warn("background token refresh failed", "channel_id", ch.ID, "network", string(ch.Network), "kind", nerr.Kind.String())
		if nerr.Kind == networks.KindAuthRevoked {
			if err := s.store.SetChannelStatus(ctx, ch.ID, domain.ChannelNeedsReauth); err != nil {
				s.opts.Logger.Error("cannot mark channel needs_reauth", "channel_id", ch.ID, "error", err)
			}
			s.audit(ctx, "token.refresh_failed", ch.ID, string(ch.Network))
		}
	}
}

func (s *Scheduler) refresh(ctx context.Context, rf networks.TokenRefresher, ch domain.Channel, old networks.Tokens) (networks.Tokens, *networks.Error) {
	lock, _ := s.refreshLocks.LoadOrStore(ch.ID, &sync.Mutex{})
	mu := lock.(*sync.Mutex) //nolint:errcheck,forcetypeassert // only *sync.Mutex values are ever stored
	mu.Lock()
	defer mu.Unlock()
	// Another worker may have refreshed while we waited for the lock: use its
	// tokens instead of spending (and invalidating) the rotated refresh token.
	if cur, nerr := s.loadTokens(ctx, ch); nerr == nil && cur.Access != "" && cur.Access != old.Access {
		return cur, nil
	}
	nt, err := rf.RefreshTokens(ctx, old)
	if err != nil {
		return old, networks.AsError(err)
	}
	if nt.Refresh == "" {
		nt.Refresh = old.Refresh
	}
	accessEnc, err := s.box.SealString(nt.Access, "channel-token")
	if err == nil {
		var refreshEnc []byte
		if refreshEnc, err = s.box.SealString(nt.Refresh, "channel-refresh"); err == nil {
			err = s.store.SaveChannelTokens(ctx, ch.ID, accessEnc, refreshEnc, nt.ExpiresAt)
		}
	}
	if err != nil {
		// The new tokens could not be stored: X rotates refresh tokens, so
		// continuing would lose them. Retry later rather than publish.
		return old, &networks.Error{Kind: networks.KindTransient, Msg: "refreshed credentials could not be stored", Err: err}
	}
	s.audit(ctx, "token.refreshed", ch.ID, string(ch.Network))
	return nt, nil
}

func textFor(post domain.Post, c db.ClaimedTarget) string {
	if c.TextOverride != nil {
		return *c.TextOverride
	}
	return post.BaseText
}

// replyControlFor returns the stored reply_control of the claimed target.
func replyControlFor(post domain.Post, targetID int64) string {
	for _, t := range post.Targets {
		if t.ID == targetID {
			return t.ReplyControl
		}
	}
	return ""
}

func (s *Scheduler) mediaItems(post domain.Post) []networks.MediaItem {
	items := make([]networks.MediaItem, 0, len(post.Media))
	for _, m := range post.Media {
		it := networks.MediaItem{
			LocalPath: filepath.Join(s.opts.MediaDir, filepath.FromSlash(m.Path)),
			Mime:      m.Mime, Size: m.Size, Width: m.Width, Height: m.Height,
		}
		if s.opts.PublicMediaBaseURL != "" {
			it.PublicURL = s.opts.PublicMediaBaseURL + "/" + strings.TrimLeft(path.Clean("/"+m.Path), "/")
		}
		items = append(items, it)
	}
	return items
}

func stateBytes(s string) []byte {
	if s == "" {
		return nil
	}
	return []byte(s)
}

// record stores the outcome of one attempt and emits events.
func (s *Scheduler) record(ctx context.Context, c db.ClaimedTarget, ch domain.Channel, res networks.PublishResult, perr *networks.Error) {
	now := s.opts.Now().UTC()
	data := map[string]any{"target_id": c.TargetID, "channel_id": c.ChannelID, "network": string(ch.Network)}

	if perr == nil {
		postID, status, err := s.store.CompleteTarget(ctx, c.TargetID, res.ExternalID, res.URL, now)
		if err != nil {
			// The network call succeeded but we could not record it: this is
			// the one case that needs a human, so shout.
			s.opts.Logger.Error("PUBLISHED BUT NOT RECORDED", "target_id", c.TargetID, "external_id", res.ExternalID, "error", err)
			return
		}
		s.audit(ctx, "publish.ok", c.TargetID, res.ExternalID)
		data["external_id"] = res.ExternalID
		data["url"] = res.URL
		data["status"] = string(status)
		if status == domain.PostPublished {
			s.emit(ctx, domain.EventPostPublished, postID, data)
		}
		return
	}

	state := string(perr.State)
	data["error"] = perr.Msg
	if perr.Kind == networks.KindAuthRevoked {
		if err := s.store.SetChannelStatus(ctx, ch.ID, domain.ChannelNeedsReauth); err != nil {
			s.opts.Logger.Error("cannot mark channel needs_reauth", "channel_id", ch.ID, "error", err)
		}
	}
	retry := perr.Retryable() && c.Attempts < s.opts.MaxAttempts
	if retry {
		delay := s.backoff(c.Attempts)
		if perr.RetryAfter > delay {
			delay = perr.RetryAfter
		}
		if delay > 24*time.Hour {
			delay = 24 * time.Hour
		}
		next := now.Add(delay)
		if _, _, err := s.store.RetryTarget(ctx, c.TargetID, next, now, perr.Msg, state); err != nil {
			s.opts.Logger.Error("cannot schedule retry", "target_id", c.TargetID, "error", err)
			return
		}
		s.audit(ctx, "publish.retry", c.TargetID, fmt.Sprintf("%s: %s", perr.Kind, perr.Msg))
		s.opts.Logger.Warn("publish failed, will retry", "target_id", c.TargetID, "attempt", c.Attempts, "kind", perr.Kind.String(), "retry_in", delay)
		return
	}
	msg := perr.Msg
	if perr.Retryable() {
		msg = fmt.Sprintf("gave up after %d attempts: %s", c.Attempts, perr.Msg)
	}
	postID, status, err := s.store.FailTarget(ctx, c.TargetID, now, msg, state)
	if err != nil {
		s.opts.Logger.Error("cannot record failure", "target_id", c.TargetID, "error", err)
		return
	}
	s.audit(ctx, "publish.failed", c.TargetID, fmt.Sprintf("%s: %s", perr.Kind, msg))
	data["error"] = msg
	data["status"] = string(status)
	s.emit(ctx, domain.EventPostFailed, postID, data)
}

// backoff returns the jittered delay after the given failed attempt.
func (s *Scheduler) backoff(attempt int) time.Duration {
	j := s.opts.Jitter()
	if j > 1 {
		j = 1
	} else if j < -1 {
		j = -1
	}
	return time.Duration(float64(Backoff(attempt)) * (1 + 0.2*j))
}

func (s *Scheduler) emit(ctx context.Context, typ string, postID int64, data map[string]any) {
	s.sink.Emit(ctx, domain.Event{Type: typ, PostID: postID, At: s.opts.Now().UTC(), Data: data})
}

func (s *Scheduler) audit(ctx context.Context, action string, id int64, detail string) {
	subject := fmt.Sprintf("target:%d", id)
	if strings.HasPrefix(action, "token.") {
		subject = fmt.Sprintf("channel:%d", id)
	}
	if len(detail) > 500 {
		detail = detail[:500]
	}
	if err := s.store.InsertAuditEvent(ctx, s.opts.Now().UTC(), "scheduler", action, subject, detail); err != nil &&
		!errors.Is(err, context.Canceled) {
		s.opts.Logger.Warn("audit insert failed", "action", action, "error", err)
	}
}
