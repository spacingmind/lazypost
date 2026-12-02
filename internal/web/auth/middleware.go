package auth

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/config"
	lazypostcrypto "github.com/spacingmind/lazypost/internal/crypto"
)

const (
	// SessionCookieName is the cookie used on plain HTTP.
	SessionCookieName = "lazypost_session"
	// SecureSessionCookieName is the __Host- prefixed name used on HTTPS.
	SecureSessionCookieName = "__Host-lazypost_session"
	// LoginCSRFCookieName holds the double-submit token for the login form.
	LoginCSRFCookieName = "lazypost_login_csrf"

	sessionCookieMaxAge   = 12 * 60 * 60 // matches SessionTTL
	loginCSRFCookieMaxAge = 10 * 60

	// contentSecurityPolicy forbids inline code: all CSS and JS is served
	// from /static, and no template uses inline styles or scripts.
	contentSecurityPolicy = "default-src 'self'; img-src 'self' data: https:; style-src 'self'; " +
		"script-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"
)

type sessionContextKeyType struct{}

var sessionContextKey sessionContextKeyType

// SessionFromContext returns the session installed by RequireSession.
func SessionFromContext(ctx context.Context) (Session, bool) {
	s, ok := ctx.Value(sessionContextKey).(Session)
	return s, ok
}

func withSession(ctx context.Context, s Session) context.Context {
	return context.WithValue(ctx, sessionContextKey, s)
}

func sessionCookieName(cfg *config.Config) string {
	if cfg != nil && cfg.SecureCookies() {
		return SecureSessionCookieName
	}
	return SessionCookieName
}

func newSessionCookie(cfg *config.Config, token string) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // Secure tracks the BaseURL scheme; HTTP dev deployments need it false
		Name:     sessionCookieName(cfg),
		Value:    token,
		Path:     "/",
		MaxAge:   sessionCookieMaxAge,
		HttpOnly: true,
		Secure:   cfg != nil && cfg.SecureCookies(),
		SameSite: http.SameSiteLaxMode,
	}
}

func clearSessionCookie(cfg *config.Config) *http.Cookie {
	c := newSessionCookie(cfg, "") //nolint:gosec // deletion cookie inherits the correctly configured flags
	c.MaxAge = -1
	c.Expires = time.Unix(1, 0).UTC()
	return c
}

func newLoginCSRFCookie(cfg *config.Config, value string) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // Secure tracks the BaseURL scheme; HTTP dev deployments need it false
		Name:     LoginCSRFCookieName,
		Value:    value,
		Path:     "/",
		MaxAge:   loginCSRFCookieMaxAge,
		HttpOnly: true,
		Secure:   cfg != nil && cfg.SecureCookies(),
		SameSite: http.SameSiteLaxMode,
	}
}

func clearLoginCSRFCookie(cfg *config.Config) *http.Cookie {
	c := newLoginCSRFCookie(cfg, "") //nolint:gosec // deletion cookie inherits the correctly configured flags
	c.MaxAge = -1
	c.Expires = time.Unix(1, 0).UTC()
	return c
}

// sessionTokenFromRequest reads only the configured session cookie. The
// client's IP is never taken from X-Forwarded-For; see loginClientIP.
func sessionTokenFromRequest(r *http.Request, cfg *config.Config) string {
	c, err := r.Cookie(sessionCookieName(cfg))
	if err != nil {
		return ""
	}
	return c.Value
}

// RequireSession redirects unauthenticated browser requests to /login with a
// validated, local `next` path. htmx requests get a 401 and an HX-Redirect
// header instead, so the client can replace the page without following a 303.
func (s *Service) RequireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := sessionTokenFromRequest(r, s.cfg)
		if token != "" {
			sess, err := s.Lookup(r.Context(), token)
			if err == nil {
				if sess.Refreshed {
					// The server-side expiry slid forward: slide the browser
					// cookie with it, or it would die 12h after login regardless.
					http.SetCookie(w, newSessionCookie(s.cfg, token))
				}
				next.ServeHTTP(w, r.WithContext(withSession(r.Context(), sess)))
				return
			}
			if !errors.Is(err, ErrNoSession) {
				http.Error(w, "internal server error", http.StatusInternalServerError)
				return
			}
		}
		if isHTMX(r) {
			w.Header().Set("HX-Redirect", "/login")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		target := "/login?next=" + url.QueryEscape(safeRedirect(r.URL.RequestURI()))
		http.Redirect(w, r, target, http.StatusSeeOther)
	})
}

