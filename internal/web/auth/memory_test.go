package auth

import (
	"context"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/spacingmind/lazypost/internal/config"
	"github.com/spacingmind/lazypost/internal/db"
)

func countingService(t *testing.T, password string) (*Service, *atomic.Int32) {
	t.Helper()
	d, err := db.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if _, err := db.Migrate(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	svc := New(d, &config.Config{BaseURL: "http://localhost:8080", AdminPassword: password}, Options{HashParams: testHashParams})
	svc.hash = func(pw string, p HashParams) (string, error) {
		calls.Add(1)
		return HashPassword(pw, p)
	}
	return svc, &calls
}

// TestNoHashingAtStartup: building the service computes no hash, and a start
// with LAZYPOST_ADMIN_PASSWORD set re-hashes nothing once an admin exists.
func TestNoHashingAtStartup(t *testing.T) {
	ctx := context.Background()
	svc, calls := countingService(t, "an initial admin password")
	if calls.Load() != 0 {
		t.Fatalf("New must not hash anything, got %d hash calls", calls.Load())
	}
	if err := svc.BootstrapFromConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("the first start hashes the env password once, got %d", calls.Load())
	}
	// Every later start: the stored password exists, so nothing is hashed.
	if err := svc.BootstrapFromConfig(ctx); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("a restart must not re-hash the env password, got %d hash calls", calls.Load())
	}
}

// TestDummyHashIsLazyAndComputedOnce: the timing-equalization hash for unknown
// users is created on first use only, then reused.
func TestDummyHashIsLazyAndComputedOnce(t *testing.T) {
	ctx := context.Background()
	svc, calls := countingService(t, "")
	if err := svc.SetPassword(ctx, "an initial admin password"); err != nil {
		t.Fatal(err)
	}
	base := calls.Load() // SetPassword's own hash
	for i := 0; i < 3; i++ {
		if _, _, err := svc.Login(ctx, "nobody", "whatever password"); err == nil {
			t.Fatal("unknown user must not log in")
		}
	}
	if got := calls.Load() - base; got != 1 {
		t.Fatalf("the dummy hash must be computed exactly once, got %d", got)
	}
	// A real login never needs the dummy hash.
	if _, _, err := svc.Login(ctx, "admin", "an initial admin password"); err != nil {
		t.Fatal(err)
	}
	if got := calls.Load() - base; got != 1 {
		t.Fatalf("a known user must not compute a hash, got %d total", got)
	}
}

// TestDefaultParamsAreLightweightAndOldHashesStillVerify: the production
// profile is the OWASP 19 MiB one, and a hash produced with the previous
// heavier parameters still verifies because the parameters live in the hash.
func TestDefaultParamsAreLightweightAndOldHashesStillVerify(t *testing.T) {
	if DefaultHashParams.MemoryKiB != 19*1024 || DefaultHashParams.Time != 2 || DefaultHashParams.Threads != 1 {
		t.Fatalf("unexpected defaults: %+v", DefaultHashParams)
	}
	old := HashParams{MemoryKiB: 64 * 1024, Time: 3, Threads: 2, KeyLen: 32}
	encoded, err := HashPassword("a password hashed long ago", old)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := VerifyPassword(encoded, "a password hashed long ago")
	if err != nil || !ok {
		t.Fatalf("old-parameter hash must still verify: ok=%v err=%v", ok, err)
	}
	if !NeedsRehash(encoded, DefaultHashParams) {
		t.Fatal("an old-parameter hash must be flagged for rehash")
	}
}

// TestHashingReturnsMemoryToTheOS: after hashing with the production profile
// the process holds on to almost nothing (the argon2 working set is released).
func TestHashingReturnsMemoryToTheOS(t *testing.T) {
	if testing.Short() {
		t.Skip("allocates the production argon2 working set")
	}
	encoded, err := HashPassword("memory check password", DefaultHashParams)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := VerifyPassword(encoded, "memory check password"); !ok {
		t.Fatal("verify failed")
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	const limit = 12 << 20 // far below the 19 MiB working set
	if m.HeapInuse > limit {
		t.Fatalf("HeapInuse is %d MiB right after hashing; the working set was not released", m.HeapInuse>>20)
	}
	if released := m.HeapReleased; released < 10<<20 {
		t.Fatalf("only %d MiB were returned to the OS", released>>20)
	}
}
