package auth

import (
	"strings"
	"testing"
)

func TestPasswordHashVerify(t *testing.T) {
	p := testHashParams
	encoded, err := HashPassword("correct horse battery staple", p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(encoded, "$argon2id$v=19$m=32,t=1,p=1$") {
		t.Fatalf("unexpected encoding %q", encoded)
	}
	ok, err := VerifyPassword(encoded, "correct horse battery staple")
	if err != nil || !ok {
		t.Fatalf("correct password must verify: ok=%v err=%v", ok, err)
	}
	ok, err = VerifyPassword(encoded, "wrong password entirely")
	if err != nil || ok {
		t.Fatalf("wrong password must fail: ok=%v err=%v", ok, err)
	}
	if NeedsRehash(encoded, p) {
		t.Fatal("hash produced with the same params must not need a rehash")
	}
	if !NeedsRehash(encoded, HashParams{MemoryKiB: 64, Time: 3, Threads: 2, KeyLen: 32}) {
		t.Fatal("hash produced with other params must need a rehash")
	}
	// Malformed hashes fail closed and are flagged for a rehash.
	for _, bad := range []string{"", "plaintext", "$argon2id$v=18$m=32,t=1,p=1$AAAA$BBBB", "$argon2id$v=19$m=32,t=1,p=1$!!$!!"} {
		if ok, err := VerifyPassword(bad, "correct horse battery staple"); ok || err != nil {
			t.Fatalf("malformed hash %q must fail closed: ok=%v err=%v", bad, ok, err)
		}
		if !NeedsRehash(bad, p) {
			t.Fatalf("malformed hash %q must need a rehash", bad)
		}
	}
}

func TestHashParamsValidated(t *testing.T) {
	if _, err := HashPassword("whatever", HashParams{MemoryKiB: 4, Time: 1, Threads: 1, KeyLen: 32}); err == nil {
		t.Fatal("memory below 8*threads KiB must be rejected")
	}
	if _, err := HashPassword("whatever", HashParams{MemoryKiB: 32, Time: 0, Threads: 1, KeyLen: 32}); err == nil {
		t.Fatal("time below 1 must be rejected")
	}
}
