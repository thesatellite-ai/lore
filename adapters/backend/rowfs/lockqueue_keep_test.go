package rowfs

// lockqueue_keep_test.go — devco:D-1066 (bug hunt H-329, from the v0.1.82
// gate): a write command takes the store lock twice (open, then write) and
// had no place in the queue between the two takes, so on a loaded machine
// the writers that came after it took the lock in that moment and wrote
// first ("writer 0 came 1 but was served 3"). Now a command keeps its
// ticket while it holds the lock and until it comes back (returnWindow at
// most), and gives it up when it ends (LeaveQueues).

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

// TestStoreLockCommandKeepsItsPlaceBetweenTakes: five commands that came
// one after the other each take the lock twice; the first is slow between
// its takes. Their writes (second takes) are still served in arrival
// order. Before, the four after it wrote while it was between its takes.
func TestStoreLockCommandKeepsItsPlaceBetweenTakes(t *testing.T) {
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
	const writers = 5
	var mu sync.Mutex
	var wrote []int
	var wg sync.WaitGroup
	errc := make(chan error, writers)
	for i := range writers {
		r, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		gap := 2 * time.Millisecond // the work between the open and the write
		if i == 0 {
			gap = 80 * time.Millisecond // a loaded machine: the first is slow
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			cmd := WithArrivals(context.Background())
			defer LeaveQueues(cmd)
			open, err := r.Lock(cmd)
			if err != nil {
				errc <- fmt.Errorf("writer %d open: %w", i, err)
				return
			}
			if err := open.Release(); err != nil {
				errc <- err
				return
			}
			time.Sleep(gap)
			write, err := r.Lock(cmd)
			if err != nil {
				errc <- fmt.Errorf("writer %d write: %w", i, err)
				return
			}
			mu.Lock()
			wrote = append(wrote, i)
			mu.Unlock()
			if err := write.Release(); err != nil {
				errc <- err
			}
		}()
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
	if !slices.Equal(wrote, want) {
		t.Fatalf("the commands wrote in the order %v, want their arrival order %v", wrote, want)
	}
	if names, _ := q.tickets(); len(names) != 0 {
		t.Fatalf("tickets left behind after every command ended: %v", names)
	}
}

// TestStoreLockKeptPlaceEndsWithTheCommand: a command that took the lock
// keeps the writers behind it waiting while it may come back, and lets
// them go the moment it ends (LeaveQueues), leaving no ticket.
func TestStoreLockKeptPlaceEndsWithTheCommand(t *testing.T) {
	dir := t.TempDir()
	q := queueOf(t, dir)
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := WithArrivals(context.Background())
	l, err := r.Lock(cmd) // nobody waits: taken at once, the place kept all the same
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	if names, _ := q.tickets(); len(names) != 1 {
		t.Fatalf("tickets after the command dropped the lock: %v, want its kept place", names)
	}
	other, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if l, err := other.Lock(ctx); err == nil {
		_ = l.Release()
		t.Fatal("a newcomer took the lock while the command that came first could still come back")
	}
	LeaveQueues(cmd)
	ctx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel2()
	l2, err := other.Lock(ctx2)
	if err != nil {
		t.Fatalf("the next writer still waited after the command ended: %v", err)
	}
	if err := l2.Release(); err != nil {
		t.Fatal(err)
	}
	if names, _ := q.tickets(); len(names) != 0 {
		t.Fatalf("tickets left behind: %v", names)
	}
	// an ended command keeps no place any more
	l3, err := r.Lock(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if err := l3.Release(); err != nil {
		t.Fatal(err)
	}
	if names, _ := q.tickets(); len(names) != 0 {
		t.Fatalf("an ended command kept a place: %v", names)
	}
}

// TestStoreLockKeptPlaceLapses: a command that does not come back holds
// the writers behind it for returnWindow at most, also when it never ends
// (a long-lived process, two commands each waiting on the other's lock).
func TestStoreLockKeptPlaceLapses(t *testing.T) {
	dir := t.TempDir()
	q := queueOf(t, dir)
	r, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := WithArrivals(context.Background())
	defer LeaveQueues(cmd)
	l, err := r.Lock(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Release(); err != nil {
		t.Fatal(err)
	}
	other, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), returnWindow+5*time.Second)
	defer cancel()
	l2, err := other.Lock(ctx)
	if err != nil {
		t.Fatalf("the next writer waited out the whole wait behind a place nobody came back to: %v", err)
	}
	if err := l2.Release(); err != nil {
		t.Fatal(err)
	}
	if names, _ := q.tickets(); len(names) != 0 {
		t.Fatalf("tickets left behind: %v", names)
	}
}

// TestStoreLockCommandNeverWaitsBehindItself: two takes of one command at
// once (two Roots of one store): the second, waiting while the first
// holds, is not kept waiting by its own command's place once the first
// drops the lock.
func TestStoreLockCommandNeverWaitsBehindItself(t *testing.T) {
	dir := t.TempDir()
	q := queueOf(t, dir)
	a, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd := WithArrivals(context.Background())
	defer LeaveQueues(cmd)
	first, err := a.Lock(cmd)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(cmd, time.Second)
		defer cancel()
		l, err := b.Lock(ctx)
		if err == nil {
			err = l.Release()
		}
		got <- err
	}()
	if !waitTickets(q, 2, 2*time.Second) {
		t.Log("the second take is not in the queue after 2s")
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	if err := <-got; err != nil {
		t.Fatalf("the command's second take waited behind its own place: %v", err)
	}
}
