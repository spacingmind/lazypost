package auth

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const testPassword = "a-long-enough-password"

func (e *testEnv) login(t *testing.T) (string, Session) {
	t.Helper()
	ctx := context.Background()
	has, err := e.svc.HasPassword(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !has {
		if err := e.svc.SetPassword(ctx, testPassword); err != nil {
			t.Fatal(err)
		}
	}
	token, sess, err := e.svc.Login(ctx, adminUsername, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	return token, sess
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}

func TestCSRFRejectsMissingToken(t *testing.T) {
	e := newTestEnv(t)
	token, _ := e.login(t)
	h := e.svc.RequireSession(e.svc.CSRF(okHandler()))
	for _, body := range []string{"", "csrf_token=wrong", "csrf_token="} {
		req := httptest.NewRequest(http.MethodPost, "/logout", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.AddCookie(&http.Cookie{Name: sessionCookieName(e.cfg), Value: token})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("body %q: got %d, want 403", body, rec.Code)
		}
	}
	// A wrong header token is rejected too.
	req := httptest.NewRequest(http.MethodPost, "/logout", nil)
	req.Header.Set("X-CSRF-Token", "wrong")
	req.AddCookie(&http.Cookie{Name: sessionCookieName(e.cfg), Value: token})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("wrong header token: got %d, want 403", rec.Code)
	}
}

func TestCSRFAcceptsHeaderToken(t *testing.T) {
	e := newTestEnv(t)
	token, sess := e.login(t)
	h := e.svc.RequireSession(e.svc.CSRF(okHandler()))
	for _, tc := range []struct {
		name  string
		setup func(*http.Request)
	}{
		{"header", func(r *http.Request) { r.Header.Set("X-CSRF-Token", sess.CSRFToken) }},
		{"form", func(r *http.Request) {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			r.Body = io.NopCloser(strings.NewReader("csrf_token=" + url.QueryEscape(sess.CSRFToken)))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/logout", nil)
			req.AddCookie(&http.Cookie{Name: sessionCookieName(e.cfg), Value: token})
			tc.setup(req)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("got %d, want 200: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestCSRFRejectsCrossOrigin(t *testing.T) {
	e := newTestEnv(t)
	token, sess := e.login(t)
	h := e.svc.RequireSession(e.svc.CSRF(okHandler()))
	for _, tc := range []struct {
		name   string
		origin string
		refer  string
	}{
		{"cross origin", "https://evil.example", ""},
		{"cross referer", "", "https://evil.example/path"},
		{"wrong scheme", "http://localhost:8080", ""}, // cfg is https below
	} {
		t.Run(tc.name, func(t *testing.T) {
			e.cfg.BaseURL = "https://localhost:8443"
			req := httptest.NewRequest(http.MethodPost, "/logout", nil)
			req.Header.Set("X-CSRF-Token", sess.CSRFToken)
			req.Header.Set("Origin", tc.origin)
			req.Header.Set("Referer", tc.refer)
			req.AddCookie(&http.Cookie{Name: sessionCookieName(e.cfg), Value: token})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("got %d, want 403: %s", rec.Code, rec.Body.String())
			}
		})
	}
	// A matching origin is accepted.
	e.cfg.BaseURL = "https://localhost:8443"
	req := httptest.NewRequest(http.MethodPost, "/logout", nil)
	req.Header.Set("X-CSRF-Token", sess.CSRFToken)
	req.Header.Set("Origin", "https://localhost:8443")
	req.AddCookie(&http.Cookie{Name: sessionCookieName(e.cfg), Value: token})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("matching origin: got %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestRequireSessionRedirectsAndHTMX401(t *testing.T) {
	e := newTestEnv(t)
	seen := false
	h := e.svc.RequireSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sess, ok := SessionFromContext(r.Context())
		seen = ok && sess.Username == adminUsername
		w.WriteHeader(http.StatusOK)
	}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/posts?status=draft", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("browser redirect: got %d, want 303", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("Location"), "/login?next=") {
		t.Fatalf("unexpected redirect target %q", rec.Header().Get("Location"))
	}
	if !strings.Contains(rec.Header().Get("Location"), "next=%2Fposts%3Fstatus%3Ddraft") {
		t.Fatalf("next path not preserved: %q", rec.Header().Get("Location"))
	}

	req := httptest.NewRequest(http.MethodGet, "/posts", nil)
	req.Header.Set("HX-Request", "true")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("HX-Redirect") != "/login" {
		t.Fatalf("htmx: code=%d redirect=%q", rec.Code, rec.Header().Get("HX-Redirect"))
	}

	token, _ := e.login(t)
	req = httptest.NewRequest(http.MethodGet, "/posts", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName(e.cfg), Value: token})
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !seen {
		t.Fatalf("authenticated request: code=%d context=%v", rec.Code, seen)
	}
}

func TestSecurityHeaders(t *testing.T) {
	e := newTestEnv(t)
	h := e.svc.SecurityHeaders(okHandler())
	check := func(t *testing.T, https bool) {
		t.Helper()
		if https {
			e.cfg.BaseURL = "https://lazypost.example"
		} else {
			e.cfg.BaseURL = "http://lazypost.example"
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		got := rec.Header()
		if v := got.Get("Content-Security-Policy"); v != contentSecurityPolicy {
			t.Fatalf("CSP = %q", v)
		}
		if got.Get("X-Frame-Options") != "DENY" || got.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("missing frame/sniff headers: %v", got)
		}
		if got.Get("Referrer-Policy") != "same-origin" || got.Get("Permissions-Policy") == "" {
			t.Fatalf("missing referrer/permissions headers: %v", got)
		}
		hsts := got.Get("Strict-Transport-Security")
		if !https && hsts != "" {
			t.Fatalf("HSTS must not be sent over http: %q", hsts)
		}
		if https && !strings.Contains(hsts, "max-age=") {
			t.Fatalf("HSTS missing over https: %q", hsts)
		}
	}
	check(t, false)
	check(t, true)
}

func TestSafeRedirectAndCookieFlags(t *testing.T) {
	for _, bad := range []string{"//evil.com", "https://evil.com", `/\\evil.com`, "/%2f%2fevil.com", `/\evil.com`, "javascript:alert(1)"} {
		if got := safeRedirect(bad); got != "/" {
			t.Fatalf("safeRedirect(%q) = %q, want /", bad, got)
		}
	}
	if got := safeRedirect("/posts?status=draft"); got != "/posts?status=draft" {
		t.Fatalf("local path rejected: %q", got)
	}
	e := newTestEnv(t)
	c := newSessionCookie(e.cfg, "tok")
	if c.Name != SessionCookieName || !c.HttpOnly || c.Secure || c.SameSite != http.SameSiteLaxMode || c.MaxAge != sessionCookieMaxAge || c.Path != "/" {
		t.Fatalf("http cookie flags: %+v", c)
	}
	e.cfg.BaseURL = "https://lazypost.example"
	c = newSessionCookie(e.cfg, "tok")
	if c.Name != SecureSessionCookieName || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Fatalf("https cookie flags: %+v", c)
	}
}

// countingBody is a valid multipart body whose single file part is n bytes
// long; it records how many bytes the server consumed.
type countingBody struct {
	prefix []byte
	suffix []byte
	n      int64 // file bytes
	pos    int64 // bytes served so far
}

func newCountingBody(n int64) *countingBody {
	return &countingBody{
		prefix: []byte("--xxxx\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.bin\"\r\nContent-Type: application/octet-stream\r\n\r\n"),
		suffix: []byte("\r\n--xxxx--\r\n"),
		n:      n,
	}
}

func (b *countingBody) Read(p []byte) (int, error) {
	total := int64(len(b.prefix)) + b.n + int64(len(b.suffix))
	if b.pos >= total {
		return 0, io.EOF
	}
	k := 0
	for k < len(p) && b.pos < total {
		switch {
		case b.pos < int64(len(b.prefix)):
			p[k] = b.prefix[b.pos]
		case b.pos < int64(len(b.prefix))+b.n:
			p[k] = 'x'
		default:
			p[k] = b.suffix[b.pos-int64(len(b.prefix))-b.n]
		}
		k++
		b.pos++
	}
	return k, nil
}

// TestCSRFBoundsBodyWithoutHeader: a multipart POST without X-CSRF-Token must
// not make the middleware buffer an unbounded body (RAM and temp files).
func TestCSRFBoundsBodyWithoutHeader(t *testing.T) {
	e := newTestEnv(t)
	e.cfg.MaxUploadBytes = 1 << 20 // 1 MiB limit (+1 MiB framing allowance)
	token, _ := e.login(t)
	called := false
	h := e.svc.RequireSession(e.svc.CSRF(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called = true })))

	body := newCountingBody(64 << 20)
	req := httptest.NewRequest(http.MethodPost, "/compose/media", body)
	req.Header.Set("Content-Type", "multipart/form-data; boundary=xxxx")
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: token})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if called {
		t.Fatal("an oversized request without a CSRF token must never reach the handler")
	}
	if rec.Code != http.StatusRequestEntityTooLarge && rec.Code != http.StatusForbidden && rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d", rec.Code)
	}
	if body.pos > 3<<20 {
		t.Fatalf("the middleware consumed %d MiB of a 64 MiB body; it must stop at the limit", body.pos>>20)
	}
}

