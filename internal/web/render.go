package web

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"
)

// Page is the data every full-page template receives. Data holds the
// page-specific value.
type Page struct {
	Title   string
	Nav     string // which nav entry is active: posts, compose, calendar, review, channels, settings
	CSRF    string
	Flash   *Flash
	DryRun  bool
	BaseURL string
	// ReviewCount is the number of posts waiting for review, shown as a nav
	// badge; ReviewCountLabel is "99+" past the cap. Zero hides the badge.
	ReviewCount      int
	ReviewCountLabel string
	Data             any
}

// Flash is a one-shot message shown after a redirect.
type Flash struct {
	Kind string // ok | error
	Text string
}

const flashCookie = "lazypost_flash"

// setFlash stores a message for the next page view (cookie, 1 minute).
func (s *Server) setFlash(w http.ResponseWriter, kind, text string) {
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure follows the base URL scheme (plain HTTP is allowed for local use)
		Name: flashCookie, Value: kind + "|" + escapeFlash(text), Path: "/", MaxAge: 60,
		HttpOnly: true, Secure: s.Cfg.SecureCookies(), SameSite: http.SameSiteLaxMode,
	})
}

// popFlash reads and clears the pending flash message.
func (s *Server) popFlash(w http.ResponseWriter, r *http.Request) *Flash {
	c, err := r.Cookie(flashCookie)
	if err != nil {
		return nil
	}
	http.SetCookie(w, &http.Cookie{Name: flashCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.Cfg.SecureCookies(), SameSite: http.SameSiteLaxMode}) //nolint:gosec // see setFlash
	kind, text, ok := strings.Cut(c.Value, "|")
	if !ok || (kind != "ok" && kind != "error") {
		return nil
	}
	return &Flash{Kind: kind, Text: unescapeFlash(text)}
}

// Flash text travels in a cookie: query-escape it so the value is cookie-safe.
func escapeFlash(s string) string { return url.QueryEscape(s) }

func unescapeFlash(s string) string {
	out, err := url.QueryUnescape(s)
	if err != nil {
		return ""
	}
	return out
}

// redirectFlash sets a flash message and redirects (303) to the given path.
func (s *Server) redirectFlash(w http.ResponseWriter, r *http.Request, to, kind, text string) {
	s.setFlash(w, kind, text)
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (s *Server) loadTemplates() error {
	funcs := template.FuncMap{
		"fmtTime":     fmtTime,
		"statusClass": statusClass,
		"add":         func(a, b int) int { return a + b },
		"seq": func(n int) []int {
			out := make([]int, n)
			for i := range out {
				out[i] = i
			}
			return out
		},
	}
	entries, err := fs.ReadDir(assets, "templates")
	if err != nil {
		return err
	}
	s.pages = map[string]*template.Template{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || name == "layout.html" || path.Ext(name) != ".html" {
			continue
		}
		t, err := template.New(name).Funcs(funcs).ParseFS(assets, "templates/layout.html", "templates/partials/*.html", "templates/"+name)
		if err != nil {
			return fmt.Errorf("parse template %s: %w", name, err)
		}
		s.pages[name] = t
	}
	frag, err := template.New("fragments").Funcs(funcs).ParseFS(assets, "templates/partials/*.html")
	if err != nil {
		return fmt.Errorf("parse partials: %w", err)
	}
	s.fragments = frag
	return nil
}

// render writes a full page using layout.html and templates/<name>.
func (s *Server) render(w http.ResponseWriter, r *http.Request, status int, name, title, nav string, data any) {
	t, ok := s.pages[name]
	if !ok {
		s.Logger.Error("unknown template", "name", name)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	p := Page{
		Title: title, Nav: nav, CSRF: s.Auth.CSRFToken(r), Flash: s.popFlash(w, r),
		DryRun: s.Cfg.PublishDryRun, BaseURL: s.Cfg.BaseURL, Data: data,
	}
	p.ReviewCount, p.ReviewCountLabel = s.pendingReviewCount(r.Context())
	var buf bytes.Buffer
	if err := t.ExecuteTemplate(&buf, "layout", p); err != nil {
		s.Logger.Error("render failed", "template", name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// renderFragment writes one named template from templates/partials (htmx responses).
func (s *Server) renderFragment(w http.ResponseWriter, status int, name string, data any) {
	var buf bytes.Buffer
	if err := s.fragments.ExecuteTemplate(&buf, name, data); err != nil {
		s.Logger.Error("render fragment failed", "fragment", name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = buf.WriteTo(w)
}

// serverError logs err and shows a generic error page (never the details).
func (s *Server) serverError(w http.ResponseWriter, r *http.Request, err error) {
	s.Logger.Error("web request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	s.render(w, r, http.StatusInternalServerError, "error.html", "Something went wrong", "", "Something went wrong on our side. The details are in the server log.")
}

// userError shows a message for a problem the user can fix.
func (s *Server) userError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	s.render(w, r, status, "error.html", "Cannot do that", "", msg)
}

// fmtTime formats a time in an IANA timezone ("" or unknown = UTC).
func fmtTime(t any, tz string) string {
	var tm time.Time
	switch v := t.(type) {
	case time.Time:
		tm = v
	case *time.Time:
		if v == nil {
			return "-"
		}
		tm = *v
	default:
		return "-"
	}
	if tm.IsZero() {
		return "-"
	}
	if loc, err := time.LoadLocation(tz); err == nil && tz != "" {
		tm = tm.In(loc)
	} else {
		tm = tm.UTC()
	}
	return tm.Format("2 Jan 2006 15:04 MST")
}

// statusClass maps a post/target/channel status to a CSS class.
func statusClass(status string) string {
	switch status {
	case "published", "connected":
		return "ok"
	case "failed", "partially_failed", "needs_reauth", "disconnected", "rejected":
		return "bad"
	case "publishing", "scheduled", "queued", "pending_review":
		return "info"
	default:
		return "muted"
	}
}
