package web

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/db/dbtest"
	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

// fakeConnector is an in-memory networks.Connector: no provider is contacted.
type fakeConnector struct {
	mu          sync.Mutex
	pkce        bool
	accounts    []networks.Account
	exchangeErr error

	state, redirectURI, challenge, code, verifier string
	exchangeCalls                                 int
}

func (f *fakeConnector) AuthURL(state, redirectURI, challenge string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state, f.redirectURI, f.challenge = state, redirectURI, challenge
	return "https://provider.example/authorize?state=" + url.QueryEscape(state)
}

func (f *fakeConnector) UsesPKCE() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pkce
}

func (f *fakeConnector) Exchange(_ context.Context, code, redirectURI, verifier string) ([]networks.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.code, f.redirectURI, f.verifier = code, redirectURI, verifier
	f.exchangeCalls++
	return f.accounts, f.exchangeErr
}

type capturedOAuth struct {
	state, redirectURI, challenge, code, verifier string
	exchangeCalls                                 int
}

func (f *fakeConnector) captured() capturedOAuth {
	f.mu.Lock()
	defer f.mu.Unlock()
	return capturedOAuth{f.state, f.redirectURI, f.challenge, f.code, f.verifier, f.exchangeCalls}
}

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type testEnv struct {
	Cfg       *config.Config
	Box       *crypto.Box
	Store     *db.Store
	DB        *sql.DB
	Service   *core.Engine
	Connector *fakeConnector
	Clock     *testClock
}

