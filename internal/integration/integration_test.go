// Package integration holds end-to-end acceptance tests that drive a fully
// wired App through its public interfaces (REST API, MCP) with the dry-run
// publisher, an injected clock and no network access.
package integration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/app"
	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
	"github.com/spacingmind/lazypost/internal/networks/dryrun"
	"github.com/spacingmind/lazypost/internal/web/auth"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// fastHash keeps argon2id cheap in tests (production uses the defaults).
var fastHash = auth.HashParams{MemoryKiB: 64, Time: 1, Threads: 1, KeyLen: 32}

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

func testKey() string { return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32)) }

func testConfig(t *testing.T, dbPath string, extra map[string]string) *config.Config {
	t.Helper()
	dir := t.TempDir()
	env := map[string]string{
		"LAZYPOST_MASTER_KEY":        testKey(),
		"LAZYPOST_ADMIN_PASSWORD":    "correct horse battery",
		"LAZYPOST_DB_PATH":           dbPath,
		"LAZYPOST_MEDIA_DIR":         filepath.Join(dir, "media"),
		"LAZYPOST_PUBLISH_DRY_RUN":   "true",
		"LAZYPOST_BASE_URL":          "http://localhost:8080",
		"LAZYPOST_SCHEDULER_WORKERS": "4",
	}
	for k, v := range extra {
		env[k] = v
	}
	cfg, err := config.Load(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

type rig struct {
	t     *testing.T
	app   *app.App
	srv   *httptest.Server
	clk   *clock
	token string
	x     domain.Channel
	ig    domain.Channel
}

func newRig(t *testing.T) *rig {
	t.Helper()
	return newRigAt(t, filepath.Join(t.TempDir(), "lazypost.db"), nil, nil)
}

func newRigAt(t *testing.T, dbPath string, reg *networks.Registry, clk *clock) *rig {
	t.Helper()
	if clk == nil {
		clk = &clock{t: time.Now().UTC().Truncate(time.Second)}
	}
	a, err := app.New(context.Background(), testConfig(t, dbPath, nil), app.Options{Logger: quiet, Now: clk.Now, Registry: reg, HashParams: fastHash})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	srv := httptest.NewServer(a.Handler())
	t.Cleanup(srv.Close)
	_, plaintext, err := a.Service.CreateToken(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, app: a, srv: srv, clk: clk, token: plaintext}
	r.x = r.channel(domain.NetworkX, "fake-x")
	r.ig = r.channel(domain.NetworkInstagram, "fake-ig")
	return r
}

// channel creates (or finds) a fake connected channel without calling any network.
func (r *rig) channel(n domain.Network, ext string) domain.Channel {
	r.t.Helper()
	acc, _ := r.app.Box.SealString("fake-access", "channel-token")
	ch, err := r.app.Store.UpsertChannel(context.Background(), domain.Channel{
		WorkspaceID: 1, Network: n, DisplayName: ext, Handle: "@" + ext, ExternalID: ext,
		Status: domain.ChannelConnected, Timezone: "UTC",
	}, acc, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	return ch
}

func (r *rig) do(method, path, ctype string, body io.Reader) (int, []byte) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, r.srv.URL+path, body)
	if err != nil {
		r.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+r.token)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (r *rig) apiJSON(method, path string, in any, out any) int {
	r.t.Helper()
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	code, b := r.do(method, path, "application/json", body)
	if out != nil && len(b) > 0 {
		if err := json.Unmarshal(b, out); err != nil {
			r.t.Fatalf("decode %s: %v\n%s", path, err, b)
		}
	}
	return code
}

func (r *rig) uploadPNG() int64 {
	r.t.Helper()
	var png1 bytes.Buffer
	if err := png.Encode(&png1, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		r.t.Fatal(err)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "pic.png")
	_, _ = fw.Write(png1.Bytes())
	_ = mw.Close()
	code, b := r.do(http.MethodPost, "/api/v1/media", mw.FormDataContentType(), &buf)
	if code != http.StatusCreated {
		r.t.Fatalf("upload: %d %s", code, b)
	}
	var m struct {
		ID int64 `json:"id"`
	}
	_ = json.Unmarshal(b, &m)
	return m.ID
}

type postJSON struct {
	ID      int64  `json:"id"`
	Status  string `json:"status"`
	Targets []struct {
		ChannelID  int64  `json:"channel_id"`
		Status     string `json:"status"`
		ExternalID string `json:"external_id"`
	} `json:"targets"`
}

func (r *rig) getPost(id int64) postJSON {
	r.t.Helper()
	var p postJSON
	if code := r.apiJSON(http.MethodGet, fmt.Sprintf("/api/v1/posts/%d", id), nil, &p); code != http.StatusOK {
		r.t.Fatalf("get post: %d", code)
	}
	return p
}

// reviewGate sets review_required_for through the service, like the Settings
// page does. The acceptance tests that prove publish-once turn it off so the
// post is not held for review.
func (r *rig) reviewGate(value string) {
	r.t.Helper()
	if err := r.app.Service.SetSetting(context.Background(), core.SettingReviewRequiredFor, value); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) auditCount(action string) int {
	r.t.Helper()
	var n int
	if err := r.app.DB.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action = ?`, action).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

// TestAC3DryRunRESTScheduleExactlyOnce: with dry-run publishing, a post that
// targets a fake X and a fake Instagram channel, created through the REST API
// and scheduled one minute ahead, is published exactly once per target.
func TestAC3DryRunRESTScheduleExactlyOnce(t *testing.T) {
	r := newRig(t)
	r.reviewGate(core.ReviewNone)
	media := r.uploadPNG()
	at := r.clk.Now().Add(time.Minute)
	var created postJSON
	code := r.apiJSON(http.MethodPost, "/api/v1/posts", map[string]any{
		"text":         "hello from the integration test",
		"targets":      []map[string]any{{"channel_id": r.x.ID}, {"channel_id": r.ig.ID}},
		"media_ids":    []int64{media},
		"mode":         "schedule",
		"scheduled_at": at.Format(time.RFC3339),
	}, &created)
	if code != http.StatusCreated || created.Status != "scheduled" {
		t.Fatalf("create: %d %+v", code, created)
	}

	if n, err := r.app.Scheduler.Tick(context.Background()); err != nil || n != 0 {
		t.Fatalf("not due yet: n=%d err=%v", n, err)
	}
	r.clk.Advance(61 * time.Second)
	if n, err := r.app.Scheduler.Tick(context.Background()); err != nil || n != 2 {
		t.Fatalf("due: n=%d err=%v", n, err)
	}
	for i := 0; i < 3; i++ { // later passes must publish nothing more
		r.clk.Advance(time.Minute)
		if _, err := r.app.Scheduler.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
	}

	got := r.getPost(created.ID)
	if got.Status != "published" || len(got.Targets) != 2 {
		t.Fatalf("post: %+v", got)
	}
	for _, tg := range got.Targets {
		if tg.Status != "published" || !strings.HasPrefix(tg.ExternalID, "dryrun-") {
			t.Fatalf("target: %+v", tg)
		}
	}
	if n := r.auditCount("publish.ok"); n != 2 {
		t.Fatalf("publish.ok audit events = %d, want exactly 2", n)
	}
}

// TestAC3StillPublishesWhenGateOff: with review_required_for=none an API post
// is not held for review and is still published exactly once.
func TestAC3StillPublishesWhenGateOff(t *testing.T) {
	r := newRig(t)
	r.reviewGate(core.ReviewNone)
	if v, found, err := r.app.Service.GetSetting(context.Background(), core.SettingReviewRequiredFor); err != nil || !found || v != core.ReviewNone {
		t.Fatalf("review_required_for = %q found=%v err=%v, want none", v, found, err)
	}
	at := r.clk.Now().Add(time.Minute)
	var created postJSON
	if code := r.apiJSON(http.MethodPost, "/api/v1/posts", map[string]any{
		"text": "gate off", "targets": []map[string]any{{"channel_id": r.x.ID}},
		"mode": "schedule", "scheduled_at": at.Format(time.RFC3339),
	}, &created); code != http.StatusCreated || created.Status != "scheduled" {
		t.Fatalf("create with the gate off: %d %+v", code, created)
	}
	r.clk.Advance(61 * time.Second)
	for i := 0; i < 3; i++ {
		if _, err := r.app.Scheduler.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.clk.Advance(time.Minute)
	}
	if got := r.getPost(created.ID); got.Status != "published" {
		t.Fatalf("post: %+v", got)
	}
	if n := r.auditCount("publish.ok"); n != 1 {
		t.Fatalf("publish.ok audit events = %d, want exactly 1", n)
	}
}

// TestReviewGateMCPCreateApprovePublishesOnce: with the default gate an MCP
// post waits in pending_review, the scheduler leaves it alone, MCP cannot
// approve it, and REST can review posts only after agent approval is enabled.
func TestReviewGateMCPCreateApprovePublishesOnce(t *testing.T) {
	r := newRig(t)
	r.rpc(1, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	at := r.clk.Now().Add(time.Minute).Format(time.RFC3339)
	held := r.tool(2, "schedule_post", map[string]any{
		"text": "needs a human", "channel_ids": []int64{r.x.ID}, "scheduled_at": at,
	})
	id := int64(held["id"].(float64))
	if held["status"] != "pending_review" {
		t.Fatalf("schedule_post status = %v, want pending_review", held["status"])
	}

	r.clk.Advance(10 * time.Minute)
	if n, err := r.app.Scheduler.Tick(context.Background()); err != nil || n != 0 {
		t.Fatalf("pending_review post was claimed: n=%d err=%v", n, err)
	}

	// The agent cannot approve its own post: the tool is not offered and not callable.
	for _, tool := range r.rpc(3, "tools/list", map[string]any{})["tools"].([]any) {
		if name := tool.(map[string]any)["name"]; name == "approve_post" || name == "reject_post" {
			t.Fatalf("%v listed while agent_can_approve is false", name)
		}
	}
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 4, "method": "tools/call",
		"params": map[string]any{"name": "approve_post", "arguments": map[string]any{"post_id": id}}})
	if code, body := r.do(http.MethodPost, "/mcp", "application/json", bytes.NewReader(b)); code != http.StatusOK || !bytes.Contains(body, []byte(`"error"`)) {
		t.Fatalf("approve_post over MCP must fail: %d %s", code, body)
	}
	if got := r.getPost(id); got.Status != "pending_review" {
		t.Fatalf("post after the refused approval: %+v", got)
	}

	for _, action := range []string{"approve", "reject"} {
		path := fmt.Sprintf("/api/v1/posts/%d/%s", id, action)
		var failure struct {
			Error struct {
				Code    string
				Message string
			}
		}
		if code := r.apiJSON(http.MethodPost, path, nil, &failure); code != http.StatusForbidden ||
			failure.Error.Code != "approval_requires_human" || failure.Error.Message == "" {
			t.Fatalf("REST %s with agent approval disabled: %d %+v", action, code, failure.Error)
		}
	}
	if got := r.getPost(id); got.Status != "pending_review" {
		t.Fatalf("post after the refused REST actions: %+v", got)
	}

	if err := r.app.Service.SetSetting(context.Background(), core.SettingAgentCanApprove, "true"); err != nil {
		t.Fatal(err)
	}
	var approved postJSON
	if code := r.apiJSON(http.MethodPost, fmt.Sprintf("/api/v1/posts/%d/approve", id), nil, &approved); code != http.StatusOK || approved.Status != "scheduled" {
		t.Fatalf("REST approve: %d %+v", code, approved)
	}
	held = r.tool(5, "schedule_post", map[string]any{
		"text": "reject this post", "channel_ids": []int64{r.x.ID},
		"scheduled_at": r.clk.Now().Add(time.Minute).Format(time.RFC3339),
	})
	rejectID := int64(held["id"].(float64))
	var rejected postJSON
	if code := r.apiJSON(http.MethodPost, fmt.Sprintf("/api/v1/posts/%d/reject", rejectID), map[string]string{"note": "needs revision"}, &rejected); code != http.StatusOK || rejected.Status != "rejected" {
		t.Fatalf("REST reject: %d %+v", code, rejected)
	}
	for i := 0; i < 3; i++ {
		if _, err := r.app.Scheduler.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.clk.Advance(time.Minute)
	}
	if got := r.getPost(id); got.Status != "published" {
		t.Fatalf("post after approval: %+v", got)
	}
	if n := r.auditCount("publish.ok"); n != 1 {
		t.Fatalf("publish.ok audit events = %d, want exactly 1", n)
	}
	if n := r.auditCount("post.approved"); n != 1 {
		t.Fatalf("post.approved audit events = %d, want 1", n)
	}
}

// rpc posts one JSON-RPC request to /mcp and returns the decoded result.
func (r *rig) rpc(id int, method string, params any) map[string]any {
	r.t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	code, body := r.do(http.MethodPost, "/mcp", "application/json", bytes.NewReader(b))
	if code != http.StatusOK {
		r.t.Fatalf("%s: %d %s", method, code, body)
	}
	var resp struct {
		Result map[string]any `json:"result"`
		Error  map[string]any `json:"error"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Error != nil {
		r.t.Fatalf("%s: %v %s", method, err, body)
	}
	return resp.Result
}

func (r *rig) tool(id int, name string, args map[string]any) map[string]any {
	r.t.Helper()
	res := r.rpc(id, "tools/call", map[string]any{"name": name, "arguments": args})
	if isErr, _ := res["isError"].(bool); isErr {
		r.t.Fatalf("tool %s failed: %v", name, res)
	}
	sc, ok := res["structuredContent"].(map[string]any)
	if !ok {
		r.t.Fatalf("tool %s: no structuredContent: %v", name, res)
	}
	return sc
}

// TestAC4MCPCreateScheduleGet: the same flow through MCP (create_post,
// schedule_post, get_post) against the real service and scheduler.
func TestAC4MCPCreateScheduleGet(t *testing.T) {
	r := newRig(t)
	r.reviewGate(core.ReviewNone)
	if res := r.rpc(1, "initialize", map[string]any{"protocolVersion": "2025-06-18"}); res["protocolVersion"] == nil {
		t.Fatalf("initialize: %v", res)
	}
	media := r.uploadPNG()
	draft := r.tool(2, "create_post", map[string]any{
		"text": "scheduled through MCP", "channel_ids": []int64{r.x.ID, r.ig.ID}, "media_ids": []int64{media},
	})
	id := int64(draft["id"].(float64))
	if draft["status"] != "draft" {
		t.Fatalf("create_post must save a draft: %v", draft)
	}
	at := r.clk.Now().Add(time.Minute).Format(time.RFC3339)
	sched := r.tool(3, "schedule_post", map[string]any{"post_id": id, "scheduled_at": at})
	if sched["status"] != "scheduled" {
		t.Fatalf("schedule_post: %v", sched)
	}
	if got := r.tool(4, "get_post", map[string]any{"post_id": id}); got["status"] != "scheduled" {
		t.Fatalf("get_post before due: %v", got)
	}

	r.clk.Advance(61 * time.Second)
	if n, err := r.app.Scheduler.Tick(context.Background()); err != nil || n != 2 {
		t.Fatalf("tick: n=%d err=%v", n, err)
	}
	got := r.tool(5, "get_post", map[string]any{"post_id": id})
	if got["status"] != "published" {
		t.Fatalf("get_post after publish: %v", got)
	}
	for _, tg := range got["targets"].([]any) {
		m := tg.(map[string]any)
		if m["status"] != "published" || m["external_id"] == "" {
			t.Fatalf("target: %v", m)
		}
	}
}

// countingRegistry publishes through dry-run clients but counts calls per post text.
type countingRegistry struct {
	mu     sync.Mutex
	counts map[string]int
	inner  networks.Publisher
}

func (c *countingRegistry) Publish(ctx context.Context, req networks.PublishRequest) (networks.PublishResult, error) {
	c.mu.Lock()
	c.counts[req.Text]++
	c.mu.Unlock()
	time.Sleep(time.Millisecond)
	return c.inner.Publish(ctx, req)
}

func (c *countingRegistry) registry() *networks.Registry {
	return &networks.Registry{Publishers: map[domain.Network]networks.Publisher{
		domain.NetworkX: c, domain.NetworkFacebookPage: c, domain.NetworkInstagram: c,
	}}
}

// TestAC6TwoSchedulersNoDoublePublish: two fully wired app instances (two
// scheduler workers, two database connections) share one SQLite file and
// never publish a target twice.
func TestAC6TwoSchedulersNoDoublePublish(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "shared.db")
	counter := &countingRegistry{counts: map[string]int{}, inner: &dryrun.Publisher{Logger: quiet}}
	clk := &clock{t: time.Now().UTC().Truncate(time.Second)}
	a := newRigAt(t, dbPath, counter.registry(), clk)
	b := newRigAt(t, dbPath, counter.registry(), clk)
	a.reviewGate(core.ReviewNone) // this test is about double publishing, not review

	const total = 40
	ids := make([]int64, 0, total)
	for i := 0; i < total; i++ {
		var p postJSON
		code := a.apiJSON(http.MethodPost, "/api/v1/posts", map[string]any{
			"text": fmt.Sprintf("post %d", i), "targets": []map[string]any{{"channel_id": a.x.ID}}, "mode": "now",
		}, &p)
		if code != http.StatusCreated {
			t.Fatalf("create %d: %d", i, code)
		}
		ids = append(ids, p.ID)
	}
	clk.Advance(2 * time.Second)

	var wg sync.WaitGroup
	var claimed atomic.Int32
	for _, r := range []*rig{a, b} {
		wg.Add(1)
		go func(r *rig) {
			defer wg.Done()
			for i := 0; i < 300 && claimed.Load() < total; i++ {
				n, err := r.app.Scheduler.Tick(context.Background())
				if err != nil {
					t.Error(err)
					return
				}
				claimed.Add(int32(n)) //nolint:gosec // small test counter
			}
		}(r)
	}
	wg.Wait()

	counter.mu.Lock()
	defer counter.mu.Unlock()
	if len(counter.counts) != total {
		t.Fatalf("published %d distinct posts, want %d", len(counter.counts), total)
	}
	for text, n := range counter.counts {
		if n != 1 {
			t.Fatalf("%q was published %d times", text, n)
		}
	}
	for _, id := range ids {
		if st := a.getPost(id).Status; st != "published" {
			t.Fatalf("post %d: %s", id, st)
		}
	}
}

func TestHealthz(t *testing.T) {
	r := newRig(t)
	resp, err := http.Get(r.srv.URL + "/healthz") //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), `"ok"`) {
		t.Fatalf("%d %s", resp.StatusCode, b)
	}
}

