package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spacingmind/lazypost/internal/crypto"
	"github.com/spacingmind/lazypost/internal/domain"
)

// API tokens: bearer credentials for the REST API and MCP server. The
// plaintext is returned exactly once at creation; only its SHA-256 hash is
// stored. A revoked or unknown token fails authentication with
// domain.ErrUnauthorized.

// tokenPrefixLen is how many characters of the plaintext are kept for
// display ("lzp_ab12…").
const tokenPrefixLen = 8

func (s *Engine) CreateToken(ctx context.Context, name string) (domain.APIToken, string, error) {
	if strings.TrimSpace(name) == "" {
		return domain.APIToken{}, "", domain.NewValidationError("name", "a token needs a name")
	}
	plaintext, err := crypto.NewToken("lzp_")
	if err != nil {
		return domain.APIToken{}, "", err
	}
	prefix := plaintext
	if len(prefix) > tokenPrefixLen {
		prefix = prefix[:tokenPrefixLen]
	}
	tok, err := s.store.InsertAPIToken(ctx, name, prefix, crypto.HashToken(plaintext))
	if err != nil {
		return domain.APIToken{}, "", err
	}
	return tok, plaintext, nil
}

func (s *Engine) ListTokens(ctx context.Context) ([]domain.APIToken, error) {
	return s.store.ListTokens(ctx)
}

func (s *Engine) RevokeToken(ctx context.Context, id int64) error {
	return s.store.RevokeToken(ctx, id, s.now().UTC())
}

// AuthenticateToken validates a bearer token, records last_used_at and
// returns the token row. Unknown or revoked tokens return
// domain.ErrUnauthorized.
func (s *Engine) AuthenticateToken(ctx context.Context, plaintext string) (domain.APIToken, error) {
	if strings.TrimSpace(plaintext) == "" {
		return domain.APIToken{}, fmt.Errorf("empty token: %w", domain.ErrUnauthorized)
	}
	tok, err := s.store.TokenByHash(ctx, crypto.HashToken(plaintext))
	if err != nil {
		return domain.APIToken{}, fmt.Errorf("token rejected: %w", domain.ErrUnauthorized)
	}
	if tok.RevokedAt != nil {
		return domain.APIToken{}, fmt.Errorf("token revoked: %w", domain.ErrUnauthorized)
	}
	at := time.Now().UTC()
	if err := s.store.TouchToken(ctx, tok.ID, at); err != nil {
		return domain.APIToken{}, err
	}
	tok.LastUsedAt = &at
	return tok, nil
}
