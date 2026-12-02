package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/spacingmind/lazypost/internal/config"
)

// fakeAuth lets tests control authentication and the CSRF token.
type fakeAuth struct{ loggedIn bool }

func (a fakeAuth) RequireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !a.loggedIn {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func (a fakeAuth) CSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.FormValue("csrf_token") != "tok-123" {
			http.Error(w, "csrf", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
func (fakeAuth) CSRFToken(*http.Request) string { return "tok-123" }

func testServer(t *testing.T, loggedIn bool, mut func(*config.Config)) *httptest.Server {
	t.Helper()
	cfg, err := config.Load(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if mut != nil {
		mut(cfg)
	}
	h, err := New(Deps{Cfg: cfg, Auth: fakeAuth{loggedIn: loggedIn}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv
}

// reply is a fully read HTTP response.
type reply struct {
	StatusCode int
	Header     http.Header
}

func get(t *testing.T, srv *httptest.Server, path string) (reply, string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+path, nil)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return reply{StatusCode: resp.StatusCode, Header: resp.Header}, string(b)
}

func TestPagesRequireSession(t *testing.T) {
	srv := testServer(t, false, nil)
	for _, p := range []string{"/posts", "/compose", "/calendar", "/channels", "/settings", "/"} {
		resp, _ := get(t, srv, p)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/login" {
			t.Errorf("%s without a session: %d %s", p, resp.StatusCode, resp.Header.Get("Location"))
		}
	}
	if resp, _ := get(t, srv, "/static/app.css"); resp.StatusCode != http.StatusOK {
		t.Fatalf("static assets must stay public, got %d", resp.StatusCode)
	}
}

func TestLayoutHasNavCSRFAndAssets(t *testing.T) {
	srv := testServer(t, true, nil)
	resp, body := get(t, srv, "/channels")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	for _, want := range []string{
		`<meta name="csrf-token" content="tok-123">`, `src="/static/htmx.min.js"`, `href="/static/app.css"`,
		`<a href="/channels" aria-current="page">Channels</a>`, `action="/logout"`, `name="csrf_token" value="tok-123"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("layout is missing %q", want)
		}
	}
	if strings.Contains(body, "Dry run") {
		t.Error("the dry-run banner must only show in dry-run mode")
	}
	// htmx must not try to inject an inline <style> (blocked by our CSP) or eval.
	if !strings.Contains(body, `name="htmx-config"`) || !strings.Contains(body, `"includeIndicatorStyles":false`) || !strings.Contains(body, `"allowEval":false`) {
		t.Error("layout must configure htmx for the strict CSP")
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("pages must not be cached, got %q", got)
	}
}

func TestDryRunBanner(t *testing.T) {
	srv := testServer(t, true, func(c *config.Config) { c.PublishDryRun = true })
	if _, body := get(t, srv, "/posts"); !strings.Contains(body, "Dry run") {
		t.Fatal("dry-run banner missing")
	}
}

func TestHomeRedirectsToPosts(t *testing.T) {
	srv := testServer(t, true, nil)
	if resp, _ := get(t, srv, "/"); resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/posts" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
}

func TestUnknownPageIs404WithLayout(t *testing.T) {
	srv := testServer(t, true, nil)
	resp, body := get(t, srv, "/no/such/page")
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(body, "Page not found") || !strings.Contains(body, "lazypost") {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
}

func TestHTMXVendoredChecksum(t *testing.T) {
	srv := testServer(t, false, nil)
	_, body := get(t, srv, "/static/htmx.min.js")
	sum := sha256.Sum256([]byte(body))
	if got := hex.EncodeToString(sum[:]); got != "e209dda5c8235479f3166defc7750e1dbcd5a5c1808b7792fc2e6733768fb447" {
		t.Fatalf("vendored htmx changed (sha256 %s); update static/HTMX.md deliberately", got)
	}
}

func TestFlashRoundTrip(t *testing.T) {
	srv := testServer(t, true, nil)
	s := &Server{Deps: Deps{Cfg: srvCfg(t)}}
	rec := httptest.NewRecorder()
	s.setFlash(rec, "ok", `Saved "x" <b>é|%</b>, done; ok`)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].HttpOnly {
		t.Fatalf("cookies: %+v", cookies)
	}
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL+"/channels", nil)
	req.AddCookie(cookies[0])
	resp, err := http.DefaultClient.Do(req) //nolint:bodyclose // closed in the deferred func below
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	// The text is shown, HTML-escaped (never interpreted), and the cookie is cleared.
	if !strings.Contains(string(b), `Saved &#34;x&#34; &lt;b&gt;é|%&lt;/b&gt;, done; ok`) {
		t.Fatalf("flash not rendered/escaped:\n%s", b)
	}
	cleared := false
	for _, c := range resp.Cookies() {
		if c.Name == flashCookie && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("flash cookie must be cleared after display")
	}
}

func srvCfg(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestFmtTimeAndStatusClass(t *testing.T) {
	if got := fmtTime(nil, "UTC"); got != "-" {
		t.Errorf("nil: %q", got)
	}
	if statusClass("published") != "ok" || statusClass("failed") != "bad" || statusClass("scheduled") != "info" || statusClass("draft") != "muted" {
		t.Error("statusClass mapping")
	}
}

// helperServer builds a Server without HTTP routing, to call render helpers directly.
func helperServer(t *testing.T) *Server {
	t.Helper()
	s := &Server{Deps: Deps{Cfg: srvCfg(t), Auth: fakeAuth{loggedIn: true}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}}
	if err := s.loadTemplates(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestServerErrorNeverLeaksDetails(t *testing.T) {
	s := helperServer(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	s.serverError(rec, req, errors.New("secret database path /data/lazypost.db"))
	body := rec.Body.String()
	if rec.Code != http.StatusInternalServerError || strings.Contains(body, "lazypost.db") || !strings.Contains(body, "Something went wrong") {
		t.Fatalf("%d %s", rec.Code, body)
	}
}

func TestUserErrorEscapesMessage(t *testing.T) {
	s := helperServer(t)
	rec := httptest.NewRecorder()
	s.userError(rec, httptest.NewRequest(http.MethodGet, "/x", nil), http.StatusUnprocessableEntity, `bad <script>alert(1)</script>`)
	if rec.Code != http.StatusUnprocessableEntity || strings.Contains(rec.Body.String(), "<script>alert") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestRedirectFlashAndFragment(t *testing.T) {
	s := helperServer(t)
	rec := httptest.NewRecorder()
	s.redirectFlash(rec, httptest.NewRequest(http.MethodPost, "/x", nil), "/channels", "error", "nope")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/channels" || len(rec.Result().Cookies()) != 1 {
		t.Fatalf("%d %v", rec.Code, rec.Header())
	}
	frag := httptest.NewRecorder()
	s.renderFragment(frag, http.StatusOK, "badge", "published")
	if !strings.Contains(frag.Body.String(), `class="badge ok"`) || !strings.Contains(frag.Body.String(), "published") {
		t.Fatalf("fragment: %s", frag.Body.String())
	}
}
