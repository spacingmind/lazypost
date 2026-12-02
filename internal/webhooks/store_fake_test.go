package webhooks

import (
	"context"
	"strings"
	"sync"
	"time"
)

// fakeStore is an in-memory Store for dispatcher tests. It mirrors the SQL
// lease semantics: claiming pushes next_attempt_at two minutes forward.
type fakeStore struct {
	mu         sync.Mutex
	hooks      []fakeWebhook
	deliveries []*fakeDelivery
	nextID     int64
}

type fakeWebhook struct {
	rec    WebhookRecord
	events string
	active bool
}

type fakeDelivery struct {
	Delivery
	next       time.Time
	status     string
	lastStatus int
	lastErr    string
}

func newFakeStore() *fakeStore { return &fakeStore{nextID: 1} }

func (s *fakeStore) addWebhook(url string, secretEnc []byte, events string, active bool) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := int64(len(s.hooks) + 1)
	s.hooks = append(s.hooks, fakeWebhook{
		rec:    WebhookRecord{ID: id, URL: url, SecretEnc: secretEnc},
		events: events,
		active: active,
	})
	return id
}

func (s *fakeStore) ListActiveWebhooksForEvent(_ context.Context, event string) ([]WebhookRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []WebhookRecord
	for _, h := range s.hooks {
		if h.active && filterMatches(h.events, event) {
			out = append(out, h.rec)
		}
	}
	return out, nil
}

func filterMatches(filter, event string) bool {
	if filter == "*" {
		return true
	}
	for _, e := range strings.Split(filter, ",") {
		if strings.TrimSpace(e) == event {
			return true
		}
	}
	return false
}

func (s *fakeStore) InsertDelivery(_ context.Context, webhookID int64, event string, payload []byte) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var hook WebhookRecord
	for _, h := range s.hooks {
		if h.rec.ID == webhookID {
			hook = h.rec
			break
		}
	}
	id := s.nextID
	s.nextID++
	s.deliveries = append(s.deliveries, &fakeDelivery{
		Delivery: Delivery{
			ID:        id,
			WebhookID: webhookID,
			Event:     event,
			Payload:   append([]byte(nil), payload...),
			URL:       hook.URL,
			SecretEnc: hook.SecretEnc,
		},
		status: "pending",
	})
	return id, nil
}

func (s *fakeStore) ClaimDueDeliveries(_ context.Context, now time.Time, limit int) ([]Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Delivery
	for _, d := range s.deliveries {
		if len(out) >= limit {
			break
		}
		if d.status != "pending" || d.next.After(now) {
			continue
		}
		d.next = now.Add(claimLease) // lease
		out = append(out, d.Delivery)
	}
	return out, nil
}

func (s *fakeStore) MarkDelivered(_ context.Context, id int64, statusCode int, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.findLocked(id)
	if d == nil {
		return nil
	}
	d.status = "delivered"
	d.Attempts++
	d.lastStatus = statusCode
	d.lastErr = ""
	d.next = at
	return nil
}

func (s *fakeStore) MarkRetry(_ context.Context, id int64, attempts int, next time.Time, statusCode int, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.findLocked(id)
	if d == nil {
		return nil
	}
	d.status = "pending"
	d.Attempts = attempts
	d.next = next
	d.lastStatus = statusCode
	d.lastErr = errMsg
	return nil
}

func (s *fakeStore) MarkFailed(_ context.Context, id int64, attempts int, statusCode int, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.findLocked(id)
	if d == nil {
		return nil
	}
	d.status = "failed"
	d.Attempts = attempts
	d.lastStatus = statusCode
	d.lastErr = errMsg
	return nil
}

func (s *fakeStore) findLocked(id int64) *fakeDelivery {
	for _, d := range s.deliveries {
		if d.ID == id {
			return d
		}
	}
	return nil
}

func (s *fakeStore) get(id int64) fakeDelivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.deliveries {
		if d.ID == id {
			return *d
		}
	}
	return fakeDelivery{}
}

func (s *fakeStore) all() []fakeDelivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]fakeDelivery, len(s.deliveries))
	for i, d := range s.deliveries {
		out[i] = *d
	}
	return out
}

func (s *fakeStore) countForHook(webhookID int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, d := range s.deliveries {
		if d.WebhookID == webhookID {
			n++
		}
	}
	return n
}
