package scheduler

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

// ---- test doubles ---------------------------------------------------------

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type sink struct {
	mu  sync.Mutex
	evs []domain.Event
}

func (s *sink) Emit(_ context.Context, ev domain.Event) {
	s.mu.Lock()
	s.evs = append(s.evs, ev)
	s.mu.Unlock()
}

func (s *sink) count(typ string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range s.evs {
		if e.Type == typ {
			n++
		}
	}
	return n
}

// fakePub is a scriptable publisher. fn gets the 1-based call number.
type fakePub struct {
	mu    sync.Mutex
	calls int
	reqs  []networks.PublishRequest
	fn    func(call int, req networks.PublishRequest) (networks.PublishResult, error)
}

func (p *fakePub) Publish(_ context.Context, req networks.PublishRequest) (networks.PublishResult, error) {
	p.mu.Lock()
	p.calls++
	n := p.calls
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	if p.fn != nil {
		return p.fn(n, req)
	}
	return networks.PublishResult{ExternalID: "ext-" + req.Text, URL: "https://example.test/" + req.Text}, nil
}

func (p *fakePub) count() int { p.mu.Lock(); defer p.mu.Unlock(); return p.calls }

// refresherPub adds TokenRefresher.
type refresherPub struct {
	fakePub
	refreshCalls atomic.Int32
	refreshFn    func(old networks.Tokens) (networks.Tokens, error)
}

func (p *refresherPub) RefreshTokens(_ context.Context, old networks.Tokens) (networks.Tokens, error) {
	p.refreshCalls.Add(1)
	return p.refreshFn(old)
}

type env struct {
	t     *testing.T
	ctx   context.Context
	path  string
	store *db.Store
	box   *crypto.Box
	cfg   *config.Config
	eng   *core.Engine
	clk   *clock
	sink  *sink
	pub   *fakePub
}

