package core

import (
	"context"
	"fmt"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// Channels: read access plus timezone and connection state. OAuth connect
// (creating channels) lives in the web layer, which upserts through the
// store directly with encrypted token blobs.

func (s *Engine) ListChannels(ctx context.Context) ([]domain.Channel, error) {
	return s.store.ListChannels(ctx)
}

func (s *Engine) GetChannel(ctx context.Context, id int64) (domain.Channel, error) {
	return s.store.GetChannel(ctx, id)
}

// SetChannelTimezone validates the IANA name before storing it.
func (s *Engine) SetChannelTimezone(ctx context.Context, id int64, tz string) error {
	if _, err := time.LoadLocation(tz); err != nil {
		return domain.NewValidationError("timezone", fmt.Sprintf("%q is not a valid IANA timezone", tz))
	}
	return s.store.SetChannelTimezone(ctx, id, tz)
}

// DisconnectChannel marks the channel disconnected and erases its stored
// credentials; it can no longer be targeted by new posts. Reconnecting goes
// through the OAuth flow again.
func (s *Engine) DisconnectChannel(ctx context.Context, id int64) error {
	return s.store.DisconnectChannel(ctx, id)
}
