package mcp

import (
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"
)

// sessionStore keeps MCP session ids in memory. Sessions are created by
// initialize, expire after idle, and the map is bounded so a client cannot
// grow it without limit. The oldest idle session is evicted first.
type sessionStore struct {
	mu       sync.Mutex
	sessions map[string]time.Time // id -> last seen
	max      int
	idle     time.Duration
	now      func() time.Time
}

func newSessionStore(max int, idle time.Duration, now func() time.Time) *sessionStore {
	if max <= 0 {
		max = 1000
	}
	if idle <= 0 {
		idle = time.Hour
	}
	if now == nil {
		now = time.Now
	}
	return &sessionStore{
		sessions: make(map[string]time.Time),
		max:      max,
		idle:     idle,
		now:      now,
	}
}

// create registers a new session and returns its id (128 bits of randomness,
// hex encoded). Expired entries are swept and the oldest entry is evicted when
// the map is full.
func (s *sessionStore) create() (string, error) {
	id, err := newSessionID()
	if err != nil {
		return "", err
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sweepLocked(now)
	if len(s.sessions) >= s.max {
		s.evictOldestLocked()
	}
	s.sessions[id] = now
	return id, nil
}

// touch marks a known, unexpired session as active and reports whether it is
// still valid. Unknown and expired ids return false.
func (s *sessionStore) touch(id string) bool {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	last, ok := s.sessions[id]
	if !ok {
		return false
	}
	if now.Sub(last) > s.idle {
		delete(s.sessions, id)
		return false
	}
	s.sessions[id] = now
	return true
}

// remove deletes a session and reports whether it existed and was unexpired.
func (s *sessionStore) remove(id string) bool {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	last, ok := s.sessions[id]
	if !ok || now.Sub(last) > s.idle {
		delete(s.sessions, id)
		return false
	}
	delete(s.sessions, id)
	return true
}

func (s *sessionStore) sweepLocked(now time.Time) {
	for id, last := range s.sessions {
		if now.Sub(last) > s.idle {
			delete(s.sessions, id)
		}
	}
}

func (s *sessionStore) evictOldestLocked() {
	var oldestID string
	var oldest time.Time
	first := true
	for id, last := range s.sessions {
		if first || last.Before(oldest) {
			oldestID, oldest, first = id, last, false
		}
	}
	if !first {
		delete(s.sessions, oldestID)
	}
}

func newSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
