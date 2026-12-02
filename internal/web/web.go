// Package web is the server-rendered web UI: html/template pages enhanced with
// htmx, served from the same binary. Authentication, sessions, CSRF and
// security headers come from the Auth dependency (internal/web/auth adapts to it).
//
// Layout: web.go (server, routing), render.go (templates, flash, helpers),
// one file per page group (channels.go, oauth.go, settings.go, composer.go,
// posts.go, calendar.go) each registering its routes in a registerXxx method,
// templates/ (layout.html, partials/, one <page>.html per page) and static/.
package web

import (
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"time"

	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/networks"
)

//go:embed templates static
var assets embed.FS

// Auth is what the UI needs from the authentication layer.
type Auth interface {
	// RequireSession redirects anonymous browsers to /login (401 for htmx).
	RequireSession(next http.Handler) http.Handler
	// CSRF rejects unsafe requests without a valid per-session CSRF token
	// (form field csrf_token or header X-CSRF-Token).
	CSRF(next http.Handler) http.Handler
	// CSRFToken returns the CSRF token of the request's session ("" if none).
	CSRFToken(r *http.Request) string
}

// Deps are the collaborators of the UI.
type Deps struct {
	Service  core.Service
	Store    *db.Store // for pieces that are not part of core.Service (OAuth states, channel upsert)
	Box      *crypto.Box
	Cfg      *config.Config
	Registry networks.Registry
	Auth     Auth
	Logger   *slog.Logger
	Now      func() time.Time
}

// Server renders the UI.
type Server struct {
	Deps
	pages     map[string]*template.Template
	fragments *template.Template
}

// New builds the UI handler: /static/ is public, every other route requires a
// session and, for unsafe methods, a CSRF token.
func New(d Deps) (http.Handler, error) {
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	s := &Server{Deps: d}
	if err := s.loadTemplates(); err != nil {
		return nil, err
	}

	pages := http.NewServeMux()
	pages.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/posts", http.StatusSeeOther)
	})
	s.registerChannels(pages)
	s.registerOAuth(pages)
	s.registerSettings(pages)
	s.registerComposer(pages)
	s.registerPosts(pages)
	s.registerCalendar(pages)
	s.registerReview(pages)
	pages.HandleFunc("/", s.notFound)

	static, err := fs.Sub(assets, "static")
	if err != nil {
		return nil, fmt.Errorf("static assets: %w", err)
	}
	root := http.NewServeMux()
	root.Handle("GET /static/", http.StripPrefix("/static/", staticHandler(http.FileServerFS(static))))
	root.Handle("/", d.Auth.RequireSession(d.Auth.CSRF(pages)))
	return root, nil
}

// staticHandler serves embedded assets with a modest cache lifetime.
func staticHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, http.StatusNotFound, "notfound.html", "Not found", "", nil)
}
