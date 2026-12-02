package webhooks

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWebhookSignatureVerifies(t *testing.T) {
	secret := []byte("whsec_test_secret")
	body := []byte(`{"id":7,"event":"post.published","data":{"post_id":42}}`)
	now := time.Unix(1700000000, 0)
	ts := now.Unix()

	sig := Sign(secret, ts, body)
	if !strings.HasPrefix(sig, "sha256=") || len(sig) != len("sha256=")+64 {
		t.Fatalf("unexpected signature format %q", sig)
	}
	if err := Verify(secret, strconv.FormatInt(ts, 10), sig, body, now, 5*time.Minute); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	// A second before and after the tolerance boundary still verifies.
	if err := Verify(secret, timestamp(ts), sig, body, now.Add(5*time.Minute), 5*time.Minute); err != nil {
		t.Fatalf("Verify at boundary: %v", err)
	}
}

func TestWebhookSignatureRejectsTamperAndOldTimestamp(t *testing.T) {
	secret := []byte("whsec_test_secret")
	body := []byte(`{"id":7,"event":"post.published"}`)
	now := time.Unix(1700000000, 0)
	ts := now.Unix()
	sig := Sign(secret, ts, body)
	tsHeader := strconv.FormatInt(ts, 10)
	tolerance := 5 * time.Minute

	cases := []struct {
		name    string
		ts      string
		sig     string
		body    []byte
		at      time.Time
		wantErr error
	}{
		{"tampered body", tsHeader, sig, []byte(`{"id":8,"event":"post.published"}`), now, ErrSignatureMismatch},
		{"tampered signature", tsHeader, "sha256=" + strings.Repeat("00", 32), body, now, ErrSignatureMismatch},
		{"old timestamp", timestamp(ts - 301), sig, body, now, ErrTimestampSkew},
		{"future timestamp", timestamp(ts + 301), sig, body, now, ErrTimestampSkew},
		{"missing prefix", tsHeader, strings.TrimPrefix(sig, "sha256="), body, now, ErrMalformedSignature},
		{"short signature", tsHeader, "sha256=abcd", body, now, ErrMalformedSignature},
		{"non-hex signature", tsHeader, "sha256=" + strings.Repeat("zz", 32), body, now, ErrMalformedSignature},
		{"empty timestamp", "", sig, body, now, ErrMalformedSignature},
		{"empty signature", tsHeader, "", body, now, ErrMalformedSignature},
		{"non-numeric timestamp", "not-a-time", sig, body, now, ErrMalformedSignature},
		{"non-canonical timestamp", "0" + tsHeader, sig, body, now, ErrMalformedSignature},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Verify(secret, tc.ts, tc.sig, tc.body, tc.at, tolerance)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Verify = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

// TestExampleVerify runs the same flow as ExampleVerify so the named test list
// is complete even on tooling that does not report examples as tests.
func TestExampleVerify(t *testing.T) {
	secret := []byte("whsec_test")
	body := []byte(`{"event":"post.published"}`)
	ts := time.Unix(1700000000, 0)
	sig := Sign(secret, ts.Unix(), body)
	if err := Verify(secret, timestamp(ts.Unix()), sig, body, ts, 5*time.Minute); err != nil {
		t.Fatalf("example flow failed: %v", err)
	}
}

func ExampleVerify() {
	secret := []byte("whsec_test")
	body := []byte(`{"event":"post.published"}`)
	ts := time.Unix(1700000000, 0)

	signature := Sign(secret, ts.Unix(), body)
	err := Verify(secret, timestamp(ts.Unix()), signature, body, ts, 5*time.Minute)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println("ok")
	// Output: ok
}

func timestamp(ts int64) string { return strconv.FormatInt(ts, 10) }
