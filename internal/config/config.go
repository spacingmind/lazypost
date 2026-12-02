// Package config loads lazypost configuration from environment variables.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config is the fully parsed process configuration.
type Config struct {
	Listen        string // LAZYPOST_LISTEN, default ":8080"
	BaseURL       string // LAZYPOST_BASE_URL, default "http://localhost:8080" (no trailing slash)
	DataDir       string // LAZYPOST_DATA_DIR, default "./data"
	DBPath        string // LAZYPOST_DB_PATH, default <DataDir>/lazypost.db
	MediaDir      string // LAZYPOST_MEDIA_DIR, default <DataDir>/media
	DefaultTZ     string // LAZYPOST_DEFAULT_TIMEZONE, default "UTC"
	LogLevel      string // LAZYPOST_LOG_LEVEL: debug|info|warn|error, default "info"
	AdminPassword string // LAZYPOST_ADMIN_PASSWORD (only read at startup, optional)

	// MasterKey is the decoded 32-byte AES-256 key from LAZYPOST_MASTER_KEY.
	MasterKey []byte

	PublicMediaBaseURL string // LAZYPOST_PUBLIC_MEDIA_BASE_URL, optional, no trailing slash
	PublishDryRun      bool   // LAZYPOST_PUBLISH_DRY_RUN
	MaxUploadBytes     int64  // LAZYPOST_MAX_UPLOAD_MB (default 10) * 1 MiB

	SchedulerInterval time.Duration // LAZYPOST_SCHEDULER_INTERVAL, default 5s
	SchedulerWorkers  int           // LAZYPOST_SCHEDULER_WORKERS, default 2
	MaxAttempts       int           // LAZYPOST_MAX_ATTEMPTS, default 5

	XClientID       string // LAZYPOST_X_CLIENT_ID
	XClientSecret   string // LAZYPOST_X_CLIENT_SECRET
	MetaAppID       string // LAZYPOST_META_APP_ID
	MetaAppSecret   string // LAZYPOST_META_APP_SECRET
	MetaGraphAPIVer string // LAZYPOST_META_GRAPH_VERSION, default "v23.0"
}

// Load parses configuration using getenv (usually os.Getenv). It never
// fails because of a missing master key so that commands like `version` and
// `migrate` work; call ValidateForServe before starting the server.
func Load(getenv func(string) string) (*Config, error) {
	str := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	c := &Config{
		Listen:             str("LAZYPOST_LISTEN", ":8080"),
		BaseURL:            strings.TrimRight(str("LAZYPOST_BASE_URL", "http://localhost:8080"), "/"),
		DataDir:            str("LAZYPOST_DATA_DIR", "./data"),
		DefaultTZ:          str("LAZYPOST_DEFAULT_TIMEZONE", "UTC"),
		LogLevel:           strings.ToLower(str("LAZYPOST_LOG_LEVEL", "info")),
		AdminPassword:      getenv("LAZYPOST_ADMIN_PASSWORD"),
		PublicMediaBaseURL: strings.TrimRight(str("LAZYPOST_PUBLIC_MEDIA_BASE_URL", ""), "/"),
		XClientID:          str("LAZYPOST_X_CLIENT_ID", ""),
		XClientSecret:      str("LAZYPOST_X_CLIENT_SECRET", ""),
		MetaAppID:          str("LAZYPOST_META_APP_ID", ""),
		MetaAppSecret:      str("LAZYPOST_META_APP_SECRET", ""),
		MetaGraphAPIVer:    str("LAZYPOST_META_GRAPH_VERSION", "v23.0"),
	}
	c.DBPath = str("LAZYPOST_DB_PATH", filepath.Join(c.DataDir, "lazypost.db"))
	c.MediaDir = str("LAZYPOST_MEDIA_DIR", filepath.Join(c.DataDir, "media"))

	var err error
	if c.PublishDryRun, err = parseBool(getenv("LAZYPOST_PUBLISH_DRY_RUN")); err != nil {
		return nil, fmt.Errorf("LAZYPOST_PUBLISH_DRY_RUN: %w", err)
	}
	mb, err := parseInt(getenv("LAZYPOST_MAX_UPLOAD_MB"), 10)
	if err != nil || mb < 1 {
		return nil, errors.New("LAZYPOST_MAX_UPLOAD_MB must be a positive integer")
	}
	c.MaxUploadBytes = int64(mb) << 20
	if c.SchedulerWorkers, err = parseInt(getenv("LAZYPOST_SCHEDULER_WORKERS"), 2); err != nil || c.SchedulerWorkers < 1 {
		return nil, errors.New("LAZYPOST_SCHEDULER_WORKERS must be a positive integer")
	}
	if c.MaxAttempts, err = parseInt(getenv("LAZYPOST_MAX_ATTEMPTS"), 5); err != nil || c.MaxAttempts < 1 {
		return nil, errors.New("LAZYPOST_MAX_ATTEMPTS must be a positive integer")
	}
	c.SchedulerInterval = 5 * time.Second
	if v := strings.TrimSpace(getenv("LAZYPOST_SCHEDULER_INTERVAL")); v != "" {
		if c.SchedulerInterval, err = time.ParseDuration(v); err != nil || c.SchedulerInterval < 100*time.Millisecond {
			return nil, errors.New("LAZYPOST_SCHEDULER_INTERVAL must be a duration of at least 100ms, e.g. 5s")
		}
	}

	if raw := strings.TrimSpace(getenv("LAZYPOST_MASTER_KEY")); raw != "" {
		key, err := base64.StdEncoding.DecodeString(raw)
		if err != nil {
			return nil, fmt.Errorf("LAZYPOST_MASTER_KEY is not valid base64: %w", err)
		}
		if len(key) != 32 {
			return nil, fmt.Errorf("LAZYPOST_MASTER_KEY must decode to 32 bytes, got %d", len(key))
		}
		c.MasterKey = key
	}
	return c, nil
}

// ValidateForServe checks everything the server needs before it starts.
func (c *Config) ValidateForServe() error {
	if len(c.MasterKey) != 32 {
		return errors.New("LAZYPOST_MASTER_KEY is required (32 random bytes, base64; e.g. `openssl rand -base64 32`)")
	}
	u, err := url.Parse(c.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("LAZYPOST_BASE_URL %q must be an absolute http(s) URL", c.BaseURL)
	}
	if c.PublicMediaBaseURL != "" {
		pu, err := url.Parse(c.PublicMediaBaseURL)
		if err != nil || pu.Scheme != "https" || pu.Host == "" {
			return fmt.Errorf("LAZYPOST_PUBLIC_MEDIA_BASE_URL %q must be an absolute https URL", c.PublicMediaBaseURL)
		}
	}
	if _, err := time.LoadLocation(c.DefaultTZ); err != nil {
		return fmt.Errorf("LAZYPOST_DEFAULT_TIMEZONE %q is not a valid IANA timezone (e.g. UTC, Asia/Ho_Chi_Minh): %w", c.DefaultTZ, err)
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("LAZYPOST_LOG_LEVEL %q must be debug, info, warn or error", c.LogLevel)
	}
	return nil
}

// SecureCookies reports whether session cookies must carry the Secure flag.
func (c *Config) SecureCookies() bool {
	return strings.HasPrefix(strings.ToLower(c.BaseURL), "https://")
}

func parseBool(s string) (bool, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return false, nil
	}
	return strconv.ParseBool(s)
}

func parseInt(s string, def int) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return def, nil
	}
	return strconv.Atoi(s)
}
