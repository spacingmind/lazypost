package webhooks

import (
	"context"
	"encoding/json"
	"time"

	"github.com/spacingmind/lazypost/internal/domain"
)

// WebhookRecord is the minimal webhook row a delivery needs.
type WebhookRecord struct {
	ID        int64
	URL       string
	SecretEnc []byte // AES-256-GCM ciphertext, opened with associated data "webhook"
}

// Delivery is one pending webhook delivery joined with its webhook target.
type Delivery struct {
	ID        int64
	WebhookID int64
	Event     string
	Payload   []byte // JSON body, see payloadEnvelope
	URL       string
	SecretEnc []byte
	Attempts  int
}

// Store is the persistence contract the dispatcher needs. The wiring in
// internal/app adapts *db.Store to it.
type Store interface {
	// ListActiveWebhooksForEvent returns active webhooks whose filter matches
	// event. A filter of "*" matches everything; otherwise it is a comma
	// separated list of exact event names.
	ListActiveWebhooksForEvent(ctx context.Context, event string) ([]WebhookRecord, error)

	// InsertDelivery stores a pending delivery and returns its id. Its body is
	// sent on the first attempt no earlier than now.
	InsertDelivery(ctx context.Context, webhookID int64, event string, payload []byte) (int64, error)

	// ClaimDueDeliveries atomically claims up to limit pending deliveries that
	// are due at now, including only webhooks that are still active.
	//
	// The schema has no 'delivering' state, so a claim is a lease: the rows'
	// next_attempt_at is pushed two minutes into the future in the same
	// statement that selects them. A concurrent worker therefore cannot claim
	// the same row. If the claiming worker dies, the lease expires and the row
	// becomes due again; a slow worker that finishes after the lease expired
	// may cause a duplicate delivery, which receivers de-duplicate by the
	// X-Lazypost-Delivery header.
	ClaimDueDeliveries(ctx context.Context, now time.Time, limit int) ([]Delivery, error)

	// MarkDelivered records a 2xx response and increments the attempt count.
	MarkDelivered(ctx context.Context, id int64, statusCode int, at time.Time) error

	// MarkRetry leaves the delivery pending with the next attempt time.
	MarkRetry(ctx context.Context, id int64, attempts int, next time.Time, statusCode int, errMsg string) error

	// MarkFailed gives up on the delivery.
	MarkFailed(ctx context.Context, id int64, attempts int, statusCode int, errMsg string) error
}

// payloadEnvelope is the JSON body sent to receivers.
//
//	{"id": <delivery id>, "event": "post.published",
//	 "created_at": "<rfc3339>", "data": {"post_id": 42, ...}}
type payloadEnvelope struct {
	ID        int64           `json:"id"`
	Event     string          `json:"event"`
	CreatedAt string          `json:"created_at"`
	Data      json.RawMessage `json:"data"`
}

func encodePayload(deliveryID int64, event string, at time.Time, data map[string]any) ([]byte, error) {
	if data == nil {
		data = map[string]any{}
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return json.Marshal(payloadEnvelope{
		ID:        deliveryID,
		Event:     event,
		CreatedAt: at.UTC().Format(time.RFC3339),
		Data:      raw,
	})
}

// withDeliveryID returns the stored payload with its id field set to the id
// assigned by the store. Delivery ids only exist after insertion, so Emit
// stores a zero id and the worker fills it in before signing. The data object
// is kept byte-for-byte.
func withDeliveryID(payload []byte, id int64) ([]byte, error) {
	var env payloadEnvelope
	if err := json.Unmarshal(payload, &env); err != nil {
		return nil, err
	}
	env.ID = id
	return json.Marshal(env)
}

// eventData builds the payload's data object; post_id is always present.
func eventData(ev domain.Event) map[string]any {
	data := make(map[string]any, len(ev.Data)+1)
	for k, v := range ev.Data {
		data[k] = v
	}
	data["post_id"] = ev.PostID
	return data
}
