// Package auth provides lazypost's web authentication building blocks:
// argon2id password hashing, SQLite-backed browser sessions, login/logout
// handlers, CSRF protection, security headers and login rate limiting.
//
// It is deliberately self-contained (standard library plus argon2id) so the
// page handlers built on top of it stay simple.
package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime/debug"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
)

// MinPasswordLength is the shortest password SetPassword accepts.
const MinPasswordLength = 12

// ErrPasswordTooShort is returned by SetPassword for short passwords.
var ErrPasswordTooShort = errors.New("password must be at least 12 characters")

// HashParams are the argon2id parameters used when hashing a password.
// The defaults are the OWASP Password Storage Cheat Sheet profile
// m=19 MiB, t=2, p=1: strong enough for one admin account, and light enough
// that a login does not balloon the resident memory of a small server (a
// 64 MiB profile pushed idle RSS from ~18 MB to over 200 MB). The parameters
// are encoded in every hash, so hashes made with other parameters keep
// verifying. Tests shrink them via Options.
type HashParams struct {
	MemoryKiB uint32
	Time      uint32
	Threads   uint8
	KeyLen    uint32
}

// DefaultHashParams are the production argon2id parameters (m=19 MiB, t=2, p=1).
var DefaultHashParams = HashParams{MemoryKiB: 19 * 1024, Time: 2, Threads: 1, KeyLen: 32}

// testHashParams are cheap argon2id parameters used by tests so the suite
// stays fast; never used outside tests.
var testHashParams = HashParams{MemoryKiB: 32, Time: 1, Threads: 1, KeyLen: 32}

const saltLen = 16

// validateParams is the cheap parameter check (no hashing involved).
func validateParams(p HashParams) error {
	if p.MemoryKiB < 8*uint32(p.Threads) || p.Time < 1 || p.Threads < 1 || p.KeyLen < 4 {
		return fmt.Errorf("auth: invalid argon2id parameters %+v", p)
	}
	return nil
}

// releaseMemory hands the argon2 working memory (tens of MiB) back to the
// operating system right after a hash or verification. Without it the Go
// runtime keeps the freed heap resident for minutes and idle RSS stays high.
func releaseMemory() { debug.FreeOSMemory() }

// HashPassword hashes password with argon2id and returns a PHC-style encoded
// string: $argon2id$v=19$m=<KiB>,t=<t>,p=<p>$<salt b64>$<hash b64>
// (unpadded base64, as in the reference implementation).
func HashPassword(password string, p HashParams) (string, error) {
	if err := validateParams(p); err != nil {
		return "", err
	}
	defer releaseMemory()
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, p.Time, p.MemoryKiB, p.Threads, p.KeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, p.MemoryKiB, p.Time, p.Threads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

// VerifyPassword reports whether password matches the PHC-style encoded hash.
// The comparison is constant time; a malformed hash simply fails (the caller
// treats it as a wrong password) with ok=false and a nil error.
func VerifyPassword(encoded, password string) (ok bool, err error) {
	p, salt, want, err := parseHash(encoded)
	if err != nil {
		return false, nil
	}
	defer releaseMemory()
	got := argon2.IDKey([]byte(password), salt, p.Time, p.MemoryKiB, p.Threads, p.KeyLen)
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// NeedsRehash reports whether a hash encoded earlier should be re-encoded,
// because it is malformed or was produced with different parameters than p.
func NeedsRehash(encoded string, p HashParams) bool {
	hp, _, _, err := parseHash(encoded)
	if err != nil {
		return true
	}
	return hp != p
}

func parseHash(encoded string) (p HashParams, salt, hash []byte, err error) {
	parts := strings.Split(encoded, "$")
	// "", "argon2id", "v=19", "m=..,t=..,p=..", salt, hash
	if len(parts) != 6 || parts[1] != "argon2id" {
		return HashParams{}, nil, nil, errors.New("auth: malformed password hash")
	}
	v, err := strconv.Atoi(strings.TrimPrefix(parts[2], "v="))
	if err != nil || v != argon2.Version {
		return HashParams{}, nil, nil, fmt.Errorf("auth: unsupported argon2 version %q", parts[2])
	}
	var m, t uint32
	var threads uint8
	for _, kv := range strings.Split(parts[3], ",") {
		key, val, ok := strings.Cut(kv, "=")
		if !ok {
			return HashParams{}, nil, nil, errors.New("auth: malformed argon2id parameters")
		}
		switch key {
		case "m":
			n, err := strconv.ParseUint(val, 10, 32)
			if err != nil {
				return HashParams{}, nil, nil, errors.New("auth: malformed argon2id memory")
			}
			m = uint32(n)
		case "t":
			n, err := strconv.ParseUint(val, 10, 32)
			if err != nil {
				return HashParams{}, nil, nil, errors.New("auth: malformed argon2id time")
			}
			t = uint32(n)
		case "p":
			n, err := strconv.ParseUint(val, 10, 8)
			if err != nil {
				return HashParams{}, nil, nil, errors.New("auth: malformed argon2id threads")
			}
			threads = uint8(n)
		default:
			return HashParams{}, nil, nil, errors.New("auth: unknown argon2id parameter")
		}
	}
	if salt, err = base64.RawStdEncoding.DecodeString(parts[4]); err != nil {
		return HashParams{}, nil, nil, errors.New("auth: malformed argon2id salt")
	}
	if hash, err = base64.RawStdEncoding.DecodeString(parts[5]); err != nil {
		return HashParams{}, nil, nil, errors.New("auth: malformed argon2id hash")
	}
	if len(salt) < 8 || len(salt) > 64 || len(hash) < 4 || len(hash) > 1024 {
		return HashParams{}, nil, nil, errors.New("auth: implausible argon2id salt or hash length")
	}
	// len(hash) was bounded to 4..1024 above, so the conversion cannot overflow.
	return HashParams{MemoryKiB: m, Time: t, Threads: threads, KeyLen: uint32(len(hash))}, salt, hash, nil //nolint:gosec // bounded by the length check directly above
}
