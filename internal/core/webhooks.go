package core

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/domain"
)

// Webhooks: outbound event receivers. The signing secret is generated when
// empty, returned once, and stored encrypted (associated data "webhook").
// URLs are checked for http(s) here; the full SSRF check is injected later
// through Service.URLValidator.

func (s *Engine) ListWebhooks(ctx context.Context) ([]domain.Webhook, error) {
	return s.store.ListWebhooks(ctx)
}

// CreateWebhook validates the URL and event filter, generates a secret when
// none is given, stores the secret encrypted and returns it once.
func (s *Engine) CreateWebhook(ctx context.Context, in CreateWebhookInput) (domain.Webhook, string, error) {
	fields := map[string]string{}
	u, err := url.Parse(in.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		fields["url"] = "must be an absolute http(s) URL"
	} else if s.URLValidator != nil {
		if err := s.URLValidator(in.URL); err != nil {
			fields["url"] = err.Error()
		}
	}
	events := "*"
	if msg, joined := normalizeEvents(in.Events); msg != "" {
		fields["events"] = msg
	} else {
		events = joined
	}
	if err := validationErr(fields); err != nil {
		return domain.Webhook{}, "", err
	}

	secret := in.Secret
	if secret == "" {
		secret, err = crypto.NewToken("whsec_")
		if err != nil {
			return domain.Webhook{}, "", err
		}
	}
	if s.box == nil {
		return domain.Webhook{}, "", fmt.Errorf("webhook secrets need a crypto box")
	}
	secretEnc, err := s.box.Seal([]byte(secret), "webhook")
	if err != nil {
		return domain.Webhook{}, "", err
	}
	wh, err := s.store.InsertWebhook(ctx, in.URL, secretEnc, events, true)
	if err != nil {
		return domain.Webhook{}, "", err
	}
	return wh, secret, nil
}

func (s *Engine) UpdateWebhook(ctx context.Context, id int64, rawURL string, events []string, active bool) (domain.Webhook, error) {
	fields := map[string]string{}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		fields["url"] = "must be an absolute http(s) URL"
	} else if s.URLValidator != nil {
		if err := s.URLValidator(rawURL); err != nil {
			fields["url"] = err.Error()
		}
	}
	eventsStr := "*"
	if msg, joined := normalizeEvents(events); msg != "" {
		fields["events"] = msg
	} else {
		eventsStr = joined
	}
	if err := validationErr(fields); err != nil {
		return domain.Webhook{}, err
	}
	return s.store.UpdateWebhook(ctx, id, rawURL, eventsStr, active)
}

func (s *Engine) DeleteWebhook(ctx context.Context, id int64) error {
	return s.store.DeleteWebhook(ctx, id)
}

// normalizeEvents validates an event filter and returns its stored form.
// Empty or exactly ["*"] means all events (stored as "*", which is also how a
// stored webhook is read back, so a read-modify-write round-trips); "*" cannot
// be mixed with named events.
func normalizeEvents(events []string) (errMsg, stored string) {
	if len(events) == 0 || (len(events) == 1 && events[0] == "*") {
		return "", "*"
	}
	for _, ev := range events {
		if ev == "*" {
			return `"*" (all events) cannot be combined with named events`, ""
		}
		if !knownEvent(ev) {
			return "unknown event " + ev + " (want one of " + strings.Join(domain.AllEvents, ", ") + ")", ""
		}
	}
	return "", strings.Join(events, ",")
}

func knownEvent(ev string) bool {
	for _, e := range domain.AllEvents {
		if e == ev {
			return true
		}
	}
	return false
}
