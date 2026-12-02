package config

import (
	"encoding/base64"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func validKey() string { return base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))) }

func TestLoadDefaults(t *testing.T) {
	c, err := Load(env(map[string]string{"LAZYPOST_MASTER_KEY": validKey()}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":8080" || c.BaseURL != "http://localhost:8080" || c.MaxAttempts != 5 || c.SchedulerWorkers != 2 {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.DBPath != "data/lazypost.db" || c.MediaDir != "data/media" {
		t.Fatalf("unexpected paths: %q %q", c.DBPath, c.MediaDir)
	}
	if c.MaxUploadBytes != 10<<20 {
		t.Fatalf("MaxUploadBytes = %d", c.MaxUploadBytes)
	}
	if err := c.ValidateForServe(); err != nil {
		t.Fatal(err)
	}
	if c.SecureCookies() {
		t.Fatal("http base URL must not force Secure cookies")
	}
}

func TestLoadWithoutMasterKeyOnlyFailsServe(t *testing.T) {
	c, err := Load(env(nil))
	if err != nil {
		t.Fatalf("Load must succeed without a master key: %v", err)
	}
	if err := c.ValidateForServe(); err == nil || !strings.Contains(err.Error(), "LAZYPOST_MASTER_KEY") {
		t.Fatalf("expected master key error, got %v", err)
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	cases := map[string]map[string]string{
		"bad base64 key":  {"LAZYPOST_MASTER_KEY": "!!!"},
		"short key":       {"LAZYPOST_MASTER_KEY": base64.StdEncoding.EncodeToString([]byte("short"))},
		"bad dry run":     {"LAZYPOST_PUBLISH_DRY_RUN": "maybe"},
		"bad attempts":    {"LAZYPOST_MAX_ATTEMPTS": "0"},
		"bad workers":     {"LAZYPOST_SCHEDULER_WORKERS": "x"},
		"bad interval":    {"LAZYPOST_SCHEDULER_INTERVAL": "10ms"},
		"bad upload size": {"LAZYPOST_MAX_UPLOAD_MB": "-1"},
	}
	for name, m := range cases {
		if _, err := Load(env(m)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestValidateForServe(t *testing.T) {
	base := map[string]string{"LAZYPOST_MASTER_KEY": validKey()}
	bad := map[string]map[string]string{
		"relative base url": {"LAZYPOST_BASE_URL": "localhost:8080"},
		"http media url":    {"LAZYPOST_PUBLIC_MEDIA_BASE_URL": "http://cdn.example.com"},
		"bad log level":     {"LAZYPOST_LOG_LEVEL": "loud"},
	}
	for name, extra := range bad {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for k, v := range extra {
			m[k] = v
		}
		c, err := Load(env(m))
		if err != nil {
			t.Fatalf("%s: Load: %v", name, err)
		}
		if err := c.ValidateForServe(); err == nil {
			t.Errorf("%s: expected ValidateForServe error", name)
		}
	}
	c, _ := Load(env(map[string]string{
		"LAZYPOST_MASTER_KEY": validKey(), "LAZYPOST_BASE_URL": "https://post.example.com/",
		"LAZYPOST_PUBLIC_MEDIA_BASE_URL": "https://cdn.example.com/m/",
	}))
	if err := c.ValidateForServe(); err != nil {
		t.Fatal(err)
	}
	if !c.SecureCookies() || c.BaseURL != "https://post.example.com" || c.PublicMediaBaseURL != "https://cdn.example.com/m" {
		t.Fatalf("normalization failed: %+v", c)
	}
}

func TestSecureCookiesIgnoresSchemeCase(t *testing.T) {
	for base, want := range map[string]bool{
		"https://post.example.com": true, "HTTPS://post.example.com": true, "Https://post.example.com": true,
		"http://localhost:8080": false, "HTTP://localhost:8080": false,
	} {
		c, err := Load(env(map[string]string{"LAZYPOST_BASE_URL": base}))
		if err != nil {
			t.Fatal(err)
		}
		if got := c.SecureCookies(); got != want {
			t.Errorf("SecureCookies(%q) = %v, want %v", base, got, want)
		}
	}
}

func TestValidateForServeRejectsUnknownTimezone(t *testing.T) {
	m := map[string]string{"LAZYPOST_MASTER_KEY": validKey(), "LAZYPOST_DEFAULT_TIMEZONE": "Asia/HoChiMinh"}
	c, err := Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.ValidateForServe(); err == nil || !strings.Contains(err.Error(), "LAZYPOST_DEFAULT_TIMEZONE") {
		t.Fatalf("a typo in the timezone must fail startup, got %v", err)
	}
	m["LAZYPOST_DEFAULT_TIMEZONE"] = "Asia/Ho_Chi_Minh"
	c, _ = Load(env(m))
	if err := c.ValidateForServe(); err != nil {
		t.Fatalf("a valid timezone must pass: %v", err)
	}
}
