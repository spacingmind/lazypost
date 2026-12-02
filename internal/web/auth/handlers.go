package auth

import (
	"bytes"
	"embed"
	"encoding/base64"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"time"

	lazypostcrypto "github.com/spacingmind/lazypost/internal/crypto"
)

//go:embed templates/*.html static/auth.css
var assets embed.FS

const maxLoginBodyBytes = 1 << 20

// Handlers serves the login and logout endpoints and the auth stylesheet.
type Handlers struct {
	svc     *Service
	tmpl    *template.Template
	css     []byte
	limiter *loginLimiter
}

// NewHandlers parses the embedded templates and stylesheet.
func NewHandlers(svc *Service) (*Handlers, error) {
	tmpl, err := template.ParseFS(assets, "templates/*.html")
	if err != nil {
		return nil, fmt.Errorf("auth: parse templates: %w", err)
	}
	css, err := assets.ReadFile("static/auth.css")
	if err != nil {
		return nil, fmt.Errorf("auth: read stylesheet: %w", err)
	}
	return &Handlers{svc: svc, tmpl: tmpl, css: css, limiter: newLoginLimiter(svc.now)}, nil
}

// Mount registers the auth routes on mux. Security headers, session checks
// and CSRF validation are wired here so each endpoint is safe on its own.
func (h *Handlers) Mount(mux *http.ServeMux) {
	sec := h.svc.SecurityHeaders
	mux.Handle("GET /login", sec(http.HandlerFunc(h.loginGET)))
	mux.Handle("POST /login", sec(http.HandlerFunc(h.loginPOST)))
	mux.Handle("POST /logout", sec(h.svc.RequireSession(h.svc.CSRF(http.HandlerFunc(h.logoutPOST)))))
	mux.Handle("GET /static/auth.css", sec(http.HandlerFunc(h.serveCSS)))
}

func (h *Handlers) serveCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write(h.css)
}

type loginPage struct {
	SetupNotice bool
	Error       string
	Next        string
	CSRF        string
}

func (h *Handlers) renderLogin(w http.ResponseWriter, status int, page loginPage) {
	var buf bytes.Buffer
	if err := h.tmpl.ExecuteTemplate(&buf, "login.html", page); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

func (h *Handlers) loginGET(w http.ResponseWriter, r *http.Request) {
	has, err := h.svc.HasPassword(r.Context())
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if !has {
		// No form at all: until a password exists there is nothing to log in to.
		h.renderLogin(w, http.StatusOK, loginPage{SetupNotice: true})
		return
	}
	h.renderLogin(w, http.StatusOK, loginPage{
		Next: safeRedirect(r.URL.Query().Get("next")),
		CSRF: h.loginCSRF(w, r),
	})
}

// loginCSRF reuses a valid double-submit cookie or issues a new one.
func (h *Handlers) loginCSRF(w http.ResponseWriter, r *http.Request) string {
	if c, err := r.Cookie(LoginCSRFCookieName); err == nil && validToken(c.Value) {
		return c.Value
	}
	token, err := NewRandomToken()
	if err != nil {
		return ""
	}
	http.SetCookie(w, newLoginCSRFCookie(h.svc.cfg, token))
	return token
}

func validToken(s string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil && len(raw) == 32
}

func (h *Handlers) loginPOST(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxLoginBodyBytes)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	username := r.PostFormValue("username")
	password := r.PostFormValue("password")
	ip := loginClientIP(r)
	if retryAfter, ok := h.limiter.allowed(ip, username); !ok {
		secs := (retryAfter + time.Second - 1) / time.Second
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.FormatInt(int64(secs), 10))
		http.Error(w, "too many login attempts", http.StatusTooManyRequests)
		return
	}

	// Double-submit check: the hidden field must match the HttpOnly cookie.
	cookie, cookieErr := r.Cookie(LoginCSRFCookieName)
	field := r.PostFormValue("login_csrf")
	if field == "" {
		field = r.PostFormValue("csrf_token")
	}
	if cookieErr != nil || !validToken(cookie.Value) || field == "" || !lazypostcrypto.Equal(field, cookie.Value) {
		h.limiter.fail(ip, username)
		http.Error(w, "invalid login token", http.StatusForbidden)
		return
	}

	next := safeRedirect(r.PostFormValue("next"))
	token, _, err := h.svc.Login(r.Context(), username, password)
	if err != nil {
		if !errors.Is(err, ErrInvalidCredentials) {
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		h.limiter.fail(ip, username)
		h.renderLogin(w, http.StatusUnauthorized, loginPage{
			Next:  next,
			Error: "invalid username or password",
			CSRF:  h.loginCSRF(w, r),
		})
		return
	}
	h.limiter.reset(ip, username)
	http.SetCookie(w, newSessionCookie(h.svc.cfg, token))
	http.SetCookie(w, clearLoginCSRFCookie(h.svc.cfg))
	http.Redirect(w, r, next, http.StatusSeeOther) //nolint:gosec // next is validated by safeRedirect
}

func (h *Handlers) logoutPOST(w http.ResponseWriter, r *http.Request) {
	if err := h.svc.Logout(r.Context(), sessionTokenFromRequest(r, h.svc.cfg)); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, clearSessionCookie(h.svc.cfg))
	if isHTMX(r) {
		w.Header().Set("HX-Redirect", "/login")
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
