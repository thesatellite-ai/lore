package rowfs

// lockqueue_test.go — devco:D-1061: writers waiting for a store lock take
// it in arrival order. Before, each polled the lock file every 5 ms and
// whoever polled first after a release won, so with many writers on one
// store a writer could lose every round and fail with E_STORE_LOCKED after
// the whole store.lock_timeout.
//
// Every writer below opens its own Root: one Root queues its goroutines on
// its in-process gate, separate Roots meet only at the lock file, as
// separate lore processes do (flock belongs to the open file).

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// queueWaiterEnv, when set to a store folder, turns the test binary into a
// writer that waits for that store's lock until it is killed (TestMain).
const queueWaiterEnv = "LORE_ROWFS_QUEUE_WAITER"

// runQueueWaiter is the killed waiter of
// TestStoreLockKilledWaiterDoesNotBlockTheQueue: it queues for the lock of
// the store at dir and never leaves by itself.
func runQueueWaiter(dir string) int {
	r, err := Open(dir, WithLockTimeout(time.Minute))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if _, err := r.Lock(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	time.Sleep(time.Minute) // took it: the test fails on the held lock
	return 0
}

// queueOf is the queue of a default Root's lock in dir.
func queueOf(t *testing.T, dir string) lockQueue {
	t.Helper()
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r.lockQueue()
}

// waitTickets waits until the queue holds want tickets and reports whether
// it did within limit.
func waitTickets(q lockQueue, want int, limit time.Duration) bool {
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		if names, _ := q.tickets(); len(names) == want {
			return true
		}
	}
	return false
}

// TestStoreLockServesWritersInArrivalOrder: eight writers that arrived one
// after the other behind a holder take the lock in that order.
func TestStoreLockServesWritersInArrivalOrder(t *testing.T) {
	dir := t.TempDir()
	q := queueOf(t, dir)
	holder, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	held, err := holder.Lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const writers = 8
	var mu sync.Mutex
	var served []int
	var wg sync.WaitGroup
	errc := make(chan error, writers)
	for i := range writers {
		r, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			l, err := r.Lock(ctx)
			if err != nil {
				errc <- fmt.Errorf("writer %d: %w", i, err)
				return
			}
			mu.Lock()
			served = append(served, i)
			mu.Unlock()
			time.Sleep(20 * time.Millisecond) // the write: every other waiter polls several times meanwhile
			if err := l.Release(); err != nil {
				errc <- err
			}
		}()
		// the next writer arrives once this one waits in the queue
		if !waitTickets(q, i+1, 2*time.Second) {
			t.Logf("writer %d is not in the queue after 2s", i)
		}
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	close(errc)
	for err := range errc {
		t.Error(err)
	}
	want := make([]int, writers)
	for i := range want {
		want[i] = i
	}
	if !slices.Equal(served, want) {
		t.Fatalf("writers took the lock in the order %v, want their arrival order %v", served, want)
	}
	if names, _ := q.tickets(); len(names) != 0 {
		t.Fatalf("tickets left behind: %v", names)
	}
}

