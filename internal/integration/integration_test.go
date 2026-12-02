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
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/app"
	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
	"github.com/spacingmind/lazypost/internal/networks/dryrun"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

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
	a, err := app.New(context.Background(), testConfig(t, dbPath, nil), app.Options{Logger: quiet, Now: clk.Now, Registry: reg})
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
