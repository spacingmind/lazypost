package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/spacingmind/lazypost/internal/core"
	"github.com/spacingmind/lazypost/internal/domain"
)

var (
	tokenPattern  = regexp.MustCompile(`lzp_[A-Za-z0-9_-]{43}`)
	secretPattern = regexp.MustCompile(`whsec_[A-Za-z0-9_-]{43}`)
)

func TestSettingsTokenShownOnce(t *testing.T) {
	srv, env := newRealServer(t, nil)
	resp, body := postForm(t, srv, "/settings/tokens", url.Values{"name": {"CI runner"}})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status %d: %s", resp.StatusCode, body)
	}
	plaintext := tokenPattern.FindString(body)
	if plaintext == "" || !strings.Contains(body, "will not be shown again") {
		t.Fatalf("plaintext not shown once: %s", body)
	}
	_, body = get(t, srv, "/settings")
	if strings.Contains(body, plaintext) {
		t.Fatal("plaintext token was shown on a later GET")
	}
	if !strings.Contains(body, "lzp_") || !strings.Contains(body, "CI runner") || !strings.Contains(body, "…") {
		t.Fatalf("token table is missing the token: %s", body)
	}

	tokens, err := env.Service.ListTokens(context.Background())
	if err != nil || len(tokens) != 1 {
		t.Fatalf("tokens: %d %v", len(tokens), err)
	}
	resp, _ = postForm(t, srv, "/settings/tokens/"+strconv.FormatInt(tokens[0].ID, 10)+"/revoke", nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("revoke status %d", resp.StatusCode)
	}
	tokens, err = env.Service.ListTokens(context.Background())
	if err != nil || len(tokens) != 1 || tokens[0].RevokedAt == nil {
		t.Fatalf("token not revoked: %+v %v", tokens, err)
	}
	_, body = get(t, srv, "/settings")
	if !strings.Contains(body, "revoked") {
		t.Fatal("settings page does not show the revoked status")
	}
}

func TestSettingsWebhookCRUD(t *testing.T) {
	srv, env := newRealServer(t, nil)
	resp, body := postForm(t, srv, "/settings/webhooks", url.Values{
		"url":    {"https://hooks.example.com/events"},
		"events": {"post.created", "post.published"},
	})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status %d: %s", resp.StatusCode, body)
	}
	secret := secretPattern.FindString(body)
	if secret == "" || !strings.Contains(body, "will not be shown again") {
		t.Fatalf("secret not shown once: %s", body)
	}
	_, body = get(t, srv, "/settings")
	if strings.Contains(body, secret) {
		t.Fatal("webhook secret was shown on a later GET")
	}
	for _, want := range []string{
		"https://hooks.example.com/events", "post.created", "post.published",
		"X-Lazypost-Signature", "X-Lazypost-Timestamp", "docs/webhooks.md",
		"/oauth/x/callback", "/oauth/meta/callback",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("settings page missing %q", want)
		}
	}

	webhooks, err := env.Service.ListWebhooks(context.Background())
	if err != nil || len(webhooks) != 1 || !webhooks[0].Active {
		t.Fatalf("webhooks: %+v %v", webhooks, err)
	}
	id := strconv.FormatInt(webhooks[0].ID, 10)
	resp, _ = postForm(t, srv, "/settings/webhooks/"+id+"/toggle", nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("toggle status %d", resp.StatusCode)
	}
	webhooks, _ = env.Service.ListWebhooks(context.Background())
	if webhooks[0].Active {
		t.Fatal("webhook was not disabled")
	}
	resp, _ = postForm(t, srv, "/settings/webhooks/"+id+"/toggle", nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("re-enable status %d", resp.StatusCode)
	}
	webhooks, _ = env.Service.ListWebhooks(context.Background())
	if !webhooks[0].Active {
		t.Fatal("webhook was not re-enabled")
	}

	// SSRF validation errors are shown inline, with the submitted URL intact.
	env.Service.URLValidator = func(string) error { return errors.New("blocked private network") }
	resp, body = postForm(t, srv, "/settings/webhooks", url.Values{
		"url":    {"http://127.0.0.1/hook"},
		"events": {"post.created"},
	})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "blocked private network") || !strings.Contains(body, "http://127.0.0.1/hook") {
		t.Fatalf("SSRF validation: %d %s", resp.StatusCode, body)
	}
	webhooks, _ = env.Service.ListWebhooks(context.Background())
	if len(webhooks) != 1 {
		t.Fatalf("invalid webhook was stored: %d", len(webhooks))
	}
	env.Service.URLValidator = nil

	resp, _ = postForm(t, srv, "/settings/webhooks/"+id+"/delete", nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete status %d", resp.StatusCode)
	}
	webhooks, err = env.Service.ListWebhooks(context.Background())
	if err != nil || len(webhooks) != 0 {
		t.Fatalf("webhook not deleted: %+v %v", webhooks, err)
	}
}

func TestStateChangingRoutesRejectGET(t *testing.T) {
	srv, env := newRealServer(t, nil)
	channel := seedChannel(t, env, "Alpha", domain.NetworkX, domain.ChannelConnected, "UTC", nil)
	tok, _, err := env.Service.CreateToken(context.Background(), "CI")
	if err != nil {
		t.Fatal(err)
	}
	wh, _, err := env.Service.CreateWebhook(context.Background(), core.CreateWebhookInput{URL: "https://hooks.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	paths := []string{
		"/channels/demo",
		"/channels/" + strconv.FormatInt(channel.ID, 10) + "/disconnect",
		"/channels/" + strconv.FormatInt(channel.ID, 10) + "/timezone",
		"/channels/" + strconv.FormatInt(channel.ID, 10) + "/queue",
		"/settings/tokens",
		"/settings/tokens/" + strconv.FormatInt(tok.ID, 10) + "/revoke",
		"/settings/webhooks",
		"/settings/webhooks/" + strconv.FormatInt(wh.ID, 10) + "/toggle",
		"/settings/webhooks/" + strconv.FormatInt(wh.ID, 10) + "/delete",
	}
	for _, path := range paths {
		resp, _ := get(t, srv, path)
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("GET %s: %d, want 405", path, resp.StatusCode)
		}
	}
}
