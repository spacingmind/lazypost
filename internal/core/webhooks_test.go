package core

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/spacingmind/lazypost/internal/domain"
)

func TestWebhookSecretEncryptedAtRest(t *testing.T) {
	ctx := context.Background()
	e, d, _, _ := newEngine(t)

	wh, secret, err := e.CreateWebhook(ctx, CreateWebhookInput{
		URL:    "https://example.com/hook",
		Events: []string{domain.EventPostCreated, domain.EventPostDeleted},
	})
	if err != nil {
		t.Fatal(err)
	}
	if secret == "" {
		t.Fatal("a secret must be generated when none is given")
	}
	if !wh.Active || len(wh.Events) != 2 {
		t.Fatalf("stored webhook: %+v", wh)
	}

	// The raw column bytes must not contain the secret...
	var rawSecret []byte
	if err := d.QueryRow(`SELECT secret_enc FROM webhooks WHERE id = ?`, wh.ID).Scan(&rawSecret); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawSecret, []byte(secret)) {
		t.Fatal("webhook secret column leaks plaintext")
	}

	// ...but the stored blob opens with the documented associated data.
	if got, err := e.box.Open(rawSecret, "webhook"); err != nil || string(got) != secret {
		t.Fatalf("open secret: %q %v", got, err)
	}

	// An explicit secret is stored (and returned) as given.
	_, mine, err := e.CreateWebhook(ctx, CreateWebhookInput{URL: "https://example.com/two", Secret: "my-own-secret"})
	if err != nil || mine != "my-own-secret" {
		t.Fatalf("explicit secret: %q %v", mine, err)
	}

	// Validation: scheme and event filter.
	_, _, err = e.CreateWebhook(ctx, CreateWebhookInput{URL: "gopher://example.com"})
	var ve *domain.ValidationError
	if !errors.As(err, &ve) || ve.Fields["url"] == "" {
		t.Fatalf("bad url: %v", err)
	}
	_, _, err = e.CreateWebhook(ctx, CreateWebhookInput{URL: "https://example.com/x", Events: []string{"post.exploded"}})
	if !errors.As(err, &ve) || ve.Fields["events"] == "" {
		t.Fatalf("bad events: %v", err)
	}

	// Update and delete.
	upd, err := e.UpdateWebhook(ctx, wh.ID, "https://example.com/next", []string{domain.EventPostPublished}, false)
	if err != nil || upd.Active || upd.Events[0] != domain.EventPostPublished {
		t.Fatalf("update: %+v %v", upd, err)
	}
	if err := e.DeleteWebhook(ctx, wh.ID); err != nil {
		t.Fatal(err)
	}
	list, err := e.ListWebhooks(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list: %+v %v", list, err)
	}
}
