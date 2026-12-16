package rowfs

import (
	"context"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/errs"
)

// TestLockWaitEnvLengthensWait (devco:D-1102, H-367): lore fix --all runs
// each repo in its own process, and repos sharing a store take its lock in
// turns; a turn that came after store.lock_timeout failed E_STORE_LOCKED.
// LORE_LOCK_WAIT, which the parent sets for its children, lengthens every
// store lock wait of the process, so the turn comes; a try wait
// (WithTryWait: maintenance, a prefetch) stays short, and a shorter or
// invalid value never shortens one. Break-verified: without the
// lengthening in Open the waiter fails E_STORE_LOCKED after 100 ms.
func TestLockWaitEnvLengthensWait(t *testing.T) {
	dir := t.TempDir()
	holder, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	held, err := holder.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(600*time.Millisecond, func() { _ = held.Release() })

	t.Setenv(EnvLockWait, "1m")
	try, err := Open(dir, WithTryWait(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := try.Lock(ctx); !errs.Has(err, errs.StoreLocked) {
		t.Fatalf("a try wait under LORE_LOCK_WAIT: err = %v, want E_STORE_LOCKED at once", err)
	}
	waiter, err := Open(dir, WithLockTimeout(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	got, err := waiter.Lock(ctx)
	if err != nil {
		t.Fatalf("LORE_LOCK_WAIT=1m, a 100ms store wait, the lock freed after 600ms: %v", err)
	}
	_ = got.Release()

	for _, v := range []string{"10ms", "nonsense", "-1s", "11m"} {
		t.Setenv(EnvLockWait, v)
		r, err := Open(dir, WithLockTimeout(2*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if r.lockWait != 2*time.Second {
			t.Errorf("LORE_LOCK_WAIT=%s changed a 2s wait to %v", v, r.lockWait)
		}
	}
}

// TestEnvLockWaitOf: a Go duration in (0, MaxLockWait], else 0.
func TestEnvLockWaitOf(t *testing.T) {
	for v, want := range map[string]time.Duration{"5m": 5 * time.Minute, " 90s ": 90 * time.Second, "10m": MaxLockWait, "": 0, "0s": 0, "-1s": 0, "1h": 0, "x": 0} {
		if got := EnvLockWaitOf(v); got != want {
			t.Errorf("EnvLockWaitOf(%q) = %v, want %v", v, got, want)
		}
	}
}