// newRealServer builds a web server with a real core.Engine on a temp SQLite
// database and a fake connector. No network calls are possible.
func newRealServer(t *testing.T, configure func(*testEnv)) (*httptest.Server, *testEnv) {
	t.Helper()
	cfg, err := config.Load(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	cfg.BaseURL = "http://app.example"
	cfg.DefaultTZ = "UTC"
	cfg.MasterKey = bytes.Repeat([]byte{0x5a}, 32)
	box, err := crypto.NewBox(cfg.MasterKey)
	if err != nil {
		t.Fatal(err)
	}
	st, rawDB := dbtest.OpenDB(t)
	svc := core.New(st, box, cfg, nil, nil)
	clock := &testClock{t: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)}
	env := &testEnv{
		Cfg: cfg, Box: box, Store: st, DB: rawDB, Service: svc, Clock: clock,
		Connector: &fakeConnector{},
	}
	if configure != nil {
		configure(env)
	}
	reg := networks.Registry{Connectors: map[domain.Network]networks.Connector{}}
	if env.Connector != nil {
		reg.Connectors[domain.NetworkX] = env.Connector
		reg.Connectors[domain.NetworkFacebookPage] = env.Connector
		reg.Connectors[domain.NetworkThreads] = env.Connector
	}
	h, err := New(Deps{
		Service: svc, Store: st, Box: box, Cfg: cfg, Registry: reg,
		Auth: fakeAuth{loggedIn: true}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: clock.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, env
}

func postForm(t *testing.T, srv *httptest.Server, path string, values url.Values) (reply, string) {
	t.Helper()
	if values == nil {
		values = url.Values{}
	}
	values.Set("csrf_token", "tok-123")
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, srv.URL+path, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req) //nolint:bodyclose // the body is closed in the deferred func below
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return reply{StatusCode: resp.StatusCode, Header: resp.Header}, string(body)
}

// getFollow follows redirects with a cookie jar, so one-shot flash messages
// can be asserted on the final page.
func getFollow(t *testing.T, srv *httptest.Server, path string) (string, string) {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	resp, err := client.Get(srv.URL + path) //nolint:noctx // test helper uses a local httptest server
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.Request.URL.Path, string(body)
}

func seedChannel(t *testing.T, env *testEnv, name string, network domain.Network, status domain.ChannelStatus, tz string, expiry *time.Time) domain.Channel {
	t.Helper()
	ch, err := env.Store.UpsertChannel(context.Background(), domain.Channel{
		Network: network, DisplayName: name, Handle: "@" + strings.ToLower(name),
		ExternalID: "ext-" + strings.ToLower(name), AvatarURL: "http://insecure.example/avatar.png",
		Status: status, Timezone: tz, TokenExpiresAt: expiry, MetaJSON: "{}",
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if status != domain.ChannelConnected {
		if err := env.Store.SetChannelStatus(context.Background(), ch.ID, status); err != nil {
			t.Fatal(err)
		}
		ch.Status = status
	}
	return ch
}

func TestChannelsPageListsChannelsAndConnectButtons(t *testing.T) {
	srv, env := newRealServer(t, nil)
	expiry := env.Clock.now().Add(48 * time.Hour)
	seedChannel(t, env, "Alpha", domain.NetworkX, domain.ChannelConnected, "Asia/Ho_Chi_Minh", &expiry)
	seedChannel(t, env, "Beta", domain.NetworkFacebookPage, domain.ChannelNeedsReauth, "America/New_York", nil)

	resp, body := get(t, srv, "/channels")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, want := range []string{
		"Alpha", "@alpha", "Beta", "@beta", "X", "Facebook Page", "Asia/Ho_Chi_Minh",
		"connected", "needs_reauth", "Connect X", "Connect Facebook Pages &amp; Instagram",
		"href=\"/channels/1\"", "href=\"/channels/2\"", "Reconnect", strings.ReplaceAll(fmtTime(&expiry, "Asia/Ho_Chi_Minh"), "+", "&#43;"),
	} {
		if !strings.Contains(body, want) {
			t.Errorf("channels page missing %q", want)
		}
	}
}

func TestChannelsPageNeverRendersTokens(t *testing.T) {
	srv, env := newRealServer(t, nil)
	const access = "ACCESS-plaintext-8f21c3"
	const refresh = "REFRESH-plaintext-19ab77"
	accEnc, err := env.Box.SealString(access, "channel-token")
	if err != nil {
		t.Fatal(err)
	}
	refEnc, err := env.Box.SealString(refresh, "channel-refresh")
	if err != nil {
		t.Fatal(err)
	}
	ch, err := env.Store.UpsertChannel(context.Background(), domain.Channel{
		Network: domain.NetworkX, DisplayName: "Token channel", ExternalID: "token-1",
		Status: domain.ChannelConnected, Timezone: "UTC", MetaJSON: "{}",
	}, accEnc, refEnc)
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{"/channels", "/channels/" + strconv.FormatInt(ch.ID, 10)}
	for _, p := range paths {
		_, body := get(t, srv, p)
		for _, leak := range []string{access, refresh, base64.StdEncoding.EncodeToString(accEnc), hex.EncodeToString(accEnc)} {
			if strings.Contains(body, leak) {
				t.Errorf("%s leaked %q", p, leak)
			}
		}
	}
}

func TestConnectDisabledWhenNotConfigured(t *testing.T) {
	srv, _ := newRealServer(t, func(env *testEnv) { env.Connector = nil })
	_, body := get(t, srv, "/channels")
	for _, want := range []string{
		"Connect X", "Connect Facebook Pages &amp; Instagram",
		"LAZYPOST_X_CLIENT_ID", "LAZYPOST_X_CLIENT_SECRET", "docs/x-app.md",
		"LAZYPOST_META_APP_ID", "LAZYPOST_META_APP_SECRET", "docs/meta-app.md",
		"disabled",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing connect hint %q", want)
		}
	}
	for _, link := range []string{`href="/oauth/x/start"`, `href="/oauth/meta/start"`} {
		if strings.Contains(body, link) {
			t.Errorf("unconfigured connector must not link %s", link)
		}
	}
}

func TestDemoChannelOnlyInDryRun(t *testing.T) {
	values := url.Values{"network": {"x"}, "name": {"Demo X"}}
	srv, env := newRealServer(t, nil)
	resp, _ := postForm(t, srv, "/channels/demo", values)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("demo without dry run: %d", resp.StatusCode)
	}
	if chs, err := env.Service.ListChannels(context.Background()); err != nil || len(chs) != 0 {
		t.Fatalf("demo channel created outside dry run: %d %v", len(chs), err)
	}

	dry, dryEnv := newRealServer(t, func(e *testEnv) { e.Cfg.PublishDryRun = true })
	resp, _ = postForm(t, dry, "/channels/demo", values)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/channels" {
		t.Fatalf("demo redirect: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	chs, err := dryEnv.Service.ListChannels(context.Background())
	if err != nil || len(chs) != 1 {
		t.Fatalf("channels: %d %v", len(chs), err)
	}
	if !strings.HasPrefix(chs[0].ExternalID, "demo-x-") || chs[0].Status != domain.ChannelConnected {
		t.Fatalf("bad demo channel: %+v", chs[0])
	}
	acc, ref, _, err := dryEnv.Store.ChannelTokens(context.Background(), chs[0].ID)
	if err != nil || acc != nil || ref != nil {
		t.Fatalf("demo channel must have no tokens: %v %v %v", acc, ref, err)
	}
}

func TestDisconnectChannel(t *testing.T) {
	srv, env := newRealServer(t, nil)
	ch := seedChannel(t, env, "Alpha", domain.NetworkX, domain.ChannelConnected, "UTC", nil)
	resp, _ := postForm(t, srv, "/channels/"+strconv.FormatInt(ch.ID, 10)+"/disconnect", nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status %d", resp.StatusCode)
	}
	got, err := env.Service.GetChannel(context.Background(), ch.ID)
	if err != nil || got.Status != domain.ChannelDisconnected {
		t.Fatalf("status after disconnect: %+v %v", got, err)
	}
}

func TestQueueEditorParsesAndSaves(t *testing.T) {
	srv, env := newRealServer(t, nil)
	ch := seedChannel(t, env, "Alpha", domain.NetworkX, domain.ChannelConnected, "UTC", nil)
	path := "/channels/" + strconv.FormatInt(ch.ID, 10) + "/queue"

	resp, _ := postForm(t, srv, path, url.Values{
		"slot_mon": {"09:00, 15:00"}, "slot_wed": {"07:30"},
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	slots, err := env.Service.GetQueue(context.Background(), ch.ID)
	if err != nil || len(slots) != 3 {
		t.Fatalf("slots: %+v %v", slots, err)
	}
	want := []struct {
		day  time.Weekday
		time string
	}{{time.Monday, "09:00"}, {time.Monday, "15:00"}, {time.Wednesday, "07:30"}}
	for i, w := range want {
		if slots[i].Weekday != w.day || slots[i].TimeOfDay != w.time {
			t.Errorf("slot %d = %v %s", i, slots[i].Weekday, slots[i].TimeOfDay)
		}
	}

	resp, body := postForm(t, srv, path, url.Values{"slot_mon": {"25:00"}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "24h HH:MM") || !strings.Contains(body, "25:00") {
		t.Fatalf("invalid time: %d %s", resp.StatusCode, body)
	}
	resp, body = postForm(t, srv, path, url.Values{"slot_tue": {"09:00,09:00"}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "duplicate slot") || !strings.Contains(body, "09:00,09:00") {
		t.Fatalf("duplicate: %d %s", resp.StatusCode, body)
	}
	slots, err = env.Service.GetQueue(context.Background(), ch.ID)
	if err != nil || len(slots) != 3 {
		t.Fatalf("failed validation changed the queue: %+v %v", slots, err)
	}

	resp, _ = postForm(t, srv, path, url.Values{})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("clear: %d", resp.StatusCode)
	}
	slots, err = env.Service.GetQueue(context.Background(), ch.ID)
	if err != nil || len(slots) != 0 {
		t.Fatalf("queue not cleared: %+v %v", slots, err)
	}
}

func TestTimezoneFormValidation(t *testing.T) {
	srv, env := newRealServer(t, nil)
	ch := seedChannel(t, env, "Alpha", domain.NetworkX, domain.ChannelConnected, "UTC", nil)
	path := "/channels/" + strconv.FormatInt(ch.ID, 10) + "/timezone"

	resp, _ := postForm(t, srv, path, url.Values{"timezone": {"Asia/Ho_Chi_Minh"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	got, err := env.Service.GetChannel(context.Background(), ch.ID)
	if err != nil || got.Timezone != "Asia/Ho_Chi_Minh" {
		t.Fatalf("timezone: %+v %v", got, err)
	}

	resp, body := postForm(t, srv, path, url.Values{"timezone": {"Not/AZone"}})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "not a valid IANA timezone") || !strings.Contains(body, "Not/AZone") {
		t.Fatalf("invalid timezone: %d %s", resp.StatusCode, body)
	}
	got, _ = env.Service.GetChannel(context.Background(), ch.ID)
	if got.Timezone != "Asia/Ho_Chi_Minh" {
		t.Fatalf("invalid timezone was stored: %s", got.Timezone)
	}

	resp, _ = postForm(t, srv, path, url.Values{"timezone_preset": {"Europe/London"}})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("preset: %d", resp.StatusCode)
	}
	got, _ = env.Service.GetChannel(context.Background(), ch.ID)
	if got.Timezone != "Europe/London" {
		t.Fatalf("preset not stored: %s", got.Timezone)
	}
}

func TestTemplatesEscapeUserContent(t *testing.T) {
	srv, env := newRealServer(t, nil)
	ch := seedChannel(t, env, "<script>alert(1)</script>", domain.NetworkX, domain.ChannelConnected, "UTC", nil)
	const raw = "<script>alert(1)</script>"
	for _, p := range []string{"/channels", "/channels/" + strconv.FormatInt(ch.ID, 10)} {
		_, body := get(t, srv, p)
		if !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") || strings.Contains(body, raw) {
			t.Errorf("%s did not escape user content: %s", p, body)
		}
	}
}

// inputValue extracts the value attribute of the named text input.
func inputValue(t *testing.T, html, name string) string {
	t.Helper()
	marker := `name="` + name + `" value="`
	i := strings.Index(html, marker)
	if i < 0 {
		t.Fatalf("no input %q in the page", name)
	}
	rest := html[i+len(marker):]
	return rest[:strings.Index(rest, `"`)]
}

// TestQueueEditorIsPrefilledAndSaveRoundTrips: opening the channel page shows
// the stored slots in the editor, so saving after changing one day keeps the
// others (an empty editor used to wipe the whole queue on save).
func TestQueueEditorIsPrefilledAndSaveRoundTrips(t *testing.T) {
	srv, env := newRealServer(t, nil)
	ch := seedChannel(t, env, "Alpha", domain.NetworkX, domain.ChannelConnected, "UTC", nil)
	id := strconv.FormatInt(ch.ID, 10)
	if resp, _ := postForm(t, srv, "/channels/"+id+"/queue", url.Values{
		"slot_mon": {"09:00, 15:00"}, "slot_tue": {"09:00, 15:00"}, "slot_fri": {"12:30"},
	}); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("setup: %d", resp.StatusCode)
	}

	_, page := getFollow(t, srv, "/channels/"+id)
	for key, want := range map[string]string{"mon": "09:00, 15:00", "tue": "09:00, 15:00", "fri": "12:30", "sat": ""} {
		if got := inputValue(t, page, "slot_"+key); got != want {
			t.Errorf("slot_%s is prefilled with %q, want %q", key, got, want)
		}
	}

	// Submit the page as the browser would after adding only a Saturday slot.
	form := url.Values{}
	for _, key := range []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"} {
		form.Set("slot_"+key, inputValue(t, page, "slot_"+key))
	}
	form.Set("slot_sat", "10:00")
	if resp, _ := postForm(t, srv, "/channels/"+id+"/queue", form); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	slots, err := env.Service.GetQueue(context.Background(), ch.ID)
	if err != nil || len(slots) != 6 { // mon x2, tue x2, fri, sat
		t.Fatalf("saving from the prefilled editor must keep the other days: %+v %v", slots, err)
	}

	// A failed timezone change re-renders the page with the queue still prefilled.
	resp, bad := postForm(t, srv, "/channels/"+id+"/timezone", url.Values{"timezone": {"Mars/Olympus"}})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid timezone: %d", resp.StatusCode)
	}
	if got := inputValue(t, bad, "slot_fri"); got != "12:30" {
		t.Fatalf("the error page must keep the queue editor prefilled, got %q", got)
	}
}
