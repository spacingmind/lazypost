// Package app wires lazypost together from its configuration: database,
// encryption box, services, scheduler, webhook dispatcher and the HTTP
// handlers. Both `lazypost serve` and the integration tests build an App.
package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/spacingmind/lazypost/internal/api"
	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/db"
	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/mcp"
	"github.com/spacingmind/lazypost/internal/networks"
	"github.com/spacingmind/lazypost/internal/networks/dryrun"
	"github.com/spacingmind/lazypost/internal/networks/meta"
	"github.com/spacingmind/lazypost/internal/networks/threads"
	"github.com/spacingmind/lazypost/internal/networks/x"
	"github.com/spacingmind/lazypost/internal/scheduler"
	"github.com/spacingmind/lazypost/internal/ssrf"
	"github.com/spacingmind/lazypost/internal/web"
	"github.com/spacingmind/lazypost/internal/web/auth"
	"github.com/spacingmind/lazypost/internal/webhooks"
)

// Options tweaks the wiring. All fields are optional; production leaves them zero.
type Options struct {
	Logger *slog.Logger
	// Now overrides the scheduler clock (tests).
	Now func() time.Time
	// Registry replaces the network registry (tests).
	Registry *networks.Registry
	// Version is reported by the MCP server.
	Version string
	// HashParams overrides the argon2id parameters (tests use cheap ones).
	HashParams auth.HashParams
	// Mount lets the web layer add routes to the root mux after the core
	// routes (/healthz, /api/v1/, /mcp) are registered.
	Mount func(mux *http.ServeMux, a *App)
}

// App is a fully wired lazypost instance.
type App struct {
	Cfg       *config.Config
	DB        *sql.DB
	Store     *db.Store
	Box       *crypto.Box
	Service   *core.Engine
	Scheduler *scheduler.Scheduler
	Webhooks  *webhooks.Dispatcher
	Auth      *auth.Service
	Registry  networks.Registry
	Logger    *slog.Logger

	handler http.Handler
	closeMu sync.Once
}

// NewLogger builds the process logger for a configured level.
func NewLogger(level string) *slog.Logger {
	var l slog.Level
	switch level {
	case "debug":
		l = slog.LevelDebug
	case "warn":
		l = slog.LevelWarn
	case "error":
		l = slog.LevelError
	default:
		l = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: l}))
}

// New validates cfg, opens and migrates the database and wires everything.
// It refuses to start without a valid LAZYPOST_MASTER_KEY.
func New(ctx context.Context, cfg *config.Config, opts Options) (*App, error) {
	if err := cfg.ValidateForServe(); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = NewLogger(cfg.LogLevel)
	}
	a, err := openCore(ctx, cfg, logger)
	if err != nil {
		return nil, err
	}

	a.Registry = buildRegistry(cfg, logger)
	if opts.Registry != nil {
		a.Registry = *opts.Registry
	}
	a.Webhooks = webhooks.NewDispatcher(webhooks.NewSQLStore(a.DB), a.Box, webhooks.Options{})
	a.Service = core.New(a.Store, a.Box, cfg, a.Webhooks, ssrf.NewFetcher(ssrf.Options{MaxBodyBytes: cfg.MaxUploadBytes}))
	a.Service.URLValidator = ssrf.ValidateURL
	a.Scheduler = scheduler.New(a.Store, a.Box, a.Registry, a.Webhooks, scheduler.Options{
		Interval: cfg.SchedulerInterval, Workers: cfg.SchedulerWorkers, MaxAttempts: cfg.MaxAttempts,
		MediaDir: cfg.MediaDir, PublicMediaBaseURL: cfg.PublicMediaBaseURL,
		Now: opts.Now, Logger: logger,
	})

	a.Auth = auth.New(a.DB, cfg, auth.Options{HashParams: opts.HashParams, Logger: logger})
	if err := a.Auth.BootstrapFromConfig(ctx); err != nil {
		_ = a.Close()
		return nil, err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.healthz)
	mux.Handle("/api/v1/", api.New(a.Service, api.Options{RateLimitPerMinute: api.DefaultRateLimitPerMinute, MaxUploadBytes: cfg.MaxUploadBytes, Logger: logger}))
	mux.Handle("/mcp", mcp.New(a.Service, mcp.Options{BaseURL: cfg.BaseURL, ServerVersion: opts.Version, Logger: logger}))

	handlers, err := auth.NewHandlers(a.Auth)
	if err != nil {
		_ = a.Close()
		return nil, err
	}
	handlers.Mount(mux)
	ui, err := web.New(web.Deps{
		Service: a.Service, Store: a.Store, Box: a.Box, Cfg: cfg, Registry: a.Registry,
		Auth: webAuth{a.Auth}, Logger: logger, Now: opts.Now,
	})
	if err != nil {
		_ = a.Close()
		return nil, err
	}
	mux.Handle("/", ui)
	if opts.Mount != nil {
		opts.Mount(mux, a)
	}
	// Every response, including the API and MCP, carries the security headers.
	a.handler = a.Auth.SecurityHeaders(mux)
	return a, nil
}

