package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func newHandlers(t *testing.T, e *testEnv) *http.ServeMux {
	t.Helper()
	h, err := NewHandlers(e.svc)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.Mount(mux)
	return mux
}

func setCookies(rec *httptest.ResponseRecorder) []*http.Cookie {
	var out []*http.Cookie
	for _, raw := range rec.Header().Values("Set-Cookie") {
		if c, err := http.ParseSetCookie(raw); err == nil {
			out = append(out, c)
		}
	}
	return out
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func loginCSRF(t *testing.T, mux *http.ServeMux) string {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /login: %d", rec.Code)
	}
	c := findCookie(setCookies(rec), LoginCSRFCookieName)
	if c == nil || c.Value == "" {
		t.Fatal("login page must issue a double-submit cookie")
	}
	return c.Value
}

func postForm(t *testing.T, mux *http.ServeMux, target string, values url.Values, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestSetupNoticeUntilPasswordSet(t *testing.T) {
	e := newTestEnv(t)
	mux := newHandlers(t, e)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /login: %d", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Set LAZYPOST_ADMIN_PASSWORD or run `lazypost admin set-password`") {
		t.Fatalf("setup notice missing: %s", body)
	}
	if strings.Contains(body, "<form") {
		t.Fatal("setup notice must not render a login form")
	}
	if !strings.Contains(body, "/static/auth.css") {
		t.Fatal("page must link the external stylesheet")
	}
	css := httptest.NewRecorder()
	mux.ServeHTTP(css, httptest.NewRequest(http.MethodGet, "/static/auth.css", nil))
	if css.Code != http.StatusOK || !strings.HasPrefix(css.Header().Get("Content-Type"), "text/css") {
		t.Fatalf("CSS: code=%d type=%q", css.Code, css.Header().Get("Content-Type"))
	}

	if err := e.svc.SetPassword(context.Background(), testPassword); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if !strings.Contains(rec.Body.String(), "<form") || strings.Contains(rec.Body.String(), "Set LAZYPOST_ADMIN_PASSWORD") {
		t.Fatalf("login form should appear after password is set: %s", rec.Body.String())
	}
}

func TestLoginRateLimit(t *testing.T) {
	e := newTestEnv(t)
	mux := newHandlers(t, e)
	if err := e.svc.SetPassword(context.Background(), testPassword); err != nil {
		t.Fatal(err)
	}
	csrf := loginCSRF(t, mux)
	cookie := &http.Cookie{Name: LoginCSRFCookieName, Value: csrf}
	bad := url.Values{"username": {adminUsername}, "password": {"wrong password"}, "login_csrf": {csrf}}
	for i := 0; i < loginPerUserLimit; i++ {
		rec := postForm(t, mux, "/login", bad, cookie)
		if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "invalid username or password") {
			t.Fatalf("attempt %d: code=%d body=%s", i+1, rec.Code, rec.Body.String())
		}
	}
	rec := postForm(t, mux, "/login", bad, cookie)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt after limit: got %d, want 429: %s", rec.Code, rec.Body.String())
	}
	secs, err := strconv.Atoi(rec.Header().Get("Retry-After"))
	if err != nil || secs < 1 || secs > int(loginWindow.Seconds()) {
		t.Fatalf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}

	// A successful login resets the (ip, username) counter, but not the
	// per-IP one. The next five failures are allowed again.
	fresh := newTestEnv(t)
	freshMux := newHandlers(t, fresh)
	if err := fresh.svc.SetPassword(context.Background(), testPassword); err != nil {
		t.Fatal(err)
	}
	freshCSRF := loginCSRF(t, freshMux)
	freshCookie := &http.Cookie{Name: LoginCSRFCookieName, Value: freshCSRF}
	for i := 0; i < loginPerUserLimit-2; i++ {
		postForm(t, freshMux, "/login", url.Values{
			"username": {adminUsername}, "password": {"wrong password"}, "login_csrf": {freshCSRF},
		}, freshCookie)
	}
	ok := postForm(t, freshMux, "/login", url.Values{
		"username": {adminUsername}, "password": {testPassword}, "login_csrf": {freshCSRF},
	}, freshCookie)
	if ok.Code != http.StatusSeeOther {
		t.Fatalf("correct password after failures: got %d: %s", ok.Code, ok.Body.String())
	}
	for i := 0; i < loginPerUserLimit; i++ {
		rec := postForm(t, freshMux, "/login", url.Values{
			"username": {adminUsername}, "password": {"wrong password"}, "login_csrf": {freshCSRF},
		}, freshCookie)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("post-reset attempt %d: got %d", i+1, rec.Code)
		}
	}
	rec = postForm(t, freshMux, "/login", url.Values{
		"username": {adminUsername}, "password": {"wrong password"}, "login_csrf": {freshCSRF},
	}, freshCookie)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after reset limit: got %d, want 429", rec.Code)
	}
}

