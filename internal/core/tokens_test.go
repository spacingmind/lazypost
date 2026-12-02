package core

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/domain"
)

func TestTokenHashOnlyStored(t *testing.T) {
	ctx := context.Background()
	e, d, _, _ := newEngine(t)

	tok, plaintext, err := e.CreateToken(ctx, "ci-token")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(plaintext, "lzp_") || len(plaintext) < 40 {
		t.Fatalf("plaintext shape: %q", plaintext)
	}
	if tok.Prefix != plaintext[:8] {
		t.Fatalf("prefix: %q vs %q", tok.Prefix, plaintext[:8])
	}

	// No column of api_tokens may contain the plaintext (or anything derived
	// but the intended hash).
	rows, err := d.Query(`SELECT name, token_prefix, token_hash FROM api_tokens`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var name, prefix, hash string
		if err := rows.Scan(&name, &prefix, &hash); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(name, plaintext) || strings.Contains(prefix, plaintext) || strings.Contains(hash, plaintext) {
			t.Fatal("plaintext leaked into a column")
		}
		if hash != crypto.HashToken(plaintext) {
			t.Fatalf("stored hash is not sha256(plaintext): %q", hash)
		}
	}

	// The full token authenticates; the display prefix alone must not.
	if _, err := e.AuthenticateToken(ctx, plaintext); err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	if _, err := e.AuthenticateToken(ctx, tok.Prefix); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("prefix must not authenticate: %v", err)
	}
}

func TestAuthenticateTokenRevoked(t *testing.T) {
	ctx := context.Background()
	e, _, _, _ := newEngine(t)

	// Unknown tokens never authenticate.
	if _, err := e.AuthenticateToken(ctx, "lzp_totally_unknown"); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("unknown token: %v", err)
	}
	if _, err := e.AuthenticateToken(ctx, ""); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("empty token: %v", err)
	}

	tok, plaintext, err := e.CreateToken(ctx, "worker")
	if err != nil {
		t.Fatal(err)
	}
	authed, err := e.AuthenticateToken(ctx, plaintext)
	if err != nil {
		t.Fatal(err)
	}
	if authed.LastUsedAt == nil {
		t.Fatal("authentication must record last_used_at")
	}

	if err := e.RevokeToken(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AuthenticateToken(ctx, plaintext); !errors.Is(err, domain.ErrUnauthorized) {
		t.Fatalf("revoked token: %v", err)
	}
	// Revoking an unknown token is a not-found.
	if err := e.RevokeToken(ctx, 424242); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("revoke unknown token: %v", err)
	}
	list, err := e.ListTokens(ctx)
	if err != nil || len(list) != 1 || list[0].RevokedAt == nil {
		t.Fatalf("listed tokens: %+v %v", list, err)
	}
}
