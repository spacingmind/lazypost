package crypto

import (
	"bytes"
	"strings"
	"testing"
)

func newBox(t *testing.T) *Box {
	t.Helper()
	b, err := NewBox(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealOpenRoundTrip(t *testing.T) {
	b := newBox(t)
	ct, err := b.Seal([]byte("secret-token"), "channel:1")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("secret-token")) {
		t.Fatal("ciphertext leaks plaintext")
	}
	pt, err := b.Open(ct, "channel:1")
	if err != nil || string(pt) != "secret-token" {
		t.Fatalf("Open = %q, %v", pt, err)
	}
	if _, err := b.Open(ct, "channel:2"); err == nil {
		t.Fatal("wrong associated data must fail")
	}
	ct[len(ct)-1] ^= 1
	if _, err := b.Open(ct, "channel:1"); err == nil {
		t.Fatal("tampered ciphertext must fail")
	}
	if _, err := b.Open([]byte("short"), ""); err == nil {
		t.Fatal("short input must fail")
	}
}

func TestSealUsesFreshNonce(t *testing.T) {
	b := newBox(t)
	a, _ := b.Seal([]byte("x"), "")
	c, _ := b.Seal([]byte("x"), "")
	if bytes.Equal(a, c) {
		t.Fatal("two seals of the same plaintext must differ")
	}
}

func TestWrongKeyFails(t *testing.T) {
	ct, _ := newBox(t).Seal([]byte("x"), "")
	other, _ := NewBox(bytes.Repeat([]byte{8}, 32))
	if _, err := other.Open(ct, ""); err == nil {
		t.Fatal("wrong key must fail")
	}
}

func TestNewBoxRejectsBadKeyLength(t *testing.T) {
	if _, err := NewBox([]byte("short")); err == nil {
		t.Fatal("expected error")
	}
}

func TestStringHelpers(t *testing.T) {
	b := newBox(t)
	ct, err := b.SealString("", "ad")
	if err != nil || ct != nil {
		t.Fatalf("empty string must seal to nil, got %v %v", ct, err)
	}
	if s, err := b.OpenString(nil, "ad"); err != nil || s != "" {
		t.Fatalf("OpenString(nil) = %q %v", s, err)
	}
}

func TestTokens(t *testing.T) {
	a, _ := NewToken("lzp_")
	c, _ := NewToken("lzp_")
	if !strings.HasPrefix(a, "lzp_") || a == c || len(a) < 40 {
		t.Fatalf("bad tokens %q %q", a, c)
	}
	if HashToken(a) == HashToken(c) || len(HashToken(a)) != 64 || HashToken(a) != HashToken(a) {
		t.Fatal("HashToken misbehaves")
	}
	if !Equal("a", "a") || Equal("a", "b") {
		t.Fatal("Equal misbehaves")
	}
}
