package api

import (
	"math"
	"sync"
	"time"
)

// rateLimiter is an in-memory token bucket per API token id.
type rateLimiter struct {
	mu      sync.Mutex
	rate    float64 // tokens per second
	burst   float64 // bucket capacity
	buckets map[int64]*tokenBucket
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func newRateLimiter(ratePerSecond float64) *rateLimiter {
	if ratePerSecond <= 0 {
		return nil
	}
	return &rateLimiter{
		rate:    ratePerSecond,
		burst:   math.Max(ratePerSecond*60, 1),
		buckets: make(map[int64]*tokenBucket),
	}
}

// allow reports whether a request may proceed and, when it may not, how long
// until one token is available.
func (l *rateLimiter) allow(id int64, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()

	b, ok := l.buckets[id]
	if !ok {
		b = &tokenBucket{tokens: l.burst, last: now}
		l.buckets[id] = b
	} else if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = math.Min(l.burst, b.tokens+elapsed*l.rate)
		b.last = now
	}

	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}

	need := 1 - b.tokens
	wait := time.Duration(math.Ceil(need/l.rate)) * time.Second
	if wait < time.Second {
		wait = time.Second
	}
	return false, wait
}
