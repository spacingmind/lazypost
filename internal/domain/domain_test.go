package domain

import (
	"errors"
	"fmt"
	"testing"
)

func TestEffectiveText(t *testing.T) {
	o := "override"
	if got := (Target{TextOverride: &o}).EffectiveText("base"); got != "override" {
		t.Fatalf("got %q", got)
	}
	if got := (Target{}).EffectiveText("base"); got != "base" {
		t.Fatalf("got %q", got)
	}
	empty := ""
	if got := (Target{TextOverride: &empty}).EffectiveText("base"); got != "" {
		t.Fatalf("an explicit empty override must win, got %q", got)
	}
}

func TestValidationError(t *testing.T) {
	err := fmt.Errorf("create: %w", NewValidationError("text", "too long"))
	var ve *ValidationError
	if !errors.As(err, &ve) || ve.Fields["text"] != "too long" {
		t.Fatalf("errors.As failed: %v", err)
	}
}

func TestNetworkValid(t *testing.T) {
	if !NetworkX.Valid() || !NetworkInstagram.Valid() || !NetworkFacebookPage.Valid() || Network("tiktok").Valid() {
		t.Fatal("Network.Valid misbehaves")
	}
}

func TestThreadsNetworkValid(t *testing.T) {
	if !NetworkThreads.Valid() {
		t.Fatal("NetworkThreads must be valid")
	}
}
