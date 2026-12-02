// Package dryrun is a fake publisher for demos and tests
// (LAZYPOST_PUBLISH_DRY_RUN=true): it logs what would be published and
// returns fake external ids without contacting any network.
package dryrun

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sync/atomic"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

// Publisher implements networks.Publisher without any I/O.
type Publisher struct {
	Logger *slog.Logger
	seq    atomic.Int64
}

var _ networks.Publisher = (*Publisher)(nil)

// Publish logs the request (never tokens) and returns a fake id and URL.
func (p *Publisher) Publish(_ context.Context, req networks.PublishRequest) (networks.PublishResult, error) {
	logger := p.Logger
	if logger == nil {
		logger = slog.Default()
	}
	var nonce [4]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return networks.PublishResult{}, &networks.Error{Kind: networks.KindTransient, Msg: "dry run: no randomness", Err: err}
	}
	id := fmt.Sprintf("dryrun-%s-%d-%s", req.Channel.Network, p.seq.Add(1), hex.EncodeToString(nonce[:]))
	logger.Info("dry run publish",
		"network", string(req.Channel.Network), "channel_id", req.Channel.ID,
		"chars", len([]rune(req.Text)), "media", len(req.Media), "external_id", id)
	return networks.PublishResult{ExternalID: id, URL: "https://dry-run.invalid/" + id}, nil
}

// Registry returns a registry that publishes every network through a dry-run publisher.
func Registry(logger *slog.Logger) networks.Registry {
	p := &Publisher{Logger: logger}
	return networks.Registry{
		Publishers: map[domain.Network]networks.Publisher{
			domain.NetworkX:            p,
			domain.NetworkFacebookPage: p,
			domain.NetworkInstagram:    p,
			domain.NetworkThreads:      p,
		},
		Connectors: map[domain.Network]networks.Connector{},
	}
}