// TestStoreLockWaitsBehindAnOlderWaiter: a newcomer does not take a free
// lock past a writer that already waits for it.
func TestStoreLockWaitsBehindAnOlderWaiter(t *testing.T) {
	dir := t.TempDir()
	q := queueOf(t, dir)
	older, err := q.join(time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if l, err := r.Lock(ctx); err == nil {
		_ = l.Release()
		t.Fatal("took the store lock past an older waiter")
	} else if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting behind an older waiter: %v, want the caller's deadline", err)
	}
	if names, _ := q.tickets(); len(names) != 1 {
		t.Fatalf("the cancelled waiter left its ticket: %v", names)
	}
	older.leave()
	l, err := r.Lock(context.Background())
	if err != nil {
		t.Fatalf("after the older waiter left: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if names, _ := q.tickets(); len(names) != 0 {
		t.Fatalf("tickets left behind: %v", names)
	}
}

// TestStoreLockPassesAnAbandonedTicket: a ticket whose process is gone (the
// file is there, its OS lock is not) never blocks the queue, and is removed.
func TestStoreLockPassesAnAbandonedTicket(t *testing.T) {
	dir := t.TempDir()
	q := queueOf(t, dir)
	if err := os.MkdirAll(q.dir, dirMode); err != nil {
		t.Fatal(err)
	}
	dead := fmt.Sprintf("%0*d-%d-deadbeef", ticketStampWidth, time.Now().Add(-time.Hour).UnixNano(), 999999)
	if err := os.WriteFile(filepath.Join(q.dir, dead), nil, fileMode); err != nil {
		t.Fatal(err)
	}
	r, err := Open(dir, WithLockTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	l, err := r.Lock(context.Background())
	if err != nil {
		t.Fatalf("behind an abandoned ticket: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("an abandoned ticket held the writer back for %s", took)
	}
	if names, _ := q.tickets(); len(names) != 0 {
		t.Fatalf("the abandoned ticket stayed: %v", names)
	}
}

// TestStoreLockKilledWaiterDoesNotBlockTheQueue: a writer process killed
// while it waits in the queue is skipped; the writer behind it takes the
// lock as soon as the holder lets go and the dead ticket's grace is over.
func TestStoreLockKilledWaiterDoesNotBlockTheQueue(t *testing.T) {
	dir := t.TempDir()
	q := queueOf(t, dir)
	holder, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	held, err := holder.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), queueWaiterEnv+"="+dir)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	reaped := false
	defer func() {
		if !reaped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	if !waitTickets(q, 1, 20*time.Second) {
		t.Fatal("the waiter process never queued")
	}
	// the writer behind the process that is about to die
	r, err := Open(dir, WithLockTimeout(20*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	type got struct {
		l   *Lock
		err error
	}
	done := make(chan got, 1)
	go func() {
		l, err := r.Lock(context.Background())
		done <- got{l, err}
	}()
	if !waitTickets(q, 2, 5*time.Second) {
		t.Fatal("the second writer never queued")
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait() // killed: its exit status is the signal
	reaped = true
	start := time.Now()
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	g := <-done
	if g.err != nil {
		t.Fatalf("behind a killed waiter: %v", g.err)
	}
	if err := g.l.Release(); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > ticketGrace+5*time.Second {
		t.Errorf("a killed waiter held the next writer back for %s", took)
	}
	if names, _ := q.tickets(); len(names) != 0 {
		t.Fatalf("the killed waiter's ticket stayed: %v", names)
	}
}

// TestStoreLockManyWritersLoseNothing: eight writers of one store, twenty
// writes each, all get the lock within the default timeout, no write is
// lost and nobody is left in the queue. Logs the waits (median, longest).
func TestStoreLockManyWritersLoseNothing(t *testing.T) {
	const writers, writes = 8, 20
	dir := t.TempDir()
	q := queueOf(t, dir)
	counter := filepath.Join(dir, "counter")
	if err := os.WriteFile(counter, []byte("0"), fileMode); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var waits []time.Duration
	var wg sync.WaitGroup
	errc := make(chan error, writers*writes)
	for w := range writers {
		r, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range writes {
				start := time.Now()
				l, err := r.Lock(context.Background())
				if err != nil {
					errc <- fmt.Errorf("writer %d write %d: %w", w, i, err)
					return
				}
				waited := time.Since(start)
				// the write: read, wait, write back; a lock that let two in loses one
				b, rerr := os.ReadFile(counter)
				n, aerr := strconv.Atoi(strings.TrimSpace(string(b)))
				time.Sleep(2 * time.Millisecond)
				werr := os.WriteFile(counter, []byte(strconv.Itoa(n+1)), fileMode)
				if err := errors.Join(rerr, aerr, werr, l.Release()); err != nil {
					errc <- err
					return
				}
				mu.Lock()
				waits = append(waits, waited)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	close(errc)
	for err := range errc {
		t.Error(err)
	}
	b, err := os.ReadFile(counter)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(b)); got != strconv.Itoa(writers*writes) {
		t.Fatalf("the counter is %s after %d locked writes: writes were lost", got, writers*writes)
	}
	if names, _ := q.tickets(); len(names) != 0 {
		t.Fatalf("tickets left behind: %v", names)
	}
	if len(waits) > 0 {
		sort.Slice(waits, func(i, j int) bool { return waits[i] < waits[j] })
		t.Logf("%d writers x %d writes: wait for the lock p50 %s, max %s", writers, writes, waits[len(waits)/2], waits[len(waits)-1])
	}
}

// TestStoreLockQueueLinkIsNotFollowed: a symbolic link where the queue
// folder belongs is never written through; the writers still take the
// lock, unordered.
func TestStoreLockQueueLinkIsNotFollowed(t *testing.T) {
	dir := t.TempDir()
	q := queueOf(t, dir)
	elsewhere := t.TempDir()
	if err := os.MkdirAll(filepath.Dir(q.dir), dirMode); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, q.dir); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	holder, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	held, err := holder.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		l, err := r.Lock(context.Background())
		if err == nil {
			err = l.Release()
		}
		done <- err
	}()
	time.Sleep(100 * time.Millisecond) // the second writer waits
	ents, err := os.ReadDir(elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Fatalf("a ticket was written through the link: %v", ents)
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("the waiting writer: %v", err)
	}
}

// TestStoreLockSecondTakeKeepsTheCommandsPlace: a command that took the
// store lock once (to open the store) and comes back for it (to write)
// queues with its first arrival, so it goes before a writer that came
// after that first take; without WithArrivals it queues behind it.
func TestStoreLockSecondTakeKeepsTheCommandsPlace(t *testing.T) {
	dir := t.TempDir()
	q := queueOf(t, dir)
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := WithArrivals(context.Background())
	if WithArrivals(cmd) != cmd {
		t.Fatal("WithArrivals over a marked context made a new one: an inner run would lose the command's arrivals")
	}
	first, err := r.Lock(cmd) // the open
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	later, err := q.join(time.Now()) // a writer that came after the open, waiting
	if err != nil {
		t.Fatal(err)
	}
	defer later.leave()

	// a writer of another command (no arrivals) waits behind it
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if l, err := r.Lock(ctx); err == nil {
		_ = l.Release()
		t.Fatal("a newcomer took the lock past a waiting writer")
	}
	// the command's second take goes first
	ctx2, cancel2 := context.WithTimeout(cmd, 2*time.Second)
	defer cancel2()
	second, err := r.Lock(ctx2)
	if err != nil {
		t.Fatalf("the command's second take waited behind a writer that came after its first: %v", err)
	}
	if err := second.Release(); err != nil {
		t.Fatal(err)
	}
}