func TestLoginSetsSecureCookieFlags(t *testing.T) {
	for _, https := range []bool{false, true} {
		t.Run(strconv.FormatBool(https), func(t *testing.T) {
			e := newTestEnv(t)
			if https {
				e.cfg.BaseURL = "https://lazypost.example"
			}
			mux := newHandlers(t, e)
			if err := e.svc.SetPassword(context.Background(), testPassword); err != nil {
				t.Fatal(err)
			}
			csrf := loginCSRF(t, mux)
			rec := postForm(t, mux, "/login", url.Values{
				"username": {adminUsername}, "password": {testPassword}, "login_csrf": {csrf},
			}, &http.Cookie{Name: LoginCSRFCookieName, Value: csrf})
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("login: got %d: %s", rec.Code, rec.Body.String())
			}
			sc := findCookie(setCookies(rec), sessionCookieName(e.cfg))
			if sc == nil {
				t.Fatalf("no session cookie; cookies=%v", setCookies(rec))
			}
			if !sc.HttpOnly || sc.SameSite != http.SameSiteLaxMode || sc.Path != "/" || sc.MaxAge != sessionCookieMaxAge {
				t.Fatalf("session cookie flags: %+v", sc)
			}
			if sc.Secure != https {
				t.Fatalf("Secure=%v, want %v", sc.Secure, https)
			}
			if https && sc.Name != SecureSessionCookieName {
				t.Fatalf("https cookie name = %q", sc.Name)
			}
			if lc := findCookie(setCookies(rec), LoginCSRFCookieName); lc == nil || lc.MaxAge >= 0 {
				t.Fatalf("login csrf cookie must be cleared: %+v", lc)
			}
		})
	}
}

func TestLoginCSRFDoubleSubmit(t *testing.T) {
	e := newTestEnv(t)
	mux := newHandlers(t, e)
	if err := e.svc.SetPassword(context.Background(), testPassword); err != nil {
		t.Fatal(err)
	}
	csrf := loginCSRF(t, mux)
	good := url.Values{"username": {adminUsername}, "password": {testPassword}}
	for _, field := range []string{"", "wrong value"} {
		values := url.Values{}
		for k, v := range good {
			values[k] = v
		}
		values.Set("login_csrf", field)
		rec := postForm(t, mux, "/login", values, &http.Cookie{Name: LoginCSRFCookieName, Value: csrf})
		if rec.Code != http.StatusForbidden {
			t.Fatalf("field %q: got %d, want 403", field, rec.Code)
		}
		if findCookie(setCookies(rec), sessionCookieName(e.cfg)) != nil {
			t.Fatal("a CSRF failure must not start a session")
		}
	}
	values := url.Values{}
	for k, v := range good {
		values[k] = v
	}
	values.Set("login_csrf", csrf)
	rec := postForm(t, mux, "/login", values, &http.Cookie{Name: LoginCSRFCookieName, Value: csrf})
	if rec.Code != http.StatusSeeOther || findCookie(setCookies(rec), sessionCookieName(e.cfg)) == nil {
		t.Fatalf("good double-submit: code=%d cookies=%v", rec.Code, setCookies(rec))
	}
}

func TestOpenRedirectBlocked(t *testing.T) {
	e := newTestEnv(t)
	mux := newHandlers(t, e)
	if err := e.svc.SetPassword(context.Background(), testPassword); err != nil {
		t.Fatal(err)
	}
	csrf := loginCSRF(t, mux)
	cookie := &http.Cookie{Name: LoginCSRFCookieName, Value: csrf}
	for _, bad := range []string{"//evil.com", "https://evil.com", `/\evil.com`} {
		rec := postForm(t, mux, "/login", url.Values{
			"username": {adminUsername}, "password": {testPassword},
			"login_csrf": {csrf}, "next": {bad},
		}, cookie)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
			t.Fatalf("next %q: code=%d location=%q", bad, rec.Code, rec.Header().Get("Location"))
		}
		get := httptest.NewRecorder()
		mux.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/login?next="+url.QueryEscape(bad), nil))
		if strings.Contains(get.Body.String(), "evil.com") {
			t.Fatalf("login page echoed unsafe next %q", bad)
		}
	}
	rec := postForm(t, mux, "/login", url.Values{
		"username": {adminUsername}, "password": {testPassword},
		"login_csrf": {csrf}, "next": {"/posts?status=draft"},
	}, cookie)
	if rec.Header().Get("Location") != "/posts?status=draft" {
		t.Fatalf("local next was rejected: %q", rec.Header().Get("Location"))
	}
}

func TestLogoutRequiresCSRFAndClearsSession(t *testing.T) {
	e := newTestEnv(t)
	mux := newHandlers(t, e)
	token, sess := e.login(t)
	cookie := &http.Cookie{Name: sessionCookieName(e.cfg), Value: token}

	rec := postForm(t, mux, "/logout", url.Values{"csrf_token": {"wrong"}}, cookie)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("logout without csrf: got %d, want 403", rec.Code)
	}
	if _, err := e.svc.Lookup(context.Background(), token); err != nil {
		t.Fatalf("rejected logout must not destroy the session: %v", err)
	}

	rec = postForm(t, mux, "/logout", url.Values{"csrf_token": {sess.CSRFToken}}, cookie)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("logout: code=%d location=%q", rec.Code, rec.Header().Get("Location"))
	}
	sc := findCookie(setCookies(rec), sessionCookieName(e.cfg))
	if sc == nil || sc.MaxAge >= 0 {
		t.Fatalf("session cookie must be cleared: %+v", sc)
	}
	if _, err := e.svc.Lookup(context.Background(), token); err == nil {
		t.Fatal("session must be gone after logout")
	}
}
