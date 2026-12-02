package auth

import (
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	loginWindow       = 15 * time.Minute
	loginPerUserLimit = 5
	loginPerIPLimit   = 20
	maxRateLimitKeys  = 10000
)

// failureWindow holds the timestamps of recent failures for one key. Times
// are appended in order, so pruning only needs to drop a prefix.
type failureWindow struct {
	times []time.Time
	last  time.Time
}

// loginLimiter is an in-memory sliding-window limit for failed logins. There
// are two counters: (client IP, username) and client IP. It is bounded: at
// most maxRateLimitKeys keys are kept in each map.
type loginLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	window  time.Duration
	perUser int
	perIP   int
	users   map[string]*failureWindow
	ips     map[string]*failureWindow
}

func newLoginLimiter(now func() time.Time) *loginLimiter {
	if now == nil {
		now = time.Now
	}
	return &loginLimiter{
		now:     now,
		window:  loginWindow,
		perUser: loginPerUserLimit,
		perIP:   loginPerIPLimit,
		users:   make(map[string]*failureWindow),
		ips:     make(map[string]*failureWindow),
	}
}

func rateKey(ip, username string) string { return ip + "\x00" + username }

// allowed reports whether a login attempt may proceed. When blocked,
// retryAfter is the time until the oldest failure ages out of the window.
func (l *loginLimiter) allowed(ip, username string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	u := l.pruned(l.users, rateKey(ip, username), now)
	i := l.pruned(l.ips, ip, now)
	if u != nil && len(u.times) >= l.perUser {
		return l.retryAfter(u, now), false
	}
	if i != nil && len(i.times) >= l.perIP {
		return l.retryAfter(i, now), false
	}
	return 0, true
}

// fail records a failed attempt for both counters.
func (l *loginLimiter) fail(ip, username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	u := l.insert(l.users, rateKey(ip, username), now)
	i := l.insert(l.ips, ip, now)
	u.times = append(u.times, now)
	i.times = append(i.times, now)
	u.last, i.last = now, now
}

// reset clears the (ip, username) counter after a successful login. The
// per-IP counter is intentionally kept to stop password spraying across
// accounts.
func (l *loginLimiter) reset(ip, username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.users, rateKey(ip, username))
}

func (l *loginLimiter) pruned(m map[string]*failureWindow, key string, now time.Time) *failureWindow {
	w := m[key]
	if w == nil {
		return nil
	}
	cutoff := now.Add(-l.window)
	n := 0
	for n < len(w.times) && w.times[n].Before(cutoff) {
		n++
	}
	if n > 0 {
		w.times = append(w.times[:0], w.times[n:]...)
	}
	if len(w.times) == 0 {
		delete(m, key)
		return nil
	}
	return w
}

func (l *loginLimiter) insert(m map[string]*failureWindow, key string, now time.Time) *failureWindow {
	if w := m[key]; w != nil {
		return w
	}
	if len(m) >= maxRateLimitKeys {
		for k, w := range m {
			if len(w.times) == 0 || !w.times[len(w.times)-1].After(now.Add(-l.window)) {
				delete(m, k)
			}
		}
	}
	if len(m) >= maxRateLimitKeys {
		var oldest string
		var oldestTime time.Time
		for k, w := range m {
			if oldest == "" || w.last.Before(oldestTime) {
				oldest, oldestTime = k, w.last
			}
		}
		delete(m, oldest)
	}
	w := &failureWindow{last: now}
	m[key] = w
	return w
}

func (l *loginLimiter) retryAfter(w *failureWindow, now time.Time) time.Duration {
	if w == nil || len(w.times) == 0 {
		return 0
	}
	d := w.times[0].Add(l.window).Sub(now)
	if d < time.Second {
		return time.Second
	}
	return d
}

// loginClientIP returns only the host part of RemoteAddr. X-Forwarded-For is
// deliberately ignored because clients can forge it; deployments behind a
// trusted reverse proxy should also rate limit at the proxy.
func loginClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