// webAuth adapts the auth service to the web UI's Auth interface.
type webAuth struct{ *auth.Service }

func (webAuth) CSRFToken(r *http.Request) string {
	sess, _ := auth.SessionFromContext(r.Context())
	return sess.CSRFToken
}

// OpenService opens just the database and the core service (no scheduler, no
// HTTP). The CLI uses it for token management and similar admin commands.
func OpenService(ctx context.Context, cfg *config.Config) (*core.Engine, func() error, error) {
	if len(cfg.MasterKey) != 32 {
		return nil, nil, errors.New("LAZYPOST_MASTER_KEY is required (32 random bytes, base64; e.g. `openssl rand -base64 32`)")
	}
	a, err := openCore(ctx, cfg, NewLogger(cfg.LogLevel))
	if err != nil {
		return nil, nil, err
	}
	return core.New(a.Store, a.Box, cfg, nil, nil), a.Close, nil
}

func openCore(ctx context.Context, cfg *config.Config, logger *slog.Logger) (*App, error) {
	box, err := crypto.NewBox(cfg.MasterKey)
	if err != nil {
		return nil, err
	}
	d, err := db.Open(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	if _, err := db.Migrate(ctx, d); err != nil {
		_ = d.Close()
		return nil, err
	}
	return &App{Cfg: cfg, DB: d, Store: db.NewStore(d), Box: box, Logger: logger}, nil
}

// buildRegistry selects real network clients, or dry-run publishers.
func buildRegistry(cfg *config.Config, logger *slog.Logger) networks.Registry {
	if cfg.PublishDryRun {
		logger.Warn("LAZYPOST_PUBLISH_DRY_RUN is on: nothing is sent to any network")
		return dryrun.Registry(logger)
	}
	xc := x.New(x.Options{ClientID: cfg.XClientID, ClientSecret: cfg.XClientSecret})
	mc := meta.New(meta.Options{AppID: cfg.MetaAppID, AppSecret: cfg.MetaAppSecret, GraphVersion: cfg.MetaGraphAPIVer})
	tc := threads.New(threads.Options{AppID: cfg.MetaAppID, AppSecret: cfg.MetaAppSecret})
	reg := networks.Registry{
		Publishers: map[domain.Network]networks.Publisher{
			domain.NetworkX:            xc,
			domain.NetworkFacebookPage: meta.NewFacebookPublisher(mc),
			domain.NetworkInstagram:    meta.NewInstagramPublisher(mc),
			domain.NetworkThreads:      tc,
		},
		Connectors: map[domain.Network]networks.Connector{},
	}
	if cfg.XClientID != "" {
		reg.Connectors[domain.NetworkX] = xc
	}
	if cfg.MetaAppID != "" {
		// One Meta login yields Pages and Instagram accounts; the web layer
		// registers it under facebook_page. Threads uses the same app creds
		// with its own OAuth flow and redirect URI.
		reg.Connectors[domain.NetworkFacebookPage] = mc
		reg.Connectors[domain.NetworkThreads] = tc
	}
	return reg
}

// Handler is the root HTTP handler.
func (a *App) Handler() http.Handler { return a.handler }

func (a *App) healthz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if err := a.DB.PingContext(ctx); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status":"unavailable"}` + "\n"))
		return
	}
	_, _ = w.Write([]byte(`{"status":"ok"}` + "\n"))
}

// Run serves HTTP and runs the scheduler and webhook worker until ctx is
// canceled, then shuts everything down gracefully.
func (a *App) Run(ctx context.Context) error {
	srv := &http.Server{
		Addr:              a.Cfg.Listen,
		Handler:           a.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    1 << 20,
	}
	// The workers get their own cancelable context so they also stop when the
	// HTTP listener fails (e.g. the port is in use), not only on a signal.
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); _ = a.Scheduler.Run(runCtx) }()
	go func() { defer wg.Done(); a.Webhooks.Run(runCtx) }()
	go func() { defer wg.Done(); a.purgeSessions(runCtx) }()

	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	a.Logger.Info("lazypost listening", "addr", a.Cfg.Listen, "base_url", a.Cfg.BaseURL, "dry_run", a.Cfg.PublishDryRun)

	var runErr error
	select {
	case <-ctx.Done():
	case runErr = <-errc:
	}
	stop()
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && runErr == nil {
		runErr = err
	}
	wg.Wait() // scheduler finishes in-flight publishes before we close the DB
	if errors.Is(runErr, http.ErrServerClosed) {
		runErr = nil
	}
	return runErr
}

// purgeSessions removes expired browser sessions once an hour.
func (a *App) purgeSessions(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if n, err := a.Auth.PurgeExpired(context.WithoutCancel(ctx)); err != nil {
			a.Logger.Warn("session purge failed", "error", err)
		} else if n > 0 {
			a.Logger.Debug("expired sessions removed", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Close releases the database.
func (a *App) Close() error {
	var err error
	a.closeMu.Do(func() { err = a.DB.Close() })
	if err != nil {
		return fmt.Errorf("close database: %w", err)
	}
	return nil
}