func TestRefuseToStartWithoutMasterKey(t *testing.T) {
	cfg, err := config.Load(func(k string) string {
		if k == "LAZYPOST_DB_PATH" {
			return filepath.Join(t.TempDir(), "x.db")
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.New(context.Background(), cfg, app.Options{Logger: quiet}); err == nil || !strings.Contains(err.Error(), "LAZYPOST_MASTER_KEY") {
		t.Fatalf("expected a master key error, got %v", err)
	}
}

func TestAPIAndMCPRequireToken(t *testing.T) {
	r := newRig(t)
	for _, path := range []string{"/api/v1/channels", "/mcp"} {
		resp, err := http.Post(r.srv.URL+path, "application/json", strings.NewReader("{}")) //nolint:noctx // test
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s without a token: %d", path, resp.StatusCode)
		}
	}
}

// browser is a cookie-keeping HTTP client that does not follow redirects.
func newBrowser(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// reply is a fully read HTTP response (the body is already closed).
type reply struct {
	StatusCode int
	Header     http.Header
	cookies    []*http.Cookie
}

func (r reply) Cookies() []*http.Cookie { return r.cookies }

func browse(t *testing.T, c *http.Client, method, target string, form url.Values) (reply, string) {
	t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(context.Background(), method, target, body)
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return reply{StatusCode: resp.StatusCode, Header: resp.Header, cookies: resp.Cookies()}, string(b)
}

func hiddenValue(t *testing.T, html, name string) string {
	t.Helper()
	marker := `name="` + name + `" value="`
	i := strings.Index(html, marker)
	if i < 0 {
		t.Fatalf("no hidden field %q in:\n%s", name, html)
	}
	rest := html[i+len(marker):]
	return rest[:strings.Index(rest, `"`)]
}

// TestAC2FreshStartLogin: a fresh start with only LAZYPOST_MASTER_KEY and
// LAZYPOST_ADMIN_PASSWORD serves the UI and the login works.
func TestAC2FreshStartLogin(t *testing.T) {
	r := newRig(t)
	c := newBrowser(t)

	// Anonymous visitors are sent to the login page.
	resp, _ := browse(t, c, http.MethodGet, r.srv.URL+"/posts", nil)
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Fatalf("anonymous /posts: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}

	// The login page shows the form (the password came from the environment).
	resp, page := browse(t, c, http.MethodGet, r.srv.URL+"/login", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(page, `name="password"`) {
		t.Fatalf("login page: %d\n%s", resp.StatusCode, page)
	}
	csrf := hiddenValue(t, page, "login_csrf")

	// A wrong password is rejected with the generic message.
	resp, body := browse(t, c, http.MethodPost, r.srv.URL+"/login", url.Values{
		"username": {"admin"}, "password": {"wrong password here"}, "login_csrf": {csrf},
	})
	if resp.StatusCode != http.StatusUnauthorized || !strings.Contains(body, "invalid username or password") {
		t.Fatalf("wrong password: %d %s", resp.StatusCode, body)
	}

	// The right one logs in and sets a hardened session cookie.
	_, page = browse(t, c, http.MethodGet, r.srv.URL+"/login", nil)
	csrf = hiddenValue(t, page, "login_csrf")
	resp, _ = browse(t, c, http.MethodPost, r.srv.URL+"/login", url.Values{
		"username": {"admin"}, "password": {"correct horse battery"}, "login_csrf": {csrf},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login: %d", resp.StatusCode)
	}
	var session *http.Cookie
	for _, ck := range resp.Cookies() {
		if ck.Name == auth.SessionCookieName {
			session = ck
		}
	}
	if session == nil || !session.HttpOnly || session.SameSite != http.SameSiteLaxMode || session.Value == "" {
		t.Fatalf("session cookie: %+v", session)
	}

	// With the session the UI is served and carries a CSRF token for forms.
	resp, ui := browse(t, c, http.MethodGet, r.srv.URL+"/posts", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(ui, "lazypost") || !strings.Contains(ui, `name="csrf-token"`) {
		t.Fatalf("authenticated /posts: %d\n%s", resp.StatusCode, ui)
	}

	// Logging out needs the CSRF token, then the session is gone.
	token := hiddenValue(t, ui, "csrf_token")
	if resp, _ = browse(t, c, http.MethodPost, r.srv.URL+"/logout", url.Values{}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("logout without a CSRF token must be rejected, got %d", resp.StatusCode)
	}
	if resp, _ = browse(t, c, http.MethodPost, r.srv.URL+"/logout", url.Values{"csrf_token": {token}}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("logout: %d", resp.StatusCode)
	}
	if resp, _ = browse(t, c, http.MethodGet, r.srv.URL+"/posts", nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("after logout /posts must redirect to login, got %d", resp.StatusCode)
	}
}

// TestSetupNoticeWithoutAdminPassword: with no password configured the login
// page shows only the setup notice, never a form.
func TestSetupNoticeWithoutAdminPassword(t *testing.T) {
	cfg := testConfig(t, filepath.Join(t.TempDir(), "x.db"), map[string]string{"LAZYPOST_ADMIN_PASSWORD": ""})
	a, err := app.New(context.Background(), cfg, app.Options{Logger: quiet, HashParams: fastHash})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	srv := httptest.NewServer(a.Handler())
	defer srv.Close()
	c := newBrowser(t)
	resp, page := browse(t, c, http.MethodGet, srv.URL+"/login", nil)
	if resp.StatusCode != http.StatusOK || strings.Contains(page, `name="password"`) || !strings.Contains(page, "LAZYPOST_ADMIN_PASSWORD") {
		t.Fatalf("setup notice: %d\n%s", resp.StatusCode, page)
	}
	// And logging in is impossible.
	resp, _ = browse(t, c, http.MethodPost, srv.URL+"/login", url.Values{"username": {"admin"}, "password": {"anything at all"}})
	if resp.StatusCode == http.StatusSeeOther {
		t.Fatal("login must not succeed without a configured password")
	}
}

// TestSecurityHeadersOnEveryResponse: UI, login, API and health all carry the
// browser protections.
func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	r := newRig(t)
	c := newBrowser(t)
	for _, path := range []string{"/login", "/healthz", "/api/v1/openapi.json", "/static/app.css", "/nope"} {
		resp, _ := browse(t, c, http.MethodGet, r.srv.URL+path, nil)
		if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("X-Frame-Options") != "DENY" ||
			!strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'self'") {
			t.Errorf("%s: missing security headers: %v", path, resp.Header)
		}
	}
}

// TestRunReturnsWhenListenFails: if the HTTP listener cannot start (port in
// use), Run must return the error promptly and stop the scheduler and webhook
// workers instead of hanging with background publishing still active.
func TestRunReturnsWhenListenFails(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()

	cfg := testConfig(t, filepath.Join(t.TempDir(), "x.db"), map[string]string{"LAZYPOST_LISTEN": busy.Addr().String()})
	a, err := app.New(context.Background(), cfg, app.Options{Logger: quiet, HashParams: fastHash})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()

	done := make(chan error, 1)
	go func() { done <- a.Run(context.Background()) }() // never canceled: only the bind failure can end it
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "address already in use") {
			t.Fatalf("expected a bind error, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run hangs after the listener failed: background workers were not stopped")
	}
}

// login signs the browser in with the configured admin password, like a person
// would: login page, login_csrf, POST /login. It returns the logged-in client.
func (r *rig) login() *http.Client {
	r.t.Helper()
	c := newBrowser(r.t)
	_, page := browse(r.t, c, http.MethodGet, r.srv.URL+"/login", nil)
	resp, body := browse(r.t, c, http.MethodPost, r.srv.URL+"/login", url.Values{
		"username": {"admin"}, "password": {"correct horse battery"}, "login_csrf": {hiddenValue(r.t, page, "login_csrf")},
	})
	if resp.StatusCode != http.StatusSeeOther {
		r.t.Fatalf("login: %d %s", resp.StatusCode, body)
	}
	return c
}

// TestAC11MCPReviewApprovePublishOnce is the v0.1.1 end-to-end proof: an agent
// schedules a post through MCP, it waits in pending_review (the scheduler
// leaves it alone), a human sees it in the Review queue with the nav badge,
// approving without the CSRF token is refused, approving with the page's token
// releases it, and the dry-run scheduler publishes it exactly once.
func TestAC11MCPReviewApprovePublishOnce(t *testing.T) {
	r := newRig(t)
	if value, found, err := r.app.Service.GetSetting(context.Background(), core.SettingAgentCanApprove); err != nil || !found || value != "false" {
		t.Fatalf("default agent_can_approve = %q (found=%t, err=%v), want false", value, found, err)
	}
	r.rpc(1, "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	at := r.clk.Now().Add(time.Minute).Format(time.RFC3339)
	held := r.tool(2, "schedule_post", map[string]any{
		"text": "an agent wrote this", "channel_ids": []int64{r.x.ID}, "scheduled_at": at,
	})
	id := int64(held["id"].(float64))
	if held["status"] != "pending_review" {
		t.Fatalf("schedule_post status = %v, want pending_review", held["status"])
	}

	// Due time passes, but a held post is never claimed.
	r.clk.Advance(10 * time.Minute)
	if n, err := r.app.Scheduler.Tick(context.Background()); err != nil || n != 0 {
		t.Fatalf("pending_review post was claimed: n=%d err=%v", n, err)
	}
	if n := r.auditCount("publish.ok"); n != 0 {
		t.Fatalf("publish.ok before approval = %d", n)
	}

	// A human logs in and finds it in the queue, with the badge in the nav.
	c := r.login()
	resp, page := browse(t, c, http.MethodGet, r.srv.URL+"/review", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /review: %d", resp.StatusCode)
	}
	for _, want := range []string{"an agent wrote this", fmt.Sprintf("Post #%d", id), `aria-label="1 waiting for review">1</span>`, fmt.Sprintf(`action="/review/%d/approve"`, id)} {
		if !strings.Contains(page, want) {
			t.Fatalf("/review is missing %q:\n%s", want, page)
		}
	}
	approvePath := fmt.Sprintf("/review/%d/approve", id)

	// Without the CSRF token the approval is rejected and nothing changes.
	if resp, _ = browse(t, c, http.MethodPost, r.srv.URL+approvePath, url.Values{}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("approve without csrf: %d, want 403", resp.StatusCode)
	}
	if resp, _ = browse(t, c, http.MethodPost, r.srv.URL+approvePath, url.Values{"csrf_token": {"not-the-token"}}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("approve with a wrong csrf token: %d, want 403", resp.StatusCode)
	}
	if got := r.getPost(id); got.Status != "pending_review" {
		t.Fatalf("post after the rejected approvals: %+v", got)
	}
	if n, err := r.app.Scheduler.Tick(context.Background()); err != nil || n != 0 {
		t.Fatalf("post was claimed after a rejected approval: n=%d err=%v", n, err)
	}

	// With the token from the approve form on the page it is approved.
	form := page[strings.Index(page, fmt.Sprintf(`action="%s"`, approvePath)):]
	token := hiddenValue(t, form, "csrf_token")
	resp, _ = browse(t, c, http.MethodPost, r.srv.URL+approvePath, url.Values{"csrf_token": {token}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/review" {
		t.Fatalf("approve: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if got := r.getPost(id); got.Status != "scheduled" {
		t.Fatalf("post after approval: %+v", got)
	}

	// The scheduler publishes it, once, however often it ticks.
	for i := 0; i < 4; i++ {
		if _, err := r.app.Scheduler.Tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.clk.Advance(time.Minute)
	}
	got := r.getPost(id)
	if got.Status != "published" || len(got.Targets) != 1 || got.Targets[0].ExternalID == "" {
		t.Fatalf("post after approval and ticks: %+v", got)
	}
	if n := r.auditCount("publish.ok"); n != 1 {
		t.Fatalf("publish.ok audit events = %d, want exactly 1", n)
	}
	if n := r.auditCount("post.approved"); n != 1 {
		t.Fatalf("post.approved audit events = %d, want 1", n)
	}

	// A second approval is a conflict and cannot publish again.
	if resp, _ = browse(t, c, http.MethodPost, r.srv.URL+approvePath, url.Values{"csrf_token": {token}}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("second approve: %d, want 409", resp.StatusCode)
	}
	if _, err := r.app.Scheduler.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := r.auditCount("publish.ok"); n != 1 {
		t.Fatalf("publish.ok after the second approve = %d, want still 1", n)
	}
	// The queue is empty again and the badge is gone.
	if _, page = browse(t, c, http.MethodGet, r.srv.URL+"/review", nil); !strings.Contains(page, "Nothing is waiting for review.") || strings.Contains(page, "nav-badge") {
		t.Fatalf("/review after approval:\n%s", page)
	}
}
