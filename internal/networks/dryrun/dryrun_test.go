package dryrun

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/spacingmind/lazypost/internal/domain"
	"github.com/spacingmind/lazypost/internal/networks"
)

func TestDryRunPublisher(t *testing.T) {
	reg := Registry(slog.New(slog.NewTextHandler(io.Discard, nil)))
	seen := map[string]bool{}
	for _, n := range []domain.Network{domain.NetworkX, domain.NetworkFacebookPage, domain.NetworkInstagram, domain.NetworkThreads} {
		pub, err := reg.Publisher(n)
		if err != nil {
			t.Fatalf("%s: %v", n, err)
		}
		res, err := pub.Publish(context.Background(), networks.PublishRequest{
			Channel: domain.Channel{ID: 1, Network: n}, Text: "hello",
		})
		if err != nil || res.ExternalID == "" || res.URL == "" {
			t.Fatalf("%s: %+v %v", n, res, err)
		}
		if seen[res.ExternalID] {
			t.Fatalf("duplicate id %s", res.ExternalID)
		}
		seen[res.ExternalID] = true
	}
}
