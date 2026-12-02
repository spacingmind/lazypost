// Package crypto holds the small set of cryptographic helpers lazypost needs:
// AES-256-GCM encryption of secrets at rest and API token generation/hashing.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
)

// Box encrypts and decrypts secrets with AES-256-GCM. Ciphertext layout:
// 1 version byte (0x01) || 12 byte nonce || sealed data. An optional
// associated-data string binds a ciphertext to its purpose or row.
type Box struct{ aead cipher.AEAD }

const version byte = 1

// NewBox builds a Box from a 32-byte key.
func NewBox(key []byte) (*Box, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("crypto: key must be 32 bytes, got %d", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Seal encrypts plaintext. ad is authenticated but not stored.
func (b *Box) Seal(plaintext []byte, ad string) ([]byte, error) {
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	out := append([]byte{version}, nonce...)
	return b.aead.Seal(out, nonce, plaintext, []byte(ad)), nil
}

// Open decrypts data produced by Seal with the same ad.
func (b *Box) Open(data []byte, ad string) ([]byte, error) {
	ns := b.aead.NonceSize()
	if len(data) < 1+ns+b.aead.Overhead() || data[0] != version {
		return nil, errors.New("crypto: malformed ciphertext")
	}
	pt, err := b.aead.Open(nil, data[1:1+ns], data[1+ns:], []byte(ad))
	if err != nil {
		return nil, errors.New("crypto: decryption failed")
	}
	return pt, nil
}

// SealString and OpenString are string conveniences; empty input yields nil/"".
func (b *Box) SealString(s, ad string) ([]byte, error) {
	if s == "" {
		return nil, nil
	}
	return b.Seal([]byte(s), ad)
}

func (b *Box) OpenString(data []byte, ad string) (string, error) {
	if len(data) == 0 {
		return "", nil
	}
	pt, err := b.Open(data, ad)
	return string(pt), err
}

// NewToken returns a random URL-safe token with the given prefix, e.g.
// "lzp_" + 32 random bytes base64url. The plaintext is shown to the user once.
func NewToken(prefix string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

// HashToken returns the hex SHA-256 of a high-entropy token. Used for API
// tokens and session ids, which are random (not passwords), so a fast hash is
// appropriate.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// Equal compares two strings in constant time.
func Equal(a, b string) bool { return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
