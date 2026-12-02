package auth

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRateLimiterSlidingWindow(t *testing.T) {
	clk := &fakeClock{t: testStart}
	l := newLoginLimiter(clk.Now)
	const ip = "203.0.113.10"
	for i := 0; i < loginPerUserLimit; i++ {
		if _, ok := l.allowed(ip, adminUsername); !ok {
			t.Fatalf("attempt %d should be allowed", i+1)
		}
		l.fail(ip, adminUsername)
	}
	_, ok := l.allowed(ip, adminUsername)
	if ok {
		t.Fatal("attempt after per-user limit must be blocked")
	}
	d, ok := l.allowed(ip, adminUsername)
	if ok || d <= 0 || d > loginWindow {
		t.Fatalf("retry-after = %v, ok=%v", d, ok)
	}
	clk.Advance(loginWindow + time.Second)
	if _, ok := l.allowed(ip, adminUsername); !ok {
		t.Fatal("failures must age out of the sliding window")
	}

	// Success clears only the (ip, username) counter.
	other := newLoginLimiter(clk.Now)
	for i := 0; i < loginPerUserLimit; i++ {
		other.fail(ip, adminUsername)
	}
	other.reset(ip, adminUsername)
	if _, ok := other.allowed(ip, adminUsername); !ok {
		t.Fatal("success must reset the per-user counter")
	}

	// The per-IP counter catches spraying across different usernames.
	spray := newLoginLimiter(clk.Now)
	for u := 0; u < 5; u++ {
		for i := 0; i < 4; i++ {
			spray.fail(ip, fmt.Sprintf("user%d", u))
		}
	}
	if _, ok := spray.allowed(ip, "user0"); ok {
		t.Fatal("per-IP limit must block after 20 failures")
	}
}

func TestLoginClientIPIgnoresForwardedHeader(t *testing.T) {
	r := httptest.NewRequest("POST", "/login", nil)
	r.RemoteAddr = "198.51.100.7:54321"
	r.Header.Set("X-Forwarded-For", "10.0.0.1")
	if got := loginClientIP(r); got != "198.51.100.7" {
		t.Fatalf("client IP = %q, want 198.51.100.7", got)
	}
}