func isHTMX(r *http.Request) bool {
	return strings.TrimSpace(r.Header.Get("HX-Request")) != ""
}

// CSRF protects unsafe methods with a per-session token, accepted either as
// the X-CSRF-Token header (htmx) or the csrf_token form field. When Origin or
// Referer is present it must match the configured BaseURL origin.
func (s *Service) CSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isUnsafeMethod(r.Method) {
			next.ServeHTTP(w, r)
			return
		}
		if !s.sameOrigin(r) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return
		}
		sess, ok := SessionFromContext(r.Context())
		if !ok {
			http.Error(w, "no session", http.StatusForbidden)
			return
		}
		token := r.Header.Get("X-CSRF-Token")
		if token == "" {
			// Reading the form field means parsing the body: bound it first,
			// or a multipart POST without the header could stream gigabytes
			// into memory and temp files before any handler's own limit applies.
			r.Body = http.MaxBytesReader(w, r.Body, s.csrfBodyLimit())
			if err := r.ParseMultipartForm(1 << 20); err != nil && !errors.Is(err, http.ErrNotMultipart) { //nolint:gosec // r.Body is bounded by MaxBytesReader just above (see TestCSRFBoundsBodyWithoutHeader)
				var tooBig *http.MaxBytesError
				if errors.As(err, &tooBig) {
					http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
					return
				}
				http.Error(w, "invalid form", http.StatusBadRequest)
				return
			}
			token = r.PostFormValue("csrf_token") // body only, never the URL query
		}
		if token == "" || !lazypostcrypto.Equal(token, sess.CSRFToken) {
			http.Error(w, "invalid csrf token", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// csrfBodyLimit is the most a CSRF-checked request may send without the
// X-CSRF-Token header: the upload limit plus room for the multipart framing.
func (s *Service) csrfBodyLimit() int64 {
	const overhead = 1 << 20
	if s.cfg != nil && s.cfg.MaxUploadBytes > 0 {
		return s.cfg.MaxUploadBytes + overhead
	}
	return 10<<20 + overhead
}

func isUnsafeMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	default:
		return false
	}
}

// sameOrigin checks Origin, falling back to Referer, against BaseURL. If
// neither header is supplied (e.g. a same-origin curl) the request is allowed;
// the per-session CSRF token is still required.
func (s *Service) sameOrigin(r *http.Request) bool {
	if s.cfg == nil || s.cfg.BaseURL == "" {
		return true
	}
	base, err := url.Parse(s.cfg.BaseURL)
	if err != nil || base.Host == "" {
		return true
	}
	value := r.Header.Get("Origin")
	if value == "" {
		value = r.Header.Get("Referer")
	}
	if value == "" {
		return true
	}
	u, err := url.Parse(value)
	if err != nil || !strings.EqualFold(u.Host, base.Host) {
		return false
	}
	if u.Scheme != "" && !strings.EqualFold(u.Scheme, base.Scheme) {
		return false
	}
	return true
}

// SecurityHeaders sets a conservative, static set of browser protections.
// HSTS is only meaningful (and only sent) for HTTPS deployments.
func (s *Service) SecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if s.cfg != nil && s.cfg.SecureCookies() {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		next.ServeHTTP(w, r)
	})
}

// safeRedirect returns raw only when it is a local path. It rejects scheme
// URLs, protocol-relative paths, backslashes (which browsers treat as slashes)
// and control characters, so it cannot be used as an open redirect.
func safeRedirect(raw string) string {
	if raw == "" {
		return "/"
	}
	for _, c := range raw {
		if c < 0x20 || c == 0x7f || c == '\\' {
			return "/"
		}
	}
	if !strings.HasPrefix(raw, "/") {
		return "/"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" || u.User != nil {
		return "/"
	}
	p := u.Path
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.Contains(p, "\\") {
		return "/"
	}
	return raw
}
