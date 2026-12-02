package mcp

import (
	"math"
	"sync"
	"time"
)

// maxBatch is the most JSON-RPC messages one HTTP request may carry.
const maxBatch = 20

// defaultRateLimitPerMinute matches the REST API's per-token limit.
const defaultRateLimitPerMinute = 120

// limiter is an in-memory token bucket per API token id. Batches are charged
// per message, so packing many tool calls into one request does not bypass it.
type limiter struct {
	mu      sync.Mutex
	rate    float64 // tokens per second
	burst   float64
	buckets map[int64]*bucket
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter(perMinute int) *limiter {
	if perMinute <= 0 {
		return nil
	}
	rate := float64(perMinute) / 60
	return &limiter{rate: rate, burst: math.Max(float64(perMinute), 1), buckets: map[int64]*bucket{}}
}

// allow takes n tokens for id, or reports how long to wait.
func (l *limiter) allow(id int64, n int, now time.Time) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[id]
	if !ok {
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[id] = b
	} else if el := now.Sub(b.last).Seconds(); el > 0 {
		b.tokens = math.Min(l.burst, b.tokens+el*l.rate)
		b.last = now
	}
	need := float64(n)
	if b.tokens >= need {
		b.tokens -= need
		return true, 0
	}
	wait := time.Duration(math.Ceil((need-b.tokens)/l.rate)) * time.Second
	if wait < time.Second {
		wait = time.Second
	}
	return false, wait
}
