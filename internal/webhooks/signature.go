// Package webhooks signs and delivers outbound webhook events.
//
// A Dispatcher implements core.EventSink: Emit only writes pending deliveries
// to local storage and nudges a background Run loop, so request handling never
// waits for a remote receiver. The Run loop claims due deliveries, signs them
// with HMAC-SHA256 and sends them through the SSRF-safe client, retrying with
// backoff.
package webhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Delivery headers understood by lazypost receivers.
const (
	HeaderTimestamp = "X-Lazypost-Timestamp"
	HeaderSignature = "X-Lazypost-Signature"
	HeaderEvent     = "X-Lazypost-Event"
	HeaderDelivery  = "X-Lazypost-Delivery"
	UserAgent       = "lazypost"
)

// Sentinel verification errors.
var (
	ErrMalformedSignature = errors.New("webhooks: malformed signature headers")
	ErrTimestampSkew      = errors.New("webhooks: timestamp outside tolerance")
	ErrSignatureMismatch  = errors.New("webhooks: signature mismatch")
)

const signaturePrefix = "sha256="

// Sign returns "sha256=<hex>" where hex is
// HMAC-SHA256(secret, "<timestamp>.<body>").
func Sign(secret []byte, timestamp int64, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(strconv.FormatInt(timestamp, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return signaturePrefix + hex.EncodeToString(mac.Sum(nil))
}

// Verify checks the timestamp and signature headers of an inbound webhook.
// It rejects missing or malformed headers, timestamps more than tolerance away
// from now (future timestamps included), and signatures that do not match,
// comparing in constant time.
func Verify(secret []byte, timestampHeader, signatureHeader string, body []byte, now time.Time, tolerance time.Duration) error {
	if timestampHeader == "" || signatureHeader == "" {
		return ErrMalformedSignature
	}
	ts, err := strconv.ParseInt(timestampHeader, 10, 64)
	if err != nil || strconv.FormatInt(ts, 10) != timestampHeader {
		return fmt.Errorf("%w: bad timestamp %q", ErrMalformedSignature, timestampHeader)
	}
	if d := now.Sub(time.Unix(ts, 0)); d > tolerance || d < -tolerance {
		return ErrTimestampSkew
	}
	hexSig, ok := strings.CutPrefix(signatureHeader, signaturePrefix)
	if !ok {
		return fmt.Errorf("%w: missing %q prefix", ErrMalformedSignature, signaturePrefix)
	}
	got, err := hex.DecodeString(hexSig)
	if err != nil || len(got) != sha256.Size {
		return ErrMalformedSignature
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(timestampHeader))
	mac.Write([]byte("."))
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return ErrSignatureMismatch
	}
	return nil
}