func newEnv(t *testing.T) *env {
	t.Helper()
	path := filepath.Join(t.TempDir(), "t.db")
	d, err := db.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := db.Migrate(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	box, err := crypto.NewBox(bytes.Repeat([]byte{3}, 32))
	if err != nil {
		t.Fatal(err)
	}
	media := t.TempDir()
	cfg, err := config.Load(func(k string) string {
		if k == "LAZYPOST_MEDIA_DIR" {
			return media
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	store := db.NewStore(d)
	return &env{
		t: t, ctx: context.Background(), path: path, store: store, box: box, cfg: cfg,
		eng:  core.New(store, box, cfg, nil, nil),
		clk:  &clock{t: time.Now().UTC().Truncate(time.Second)},
		sink: &sink{},
		pub:  &fakePub{},
	}
}

func (e *env) registry(p networks.Publisher) networks.Registry {
	return networks.Registry{Publishers: map[domain.Network]networks.Publisher{
		domain.NetworkX: p, domain.NetworkFacebookPage: p, domain.NetworkInstagram: p, domain.NetworkThreads: p,
	}}
}

func (e *env) scheduler(p networks.Publisher, mut func(*Options)) *Scheduler {
	opts := Options{
		Now: e.clk.Now, Jitter: func() float64 { return 0 }, Workers: 4, MaxAttempts: 5,
		MediaDir: e.cfg.MediaDir, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		WorkerID: "test-worker",
	}
	if mut != nil {
		mut(&opts)
	}
	return New(e.store, e.box, e.registry(p), e.sink, opts)
}

func (e *env) channel(n domain.Network, ext string) domain.Channel {
	e.t.Helper()
	acc, _ := e.box.SealString("access-"+ext, "channel-token")
	ref, _ := e.box.SealString("refresh-"+ext, "channel-refresh")
	ch, err := e.store.UpsertChannel(e.ctx, domain.Channel{
		WorkspaceID: db.DefaultWorkspaceID, Network: n, DisplayName: string(n) + ext, Handle: "@" + ext,
		ExternalID: ext, Status: domain.ChannelConnected, Timezone: "UTC",
	}, acc, ref)
	if err != nil {
		e.t.Fatal(err)
	}
	return ch
}

func (e *env) image() domain.Media {
	e.t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(1, 1, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		e.t.Fatal(err)
	}
	m, err := e.eng.UploadMedia(e.ctx, &buf, "a.png")
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

// post creates a post due `in` from the test clock's now on the given channels.
func (e *env) post(text string, in time.Duration, mediaIDs []int64, chans ...domain.Channel) domain.Post {
	e.t.Helper()
	at := e.clk.Now().Add(in)
	targets := make([]core.TargetInput, len(chans))
	for i, c := range chans {
		targets[i] = core.TargetInput{ChannelID: c.ID}
	}
	p, err := e.eng.CreatePost(e.ctx, core.CreatePostInput{
		Text: text, Targets: targets, MediaIDs: mediaIDs, Mode: core.ModeSchedule, ScheduledAt: &at,
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) get(id int64) domain.Post {
	e.t.Helper()
	p, err := e.eng.GetPost(e.ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *env) tick(s *Scheduler) int {
	e.t.Helper()
	n, err := s.Tick(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

func targetOf(p domain.Post, channelID int64) domain.Target {
	for _, t := range p.Targets {
		if t.ChannelID == channelID {
			return t
		}
	}
	return domain.Target{}
}

// ---- tests ----------------------------------------------------------------

func TestSchedulerPublishesDueTargetsOnce(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	ig := e.channel(domain.NetworkInstagram, "ig1")
	m := e.image()
	p := e.post("hello", time.Minute, []int64{m.ID}, x, ig)
	s := e.scheduler(e.pub, nil)

	if n := e.tick(s); n != 0 {
		t.Fatalf("nothing is due yet, claimed %d", n)
	}
	e.clk.Advance(61 * time.Second)
	if n := e.tick(s); n != 2 {
		t.Fatalf("claimed %d, want 2", n)
	}
	got := e.get(p.ID)
	if got.Status != domain.PostPublished {
		t.Fatalf("post status = %s", got.Status)
	}
	for _, tg := range got.Targets {
		if tg.Status != domain.TargetPublished || tg.ExternalID == "" || tg.PublishedAt == nil {
			t.Fatalf("target not published: %+v", tg)
		}
	}
	for i := 0; i < 3; i++ {
		e.clk.Advance(time.Minute)
		e.tick(s)
	}
	if c := e.pub.count(); c != 2 {
		t.Fatalf("publisher called %d times, want exactly 2", c)
	}
	if e.sink.count(domain.EventPostPublished) != 1 {
		t.Fatalf("post.published events = %d", e.sink.count(domain.EventPostPublished))
	}
}

func TestClaimIsAtomicAcrossWorkers(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	const total = 50
	ids := make([]int64, 0, total)
	for i := 0; i < total; i++ {
		ids = append(ids, e.post("post-"+string(rune('A'+i%26))+strings.Repeat("x", i/26), 0, nil, x).ID)
	}
	e.clk.Advance(time.Second)

	var mu sync.Mutex
	seen := map[string]int{}
	pub := &fakePub{fn: func(_ int, req networks.PublishRequest) (networks.PublishResult, error) {
		mu.Lock()
		seen[req.Text]++
		mu.Unlock()
		time.Sleep(time.Millisecond)
		return networks.PublishResult{ExternalID: "e-" + req.Text}, nil
	}}

	// Two independent connections to the same file, like two processes.
	d2, err := db.Open(e.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d2.Close() }()
	s1 := e.scheduler(pub, func(o *Options) { o.WorkerID = "w1"; o.Workers = 3 })
	s2 := New(db.NewStore(d2), e.box, e.registry(pub), e.sink, Options{
		Now: e.clk.Now, Jitter: func() float64 { return 0 }, Workers: 3, WorkerID: "w2",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	var wg sync.WaitGroup
	var claimed atomic.Int32
	for _, s := range []*Scheduler{s1, s2} {
		wg.Add(1)
		go func(s *Scheduler) {
			defer wg.Done()
			for i := 0; i < 200 && claimed.Load() < total; i++ {
				n, err := s.Tick(context.Background())
				if err != nil {
					t.Error(err)
					return
				}
				claimed.Add(int32(n)) //nolint:gosec // small test counter
			}
		}(s)
	}
	wg.Wait()

	if int(claimed.Load()) != total {
		t.Fatalf("claimed %d targets in total, want %d", claimed.Load(), total)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != total {
		t.Fatalf("published %d distinct posts, want %d", len(seen), total)
	}
	for text, n := range seen {
		if n != 1 {
			t.Fatalf("%q published %d times", text, n)
		}
	}
	for _, id := range ids {
		if st := e.get(id).Status; st != domain.PostPublished {
			t.Fatalf("post %d status %s", id, st)
		}
	}
}

func TestNeverResendWithExternalID(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	p := e.post("hi", 0, nil, x)
	d, _ := db.Open(e.path)
	defer func() { _ = d.Close() }()
	if _, err := d.Exec(`UPDATE post_targets SET external_id = 'already-there' WHERE post_id = ?`, p.ID); err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(time.Minute)
	if n := e.tick(e.scheduler(e.pub, nil)); n != 0 {
		t.Fatalf("a target with an external id must never be claimed, claimed %d", n)
	}
	if e.pub.count() != 0 {
		t.Fatal("publisher must not be called")
	}
}

func TestRetryBackoffSchedule(t *testing.T) {
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute,
		16 * time.Minute, 32 * time.Minute, time.Hour, time.Hour}
	for i, w := range want {
		if got := Backoff(i + 1); got != w {
			t.Errorf("Backoff(%d) = %s, want %s", i+1, got, w)
		}
	}
	bs := &Scheduler{opts: Options{Jitter: func() float64 { return 1 }}}
	if got := bs.backoff(1); got != 36*time.Second {
		t.Errorf("max jitter: %s", got)
	}
	bs.opts.Jitter = func() float64 { return -1 }
	if got := bs.backoff(1); got != 24*time.Second {
		t.Errorf("min jitter: %s", got)
	}

	// End to end: two transient failures, then success.
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	p := e.post("retry me", 0, nil, x)
	e.pub.fn = func(call int, req networks.PublishRequest) (networks.PublishResult, error) {
		if call < 3 {
			return networks.PublishResult{}, &networks.Error{Kind: networks.KindTransient, Msg: "boom"}
		}
		return networks.PublishResult{ExternalID: "ok"}, nil
	}
	s := e.scheduler(e.pub, nil)
	e.clk.Advance(time.Second)
	start := e.clk.Now()
	e.tick(s)
	tg := targetOf(e.get(p.ID), x.ID)
	if tg.Status != domain.TargetScheduled || tg.Attempts != 1 || tg.NextAttemptAt == nil || !tg.NextAttemptAt.Equal(start.Add(30*time.Second)) {
		t.Fatalf("after 1st failure: %+v", tg)
	}
	if tg.LastError != "boom" {
		t.Fatalf("last_error = %q", tg.LastError)
	}
	e.clk.Advance(29 * time.Second)
	if n := e.tick(s); n != 0 {
		t.Fatalf("retry claimed %d targets before its backoff elapsed", n)
	}
	e.clk.Advance(time.Second)
	e.tick(s)
	tg = targetOf(e.get(p.ID), x.ID)
	if tg.Attempts != 2 || tg.NextAttemptAt == nil || !tg.NextAttemptAt.Equal(e.clk.Now().Add(time.Minute)) {
		t.Fatalf("after 2nd failure: %+v", tg)
	}
	if st := e.get(p.ID).Status; st != domain.PostScheduled {
		t.Fatalf("a post waiting for a retry must show scheduled, got %s", st)
	}
	e.clk.Advance(time.Minute)
	e.tick(s)
	got := e.get(p.ID)
	if got.Status != domain.PostPublished || targetOf(got, x.ID).Attempts != 3 {
		t.Fatalf("final: %s %+v", got.Status, targetOf(got, x.ID))
	}
}

func TestMaxAttemptsFailsTarget(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	p := e.post("never works", 0, nil, x)
	e.pub.fn = func(int, networks.PublishRequest) (networks.PublishResult, error) {
		return networks.PublishResult{}, &networks.Error{Kind: networks.KindTransient, Msg: "still down"}
	}
	s := e.scheduler(e.pub, func(o *Options) { o.MaxAttempts = 3 })
	for i := 0; i < 6; i++ {
		e.clk.Advance(2 * time.Hour)
		e.tick(s)
	}
	if e.pub.count() != 3 {
		t.Fatalf("publisher called %d times, want exactly MaxAttempts=3", e.pub.count())
	}
	got := e.get(p.ID)
	tg := targetOf(got, x.ID)
	if got.Status != domain.PostFailed || tg.Status != domain.TargetFailed || !strings.Contains(tg.LastError, "gave up after 3 attempts") {
		t.Fatalf("%s %+v", got.Status, tg)
	}
	if e.sink.count(domain.EventPostFailed) != 1 {
		t.Fatalf("post.failed events = %d", e.sink.count(domain.EventPostFailed))
	}
}

func TestPermanentErrorFailsFast(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	p := e.post("dup", 0, nil, x)
	e.pub.fn = func(int, networks.PublishRequest) (networks.PublishResult, error) {
		return networks.PublishResult{}, &networks.Error{Kind: networks.KindPermanent, Msg: "duplicate content"}
	}
	s := e.scheduler(e.pub, nil)
	e.clk.Advance(time.Second)
	e.tick(s)
	e.clk.Advance(24 * time.Hour)
	e.tick(s)
	got := e.get(p.ID)
	tg := targetOf(got, x.ID)
	if e.pub.count() != 1 || got.Status != domain.PostFailed || tg.LastError != "duplicate content" {
		t.Fatalf("calls=%d status=%s target=%+v", e.pub.count(), got.Status, tg)
	}
	ch, _ := e.store.GetChannel(e.ctx, x.ID)
	if ch.Status != domain.ChannelConnected {
		t.Fatalf("a permanent error must not touch the channel, got %s", ch.Status)
	}
}

func TestAuthRevokedMarksChannelNeedsReauth(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	p := e.post("hi", 0, nil, x)
	e.pub.fn = func(int, networks.PublishRequest) (networks.PublishResult, error) {
		return networks.PublishResult{}, &networks.Error{Kind: networks.KindAuthRevoked, Msg: "token revoked"}
	}
	e.clk.Advance(time.Second)
	e.tick(e.scheduler(e.pub, nil))
	ch, _ := e.store.GetChannel(e.ctx, x.ID)
	if ch.Status != domain.ChannelNeedsReauth {
		t.Fatalf("channel status = %s", ch.Status)
	}
	if got := e.get(p.ID); got.Status != domain.PostFailed {
		t.Fatalf("post status = %s", got.Status)
	}
	// Posts scheduled to that channel afterwards fail fast without a call.
	_, err := e.eng.CreatePost(e.ctx, core.CreatePostInput{Text: "again", Targets: []core.TargetInput{{ChannelID: x.ID}}, Mode: core.ModeNow})
	var ve *domain.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("targeting a needs_reauth channel must be a validation error, got %v", err)
	}
}

func TestRateLimitHonorsRetryAfter(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	p := e.post("slow down", 0, nil, x)
	e.pub.fn = func(int, networks.PublishRequest) (networks.PublishResult, error) {
		return networks.PublishResult{}, &networks.Error{Kind: networks.KindRateLimited, Msg: "429", RetryAfter: 15 * time.Minute}
	}
	e.clk.Advance(time.Second)
	now := e.clk.Now()
	e.tick(e.scheduler(e.pub, nil))
	tg := targetOf(e.get(p.ID), x.ID)
	if tg.Status != domain.TargetScheduled || tg.NextAttemptAt == nil || !tg.NextAttemptAt.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("Retry-After must win over the 30s backoff: %+v", tg)
	}
}

func TestStaleLeaseRecovery(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	p := e.post("orphan", 0, nil, x)
	e.clk.Advance(time.Second)

	// A worker claims the target and dies.
	claimed, err := e.store.ClaimDueTargets(e.ctx, e.clk.Now(), "dead-worker", 5)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	s := e.scheduler(e.pub, nil)
	e.clk.Advance(5 * time.Minute) // lease (10m) not expired yet
	if n := e.tick(s); n != 0 {
		t.Fatalf("a live lease must not be recovered, claimed %d", n)
	}
	if got := e.get(p.ID); got.Status != domain.PostPublishing {
		t.Fatalf("status %s", got.Status)
	}
	e.clk.Advance(6 * time.Minute)
	e.tick(s)
	got := e.get(p.ID)
	tg := targetOf(got, x.ID)
	if got.Status != domain.PostFailed || !strings.Contains(tg.LastError, "interrupted") || e.pub.count() != 0 {
		t.Fatalf("no resumable state: must fail loudly, not re-send: %s %+v calls=%d", got.Status, tg, e.pub.count())
	}
	if e.sink.count(domain.EventPostFailed) != 1 {
		t.Fatalf("post.failed events = %d", e.sink.count(domain.EventPostFailed))
	}

	// Instagram with resumable container state continues from where it stopped
	// (Meta rejects publishing the same container twice, so it cannot duplicate).
	ig := e.channel(domain.NetworkInstagram, "ig-resume")
	m := e.image()
	p2 := e.post("resumable", 0, []int64{m.ID}, ig)
	e.clk.Advance(time.Second)
	c2, err := e.store.ClaimDueTargets(e.ctx, e.clk.Now(), "dead-worker", 5)
	if err != nil || len(c2) != 1 {
		t.Fatalf("claim 2: %v %v", c2, err)
	}
	if _, _, err := e.store.RetryTarget(e.ctx, c2[0].TargetID, e.clk.Now(), e.clk.Now(), "x", `{"container":"c1"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.store.ClaimDueTargets(e.ctx, e.clk.Now(), "dead-worker", 5); err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(11 * time.Minute)
	e.tick(s)
	got2 := e.get(p2.ID)
	if got2.Status != domain.PostPublished || e.pub.count() != 1 {
		t.Fatalf("resumable instagram target must publish: %s calls=%d", got2.Status, e.pub.count())
	}
	if string(e.pub.reqs[0].State) != `{"container":"c1"}` {
		t.Fatalf("state not passed to the publisher: %q", e.pub.reqs[0].State)
	}
}

// stale claims a fresh target with the given publish_state, abandons it and
// advances past the lease.
func (e *env) staleTarget(ch domain.Channel, state string, mediaIDs []int64) domain.Post {
	e.t.Helper()
	p := e.post("stale "+ch.ExternalID, 0, mediaIDs, ch)
	e.clk.Advance(time.Second)
	c, err := e.store.ClaimDueTargets(e.ctx, e.clk.Now(), "dead-worker", 5)
	if err != nil || len(c) != 1 {
		e.t.Fatalf("claim: %v %v", c, err)
	}
	if state != "" {
		if _, _, err := e.store.RetryTarget(e.ctx, c[0].TargetID, e.clk.Now(), e.clk.Now(), "x", state); err != nil {
			e.t.Fatal(err)
		}
		if _, err := e.store.ClaimDueTargets(e.ctx, e.clk.Now(), "dead-worker", 5); err != nil {
			e.t.Fatal(err)
		}
	}
	e.clk.Advance(11 * time.Minute)
	return p
}

// TestStaleLeaseNeverResendsXOrFacebookWithState: for X and Facebook the saved
// state only lists uploaded media; it cannot tell whether the final post call
// succeeded, so an abandoned target must fail loudly instead of re-sending.
func TestStaleLeaseNeverResendsXOrFacebookWithState(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x-state")
	fb := e.channel(domain.NetworkFacebookPage, "fb-state")
	px := e.staleTarget(x, `{"media_ids":["m1"]}`, nil)
	pf := e.staleTarget(fb, `{"photo_ids":["p1","p2"]}`, nil)
	e.tick(e.scheduler(e.pub, nil))
	for _, p := range []domain.Post{px, pf} {
		got := e.get(p.ID)
		if got.Status != domain.PostFailed || !strings.Contains(got.Targets[0].LastError, "interrupted") {
			t.Fatalf("post %d must fail loudly: %s %+v", p.ID, got.Status, got.Targets[0])
		}
	}
	if e.pub.count() != 0 {
		t.Fatalf("an abandoned X/Facebook target must never be re-sent, publisher called %d times", e.pub.count())
	}
}

// TestStaleLeaseRespectsAttemptBudget: a crash-looping resumable target cannot
// be resumed forever.
func TestStaleLeaseRespectsAttemptBudget(t *testing.T) {
	e := newEnv(t)
	ig := e.channel(domain.NetworkInstagram, "ig-budget")
	m := e.image()
	p := e.staleTarget(ig, `{"container":"c1"}`, []int64{m.ID})
	// claim happened twice above (attempts = 2); with MaxAttempts 2 nothing is left.
	e.tick(e.scheduler(e.pub, func(o *Options) { o.MaxAttempts = 2 }))
	got := e.get(p.ID)
	if got.Status != domain.PostFailed || e.pub.count() != 0 {
		t.Fatalf("exhausted budget must fail, not resume: %s calls=%d", got.Status, e.pub.count())
	}
}

// TestConcurrentTokenRefreshIsSerialized: two workers publishing to the same X
// channel at the same moment must not both spend the rotating refresh token.
func TestConcurrentTokenRefreshIsSerialized(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x-concurrent")
	exp := e.clk.Now().Add(time.Minute) // inside the refresh skew
	acc, _ := e.box.SealString("old-access", "channel-token")
	ref, _ := e.box.SealString("old-refresh", "channel-refresh")
	if err := e.store.SaveChannelTokens(e.ctx, x.ID, acc, ref, &exp); err != nil {
		t.Fatal(err)
	}
	p1 := e.post("first", 0, nil, x)
	p2 := e.post("second", 0, nil, x)
	newExp := e.clk.Now().Add(2 * time.Hour)
	var spent atomic.Int32
	rp := &refresherPub{refreshFn: func(old networks.Tokens) (networks.Tokens, error) {
		time.Sleep(50 * time.Millisecond) // make overlap certain
		if old.Refresh != "old-refresh" || spent.Add(1) > 1 {
			return networks.Tokens{}, &networks.Error{Kind: networks.KindAuthRevoked, Msg: "invalid_grant: refresh token already used"}
		}
		return networks.Tokens{Access: "new-access", Refresh: "new-refresh", ExpiresAt: &newExp}, nil
	}}
	rp.fn = func(_ int, req networks.PublishRequest) (networks.PublishResult, error) {
		if req.Tokens.Access != "new-access" {
			t.Errorf("published with %q", req.Tokens.Access)
		}
		return networks.PublishResult{ExternalID: "ok-" + req.Text}, nil
	}
	e.clk.Advance(time.Second)
	e.tick(e.scheduler(rp, func(o *Options) { o.Workers = 4 }))
	if rp.refreshCalls.Load() != 1 {
		t.Fatalf("the refresh token must be spent exactly once, refresh calls = %d", rp.refreshCalls.Load())
	}
	for _, p := range []domain.Post{p1, p2} {
		if got := e.get(p.ID); got.Status != domain.PostPublished {
			t.Fatalf("post %d: %s", p.ID, got.Status)
		}
	}
	if ch, _ := e.store.GetChannel(e.ctx, x.ID); ch.Status != domain.ChannelConnected {
		t.Fatalf("a concurrent refresh must not flip the channel to %s", ch.Status)
	}
}

// TestReadErrorClassification: only a missing row is permanent; a busy or
// failing database is retried.
func TestReadErrorClassification(t *testing.T) {
	if pe := readError("post", fmt.Errorf("get post: %w", domain.ErrNotFound)); pe.Kind != networks.KindPermanent {
		t.Fatalf("not found must be permanent, got %s", pe.Kind)
	}
	if pe := readError("channel", errors.New("database is locked (SQLITE_BUSY)")); pe.Kind != networks.KindTransient || !pe.Retryable() {
		t.Fatalf("a database error must be transient, got %s", pe.Kind)
	}
}

// TestManualRetryGetsFreshBudget: retrying a target that exhausted its attempts
// resets the budget instead of failing again on the first transient error.
func TestManualRetryGetsFreshBudget(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x-budget")
	p := e.post("flaky", 0, nil, x)
	e.pub.fn = func(int, networks.PublishRequest) (networks.PublishResult, error) {
		return networks.PublishResult{}, &networks.Error{Kind: networks.KindTransient, Msg: "down"}
	}
	s := e.scheduler(e.pub, func(o *Options) { o.MaxAttempts = 2 })
	for i := 0; i < 4; i++ {
		e.clk.Advance(2 * time.Hour)
		e.tick(s)
	}
	if got := e.get(p.ID); got.Status != domain.PostFailed || targetOf(got, x.ID).Attempts != 2 {
		t.Fatalf("setup: %s %+v", got.Status, targetOf(got, x.ID))
	}
	if _, err := e.eng.RetryFailedTargets(e.ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if tg := targetOf(e.get(p.ID), x.ID); tg.Attempts != 0 {
		t.Fatalf("a manual retry must reset the attempt counter, got %d", tg.Attempts)
	}
	calls := e.pub.count()
	e.clk.Advance(time.Minute)
	e.tick(s) // fails transiently once: must be scheduled again, not failed for good
	got := e.get(p.ID)
	if e.pub.count() != calls+1 || got.Status != domain.PostScheduled {
		t.Fatalf("one transient error after a manual retry must schedule another attempt: %s calls %d->%d", got.Status, calls, e.pub.count())
	}
}

func TestInstagramResumeStateSurvivesRetry(t *testing.T) {
	e := newEnv(t)
	ig := e.channel(domain.NetworkInstagram, "ig1")
	m := e.image()
	p := e.post("caption", 0, []int64{m.ID}, ig)
	e.pub.fn = func(call int, req networks.PublishRequest) (networks.PublishResult, error) {
		if call == 1 {
			return networks.PublishResult{}, &networks.Error{Kind: networks.KindTransient, Msg: "poll timeout", State: []byte(`{"container":"c9"}`)}
		}
		return networks.PublishResult{ExternalID: "media-1"}, nil
	}
	s := e.scheduler(e.pub, nil)
	e.clk.Advance(time.Second)
	e.tick(s)
	state, _, err := e.store.TargetState(e.ctx, targetOf(e.get(p.ID), ig.ID).ID)
	if err != nil || state != `{"container":"c9"}` {
		t.Fatalf("state not persisted: %q %v", state, err)
	}
	e.clk.Advance(time.Minute)
	e.tick(s)
	if string(e.pub.reqs[1].State) != `{"container":"c9"}` {
		t.Fatalf("retry did not receive the state: %q", e.pub.reqs[1].State)
	}
	if got := e.get(p.ID); got.Status != domain.PostPublished {
		t.Fatalf("status %s", got.Status)
	}
	if len(e.pub.reqs[0].Media) != 1 || !strings.HasSuffix(e.pub.reqs[0].Media[0].LocalPath, ".png") {
		t.Fatalf("media not passed: %+v", e.pub.reqs[0].Media)
	}
}

func TestTokenRefreshBeforePublish(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	exp := e.clk.Now().Add(time.Minute) // inside the 5m refresh skew
	acc, _ := e.box.SealString("old-access", "channel-token")
	ref, _ := e.box.SealString("old-refresh", "channel-refresh")
	if err := e.store.SaveChannelTokens(e.ctx, x.ID, acc, ref, &exp); err != nil {
		t.Fatal(err)
	}
	p := e.post("fresh", 0, nil, x)
	newExp := e.clk.Now().Add(2 * time.Hour)
	rp := &refresherPub{refreshFn: func(old networks.Tokens) (networks.Tokens, error) {
		if old.Refresh != "old-refresh" {
			t.Errorf("refresh got %q", old.Refresh)
		}
		return networks.Tokens{Access: "new-access", Refresh: "new-refresh", ExpiresAt: &newExp}, nil
	}}
	s := e.scheduler(rp, nil)
	e.clk.Advance(time.Second)
	e.tick(s)
	if rp.refreshCalls.Load() != 1 || rp.count() != 1 {
		t.Fatalf("refresh=%d publish=%d", rp.refreshCalls.Load(), rp.count())
	}
	if rp.reqs[0].Tokens.Access != "new-access" {
		t.Fatalf("published with %q", rp.reqs[0].Tokens.Access)
	}
	accEnc, refEnc, gotExp, _ := e.store.ChannelTokens(e.ctx, x.ID)
	if bytes.Contains(accEnc, []byte("new-access")) {
		t.Fatal("stored access token is not encrypted")
	}
	a, _ := e.box.OpenString(accEnc, "channel-token")
	r, _ := e.box.OpenString(refEnc, "channel-refresh")
	if a != "new-access" || r != "new-refresh" || gotExp == nil || !gotExp.Equal(newExp) {
		t.Fatalf("persisted tokens: %q %q %v", a, r, gotExp)
	}
	if got := e.get(p.ID); got.Status != domain.PostPublished {
		t.Fatalf("status %s", got.Status)
	}
}

func TestAuthRevokedTriggersOneRefreshThenSucceeds(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	p := e.post("hi", 0, nil, x)
	rp := &refresherPub{refreshFn: func(old networks.Tokens) (networks.Tokens, error) {
		return networks.Tokens{Access: "rotated", Refresh: "rotated-refresh"}, nil
	}}
	rp.fn = func(call int, req networks.PublishRequest) (networks.PublishResult, error) {
		if req.Tokens.Access != "rotated" {
			return networks.PublishResult{}, &networks.Error{Kind: networks.KindAuthRevoked, Msg: "expired"}
		}
		return networks.PublishResult{ExternalID: "ok"}, nil
	}
	e.clk.Advance(time.Second)
	e.tick(e.scheduler(rp, nil))
	if rp.refreshCalls.Load() != 1 || rp.count() != 2 {
		t.Fatalf("refresh=%d publish=%d", rp.refreshCalls.Load(), rp.count())
	}
	if got := e.get(p.ID); got.Status != domain.PostPublished {
		t.Fatalf("status %s", got.Status)
	}
	ch, _ := e.store.GetChannel(e.ctx, x.ID)
	if ch.Status != domain.ChannelConnected {
		t.Fatalf("channel %s", ch.Status)
	}
}

func TestRefreshRevokedMarksNeedsReauth(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	p := e.post("hi", 0, nil, x)
	rp := &refresherPub{refreshFn: func(networks.Tokens) (networks.Tokens, error) {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindAuthRevoked, Msg: "invalid_grant"}
	}}
	rp.fn = func(int, networks.PublishRequest) (networks.PublishResult, error) {
		return networks.PublishResult{}, &networks.Error{Kind: networks.KindAuthRevoked, Msg: "expired"}
	}
	e.clk.Advance(time.Second)
	e.tick(e.scheduler(rp, nil))
	ch, _ := e.store.GetChannel(e.ctx, x.ID)
	if ch.Status != domain.ChannelNeedsReauth || e.get(p.ID).Status != domain.PostFailed {
		t.Fatalf("channel=%s post=%s", ch.Status, e.get(p.ID).Status)
	}
}

func TestPartialFailureStatus(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	fb := e.channel(domain.NetworkFacebookPage, "fb1")
	p := e.post("both", 0, nil, x, fb)
	e.pub.fn = func(_ int, req networks.PublishRequest) (networks.PublishResult, error) {
		if req.Channel.Network == domain.NetworkFacebookPage {
			return networks.PublishResult{}, &networks.Error{Kind: networks.KindPermanent, Msg: "page is restricted"}
		}
		return networks.PublishResult{ExternalID: "x-ok"}, nil
	}
	e.clk.Advance(time.Second)
	e.tick(e.scheduler(e.pub, nil))
	got := e.get(p.ID)
	if got.Status != domain.PostPartiallyFailed {
		t.Fatalf("status = %s", got.Status)
	}
	if targetOf(got, x.ID).Status != domain.TargetPublished || targetOf(got, fb.ID).Status != domain.TargetFailed {
		t.Fatalf("targets: %+v", got.Targets)
	}
	if e.sink.count(domain.EventPostFailed) != 1 || e.sink.count(domain.EventPostPublished) != 0 {
		t.Fatalf("events failed=%d published=%d", e.sink.count(domain.EventPostFailed), e.sink.count(domain.EventPostPublished))
	}

	// RetryFailedTargets re-sends only the failed target.
	e.pub.fn = nil
	if _, err := e.eng.RetryFailedTargets(e.ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if st := e.get(p.ID).Status; st != domain.PostScheduled {
		t.Fatalf("after retry request: %s", st)
	}
	calls := e.pub.count()
	e.tick(e.scheduler(e.pub, nil))
	if e.pub.count() != calls+1 || e.get(p.ID).Status != domain.PostPublished {
		t.Fatalf("calls %d->%d status %s", calls, e.pub.count(), e.get(p.ID).Status)
	}
}

func TestChannelNeedsReauthFailsTargetWithoutCall(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	p := e.post("hi", 0, nil, x)
	if err := e.store.SetChannelStatus(e.ctx, x.ID, domain.ChannelDisconnected); err != nil {
		t.Fatal(err)
	}
	e.clk.Advance(time.Second)
	e.tick(e.scheduler(e.pub, nil))
	got := e.get(p.ID)
	if e.pub.count() != 0 || got.Status != domain.PostFailed || !strings.Contains(targetOf(got, x.ID).LastError, "disconnected") {
		t.Fatalf("calls=%d %s %+v", e.pub.count(), got.Status, targetOf(got, x.ID))
	}
}

func TestPublisherPanicIsTransient(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	p := e.post("boom", 0, nil, x)
	e.pub.fn = func(int, networks.PublishRequest) (networks.PublishResult, error) { panic("client bug") }
	e.clk.Advance(time.Second)
	e.tick(e.scheduler(e.pub, nil))
	tg := targetOf(e.get(p.ID), x.ID)
	if tg.Status != domain.TargetScheduled || tg.Attempts != 1 || strings.Contains(tg.LastError, "client bug") {
		t.Fatalf("a panic must become a retry without leaking details: %+v", tg)
	}
}

func TestMediaItemsPublicURL(t *testing.T) {
	s := &Scheduler{opts: Options{MediaDir: "/data/media", PublicMediaBaseURL: "https://cdn.example.com/m"}}
	items := s.mediaItems(domain.Post{Media: []domain.Media{{Path: "2026/12/abc.png", Mime: "image/png"}}})
	if items[0].LocalPath != filepath.Join("/data/media", "2026/12/abc.png") || items[0].PublicURL != "https://cdn.example.com/m/2026/12/abc.png" {
		t.Fatalf("%+v", items[0])
	}
	s.opts.PublicMediaBaseURL = ""
	if items := s.mediaItems(domain.Post{Media: []domain.Media{{Path: "a.png"}}}); items[0].PublicURL != "" {
		t.Fatalf("no public base URL => empty PublicURL, got %q", items[0].PublicURL)
	}
}

func TestRunStopsOnCancelAndPublishes(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x1")
	p := e.post("via run", 0, nil, x)
	e.clk.Advance(time.Second)
	s := e.scheduler(e.pub, func(o *Options) { o.Interval = 20 * time.Millisecond })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && e.get(p.ID).Status != domain.PostPublished {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if e.get(p.ID).Status != domain.PostPublished || e.pub.count() != 1 {
		t.Fatalf("status %s calls %d", e.get(p.ID).Status, e.pub.count())
	}
}

// TestSchedulerSkipsPendingReview: a due target whose post is held for review
// is never claimed or published, no matter how far the clock moves; once the
// post is approved the very same target is published exactly once.
func TestSchedulerSkipsPendingReview(t *testing.T) {
	e := newEnv(t)
	x := e.channel(domain.NetworkX, "x-review")
	at := e.clk.Now().Add(time.Minute)
	held, err := e.eng.CreatePost(e.ctx, core.CreatePostInput{
		Text: "held for review", Targets: []core.TargetInput{{ChannelID: x.ID}},
		Mode: core.ModeSchedule, ScheduledAt: &at, Source: core.SourceAPI,
	})
	if err != nil {
		t.Fatal(err)
	}
	if held.Status != domain.PostPendingReview || held.Targets[0].Status != domain.TargetScheduled {
		t.Fatalf("setup: want a pending_review post with a scheduled target, got %s / %s", held.Status, held.Targets[0].Status)
	}
	s := e.scheduler(e.pub, nil)

	e.clk.Advance(time.Hour) // far past the due time
	for i := 0; i < 3; i++ {
		if n := e.tick(s); n != 0 {
			t.Fatalf("tick %d claimed %d pending_review targets", i, n)
		}
	}
	if e.pub.count() != 0 {
		t.Fatalf("publisher called %d times for a pending_review post", e.pub.count())
	}
	if got := e.get(held.ID); got.Status != domain.PostPendingReview || got.Targets[0].Status != domain.TargetScheduled {
		t.Fatalf("a skipped post must stay untouched: %s / %s", got.Status, got.Targets[0].Status)
	}

	if _, err := e.eng.ApprovePost(e.ctx, held.ID); err != nil {
		t.Fatal(err)
	}
	if n := e.tick(s); n != 1 {
		t.Fatalf("approved post: claimed %d, want 1", n)
	}
	e.tick(s)
	if e.pub.count() != 1 {
		t.Fatalf("publisher calls = %d, want exactly 1", e.pub.count())
	}
	if got := e.get(held.ID); got.Status != domain.PostPublished {
		t.Fatalf("approved post status = %s", got.Status)
	}
}

func TestSchedulerPassesReplyControl(t *testing.T) {
	e := newEnv(t)
	th := e.channel(domain.NetworkThreads, "th1")
	x := e.channel(domain.NetworkX, "x1")
	at := e.clk.Now().Add(time.Minute)
	p, err := e.eng.CreatePost(e.ctx, core.CreatePostInput{
		Text: "hello", Mode: core.ModeSchedule, ScheduledAt: &at,
		Targets: []core.TargetInput{{ChannelID: th.ID, ReplyControl: "mentioned_only"}, {ChannelID: x.ID}},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := e.scheduler(e.pub, nil)
	e.clk.Advance(2 * time.Minute)
	if n := e.tick(s); n != 2 {
		t.Fatalf("claimed %d, want 2", n)
	}
	if got := e.get(p.ID).Status; got != domain.PostPublished {
		t.Fatalf("post status = %s", got)
	}
	e.pub.mu.Lock()
	defer e.pub.mu.Unlock()
	seen := map[domain.Network]string{}
	for _, req := range e.pub.reqs {
		seen[req.Channel.Network] = req.ReplyControl
	}
	if len(seen) != 2 || seen[domain.NetworkThreads] != "mentioned_only" || seen[domain.NetworkX] != "" {
		t.Fatalf("reply_control per publish request = %v", seen)
	}
}

// longLivedPub is a refresher that asks for background refresh (Threads).
type longLivedPub struct {
	refresherPub
	window time.Duration
}

func (p *longLivedPub) RefreshWindow() time.Duration { return p.window }

func setTokenExpiry(t *testing.T, e *env, ch domain.Channel, exp time.Time) {
	t.Helper()
	acc, _ := e.box.SealString("old-access", "channel-token")
	ref, _ := e.box.SealString("old-refresh", "channel-refresh")
	if err := e.store.SaveChannelTokens(e.ctx, ch.ID, acc, ref, &exp); err != nil {
		t.Fatal(err)
	}
}

func TestLongLivedTokenRefreshedInBackgroundBeforeExpiry(t *testing.T) {
	e := newEnv(t)
	th := e.channel(domain.NetworkThreads, "th1")
	setTokenExpiry(t, e, th, e.clk.Now().Add(3*24*time.Hour)) // inside the 7 day window, no post due
	newExp := e.clk.Now().Add(60 * 24 * time.Hour)
	lp := &longLivedPub{window: 7 * 24 * time.Hour}
	lp.refreshFn = func(old networks.Tokens) (networks.Tokens, error) {
		return networks.Tokens{Access: "new-access", Refresh: "new-access", ExpiresAt: &newExp}, nil
	}
	s := e.scheduler(lp, nil)
	e.tick(s)
	if lp.refreshCalls.Load() != 1 || lp.count() != 0 {
		t.Fatalf("refresh=%d publish=%d", lp.refreshCalls.Load(), lp.count())
	}
	accEnc, _, gotExp, _ := e.store.ChannelTokens(e.ctx, th.ID)
	if a, _ := e.box.OpenString(accEnc, "channel-token"); a != "new-access" || gotExp == nil || !gotExp.Equal(newExp) {
		t.Fatalf("persisted: %q %v", a, gotExp)
	}
	// Not refreshed again: the scan runs hourly and the new expiry is far away.
	e.clk.Advance(2 * time.Hour)
	e.tick(s)
	if lp.refreshCalls.Load() != 1 {
		t.Fatalf("refreshed again: %d", lp.refreshCalls.Load())
	}
}

func TestLongLivedTokenFarFromExpiryIsLeftAlone(t *testing.T) {
	e := newEnv(t)
	th := e.channel(domain.NetworkThreads, "th1")
	setTokenExpiry(t, e, th, e.clk.Now().Add(30*24*time.Hour))
	lp := &longLivedPub{window: 7 * 24 * time.Hour}
	lp.refreshFn = func(networks.Tokens) (networks.Tokens, error) {
		t.Error("refresh must not run for a token that expires in 30 days")
		return networks.Tokens{}, nil
	}
	e.tick(e.scheduler(lp, nil))
	if lp.refreshCalls.Load() != 0 {
		t.Fatalf("refresh calls: %d", lp.refreshCalls.Load())
	}
}

func TestBackgroundRefreshRevokedMarksNeedsReauth(t *testing.T) {
	e := newEnv(t)
	th := e.channel(domain.NetworkThreads, "th1")
	setTokenExpiry(t, e, th, e.clk.Now().Add(24*time.Hour))
	lp := &longLivedPub{window: 7 * 24 * time.Hour}
	lp.refreshFn = func(networks.Tokens) (networks.Tokens, error) {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindAuthRevoked, Msg: "revoked"}
	}
	e.tick(e.scheduler(lp, nil))
	if ch, _ := e.store.GetChannel(e.ctx, th.ID); ch.Status != domain.ChannelNeedsReauth {
		t.Fatalf("channel status = %s, want needs_reauth", ch.Status)
	}
}

func TestBackgroundRefreshTransientFailureKeepsChannelConnected(t *testing.T) {
	e := newEnv(t)
	th := e.channel(domain.NetworkThreads, "th1")
	setTokenExpiry(t, e, th, e.clk.Now().Add(24*time.Hour))
	lp := &longLivedPub{window: 7 * 24 * time.Hour}
	lp.refreshFn = func(networks.Tokens) (networks.Tokens, error) {
		return networks.Tokens{}, &networks.Error{Kind: networks.KindTransient, Msg: "502"}
	}
	e.tick(e.scheduler(lp, nil))
	if ch, _ := e.store.GetChannel(e.ctx, th.ID); ch.Status != domain.ChannelConnected {
		t.Fatalf("channel status = %s, want connected", ch.Status)
	}
}