// TestCSRFIgnoresTokenInURLQuery: only the body (or header) carries the token.
func TestCSRFIgnoresTokenInURLQuery(t *testing.T) {
	e := newTestEnv(t)
	token, sess := e.login(t)
	h := e.svc.RequireSession(e.svc.CSRF(okHandler()))
	req := httptest.NewRequest(http.MethodPost, "/logout?csrf_token="+url.QueryEscape(sess.CSRFToken), strings.NewReader(""))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: token})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("a token in the URL must not be accepted, got %d", rec.Code)
	}
}

// TestSlidingSessionRefreshesCookie: when the server-side expiry slides, the
// browser cookie is re-issued with a full Max-Age; inside the refresh interval
// it is not re-sent.
func TestSlidingSessionRefreshesCookie(t *testing.T) {
	e := newTestEnv(t)
	token, _ := e.login(t)
	h := e.svc.RequireSession(okHandler())
	hit := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/posts", nil)
		req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: token})
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if cs := hit().Result().Cookies(); len(cs) != 0 {
		t.Fatalf("no cookie refresh expected right after login, got %+v", cs)
	}
	e.clk.Advance(2 * time.Minute)
	cs := hit().Result().Cookies()
	if len(cs) != 1 || cs[0].Name != SessionCookieName || cs[0].Value != token || cs[0].MaxAge != sessionCookieMaxAge || !cs[0].HttpOnly {
		t.Fatalf("cookie must be re-issued with a fresh Max-Age: %+v", cs)
	}
	e.clk.Advance(10 * time.Second)
	if cs := hit().Result().Cookies(); len(cs) != 0 {
		t.Fatalf("no refresh inside the minimum interval, got %+v", cs)
	}
}
