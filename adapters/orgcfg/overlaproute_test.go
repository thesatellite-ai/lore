package orgcfg

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// overlapSafety is how long a held network call waits for the others it
// must overlap with before it gives up. It is not a speed bar: calls that
// run at the same time meet within microseconds on any machine, and only
// calls that run one after another (the bug) ever wait it out, so it is
// long enough for the slowest runner and never decides a passing run
// (devco:D-1055).
const overlapSafety = time.Minute

// overlapRoute is a Router that counts network calls and proves by
// structure, not by the clock, that calls run at the same time: once
// expect(n) is set, each call is held until n calls are in flight
// together. Calls made one after another never meet, so the first one
// waits overlapSafety and peak() stays below n.
//
// Why not a sleep and a wall-time bound (the old shape, "three 1 s calls
// take under 2 s"): on a slow runner the git work around the calls alone
// took 6.4 s, and the test failed with nothing wrong (H-318).
type overlapRoute struct {
	calls atomic.Int32

	mu       sync.Mutex
	want     int           // calls that must be in flight together; 0: no call is held
	inFlight int           // calls inside route right now
	most     int           // the highest inFlight seen since expect
	met      chan struct{} // closed when want calls are in flight
	gaveUp   bool          // a call waited overlapSafety: later calls are not held
}

// expect holds every following call until n are in flight at once and
// restarts the peak count; expect(0) stops holding.
func (r *overlapRoute) expect(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.want, r.inFlight, r.most, r.gaveUp = n, 0, 0, false
	r.met = make(chan struct{})
}

// peak is the most calls that were in flight together since expect.
func (r *overlapRoute) peak() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.most
}

// route is the Router: it adds no git arguments and no environment.
func (r *overlapRoute) route(context.Context, string) ([]string, []string) {
	r.calls.Add(1)
	r.mu.Lock()
	if r.want == 0 {
		r.mu.Unlock()
		return nil, nil
	}
	r.inFlight++
	if r.inFlight > r.most {
		r.most = r.inFlight
	}
	if r.inFlight == r.want {
		select {
		case <-r.met:
		default:
			close(r.met)
		}
	}
	met, hold := r.met, !r.gaveUp
	r.mu.Unlock()
	if hold {
		select {
		case <-met:
		case <-time.After(overlapSafety):
			r.mu.Lock()
			r.gaveUp = true
			r.mu.Unlock()
		}
	}
	r.mu.Lock()
	r.inFlight--
	r.mu.Unlock()
	return nil, nil
}

// TestOverlapRouteTellsSerialFromParallel: the barrier the parallel-fetch
// tests rest on sees both shapes: three calls at once reach a peak of
// three, three calls one after another a peak of one (with the safety
// wait cut short, so this check stays quick).
func TestOverlapRouteTellsSerialFromParallel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := &overlapRoute{}
	r.expect(3)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() { r.route(ctx, "") })
	}
	wg.Wait()
	if got := r.peak(); got != 3 {
		t.Errorf("three calls at once: peak %d, want 3", got)
	}
	r.expect(3)
	r.mu.Lock()
	r.gaveUp = true // as after one safety wait: serial calls are not held again
	r.mu.Unlock()
	for range 3 {
		r.route(ctx, "")
	}
	if got := r.peak(); got != 1 {
		t.Errorf("three calls one after another: peak %d, want 1", got)
	}
	if got := r.calls.Load(); got != 6 {
		t.Errorf("calls counted: %d, want 6", got)
	}
}
