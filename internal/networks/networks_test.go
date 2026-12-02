package networks

import (
	"errors"
	"fmt"
	"testing"

	"github.com/spacingmind/lazypost/internal/domain"
)

func TestAsError(t *testing.T) {
	e := &Error{Kind: KindRateLimited, Msg: "slow down"}
	if got := AsError(fmt.Errorf("wrapped: %w", e)); got != e {
		t.Fatalf("AsError must unwrap *Error, got %+v", got)
	}
	if got := AsError(errors.New("boom")); got.Kind != KindTransient || !got.Retryable() {
		t.Fatalf("unknown errors must be transient, got %+v", got)
	}
}

func TestRetryable(t *testing.T) {
	cases := map[ErrKind]bool{KindTransient: true, KindRateLimited: true, KindAuthRevoked: false, KindPermanent: false}
	for k, want := range cases {
		if got := (&Error{Kind: k}).Retryable(); got != want {
			t.Errorf("%s Retryable = %v, want %v", k, got, want)
		}
	}
}

func TestRegistryPublisherMissing(t *testing.T) {
	if _, err := (Registry{}).Publisher(domain.NetworkX); err == nil {
		t.Fatal("expected error for unregistered network")
	}
}
