package rowfs

// lockqueue.go — the arrival order of writers waiting for a store lock
// (devco:D-1061, the live lock's queue of wire/host live_queue.go brought
// to the store lock).
//
// Before, every waiter polled the lock file every lockPoll and whoever
// polled first after a release won. With many writers on one store (eight
// agent sessions writing in a loop, a slow or loaded machine) one writer
// could lose every round and fail with E_STORE_LOCKED after the whole
// store.lock_timeout though nothing was wrong.
//
//	writer ─▶ queue empty and the lock free? ─▶ take it (nobody waits: no ticket)
//	       └▶ join: <queue>/<unix nanos>-<pid>-<rand>, OS-locked while waiting
//	            only the oldest held ticket tries the lock file
//	            a ticket nobody holds (its process was killed) is removed
//	writer of a command run (WithArrivals) ─▶ keeps its ticket while it holds
//	            the lock and until its next take (returnWindow at most);
//	            its run's end gives it up (LeaveQueues, devco:D-1066)
//
// The OS lock on the lock file still decides who writes; the queue only
// orders the waiters. So anything that goes wrong with the queue folder (it
// cannot be made, it is a symbolic link) falls back to the plain poll, and a
// lore older than this one, which does not queue, still takes the lock when
// it finds it free: it is only not ordered.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// LockQueueSuffix names a lock's queue folder: <lock file> +
	// LockQueueSuffix (Root.queueDir says where each layout keeps it).
	LockQueueSuffix = ".queue"
	// queuePoll is how often a waiter with queueNear or more writers before
	// it looks at the queue again. The first polls the lock itself every
	// lockPoll and the next one the queue as often, so a release is handed
	// on within one lockPoll.
	queuePoll = 4 * lockPoll
	// queueNear is how many writers before a waiter make it poll slowly.
	queueNear = 2
	// ticketGrace: a ticket younger than this whose lock is free may be one
	// its owner created a moment ago and is about to lock; it counts as
	// held, never as abandoned.
	ticketGrace = 2 * time.Second
	// joinTries bounds join's attempts at a ticket that stays.
	joinTries = 3
	// ticketStampWidth is the width of the arrival time in a ticket name:
	// fixed, so the names sort in arrival order.
	ticketStampWidth = 20
	// returnWindow is how long a command keeps its place in the queue after
	// it dropped the lock (arrivals.park). A write takes the lock again
	// within milliseconds (open, then write), also on a loaded machine; a
	// command that does not come back holds the writers behind it no longer
	// than this, and two commands that each wait for a lock the other keeps
	// a place on wait no longer than this either.
	returnWindow = 2 * time.Second
)

// lockQueue is one lock's queue folder. The zero value (no folder) is a
// lock without a queue: its waiters poll unordered (LockFile).
type lockQueue struct{ dir string }

// queueTicket is a waiter's place in the queue, OS-locked while it waits.
type queueTicket struct {
	name string
	lock *fileLock
	q    lockQueue
}

// usable reports whether the queue can order waiters: it has a folder path
// and that path is a real folder or does not exist yet. A symbolic link
// there is never followed (refuseLinkedLock's reason: tickets would be
// created and removed in whatever folder it points at).
func (q lockQueue) usable() bool {
	if q.dir == "" {
		return false
	}
	fi, err := os.Lstat(q.dir)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	return err == nil && fi.IsDir()
}

// tickets is the queue's ticket names, oldest first.
func (q lockQueue) tickets() ([]string, error) {
	ents, err := os.ReadDir(q.dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		if !e.IsDir() && ticketTime(e.Name()) > 0 {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// empty reports whether nobody waits (a missing or unreadable folder is
// empty: the take that follows still goes through the OS lock).
func (q lockQueue) empty() bool {
	names, err := q.tickets()
	return err != nil || len(names) == 0
}

// join creates and locks a ticket stamped at (the command's arrival).
//
// A ticket stamped earlier than ticketGrace ago (a command's second take)
// can be taken for abandoned by another waiter in the moment between its
// create and its lock, and removed: the lock would then sit on a file
// nobody sees. So join checks the file is still there, and makes it again.
func (q lockQueue) join(at time.Time) (*queueTicket, error) {
	if err := os.MkdirAll(q.dir, dirMode); err != nil {
		return nil, err
	}
	for range joinTries {
		var salt [4]byte
		if _, err := rand.Read(salt[:]); err != nil {
			return nil, err
		}
		name := fmt.Sprintf("%0*d-%d-%s", ticketStampWidth, at.UnixNano(), os.Getpid(), hex.EncodeToString(salt[:]))
		path := filepath.Join(q.dir, name)
		l, err := tryLockAs(path, false) // a ticket carries no holder line
		if err != nil {
			return nil, fmt.Errorf("lock the queue ticket %s: %w", name, err)
		}
		if _, err := os.Lstat(path); err == nil {
			return &queueTicket{name: name, lock: l, q: q}, nil
		}
		_ = l.release() // removed before it was locked: make it again
	}
	return nil, fmt.Errorf("the queue ticket in %s was removed %d times before it was locked", q.dir, joinTries)
}

// ahead counts the held tickets older than t, up to limit (0: all of
// them): the writers that take the lock before t's. It removes the
// abandoned tickets it passes.
func (q lockQueue) ahead(t *queueTicket, now time.Time, limit int) int {
	names, err := q.tickets()
	if err != nil {
		return 0 // the folder is gone: nobody is ordered before us
	}
	n := 0
	for _, name := range names {
		if name >= t.name {
			break
		}
		if q.held(name, now) {
			n++
			if n == limit {
				break
			}
		}
	}
	return n
}

// held reports whether ticket name still has a waiter. A free lock on a
// ticket past the grace means its process is gone: the ticket is removed,
// so a killed waiter never blocks the queue.
func (q lockQueue) held(name string, now time.Time) bool {
	if now.Sub(time.Unix(0, ticketTime(name))) < ticketGrace {
		return true
	}
	path := filepath.Join(q.dir, name)
	l, err := tryLockAs(path, false)
	if err != nil {
		return errors.Is(err, errLockBusy)
	}
	_ = l.release()     // closed first: Windows removes no open file
	_ = os.Remove(path) // abandoned, or left a moment ago: gone either way
	return false
}

// leave drops the ticket: its waiter took the lock, gave up or was
// cancelled. Errors are ignored: a ticket left behind is unlocked and the
// next waiter removes it.
func (t *queueTicket) leave() {
	_ = t.lock.release() // closed first: Windows removes no open file
	_ = os.Remove(filepath.Join(t.q.dir, t.name))
}

// ticketTime is the arrival time (unix nanos) in a ticket name, 0 when the
// name is not a ticket.
func ticketTime(name string) int64 {
	head, _, ok := strings.Cut(name, "-")
	if !ok || len(head) != ticketStampWidth {
		return 0
	}
	n, err := strconv.ParseInt(head, 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// arrivalsKey carries a command's arrivals (WithArrivals) on its context.
type arrivalsKey struct{}

// arrivals is one command's places in the store lock queues: when it first
// came for each lock, and the tickets it keeps between its takes, by lock
// path.
type arrivals struct {
	mu sync.Mutex
	at map[string]time.Time
	// parked is the ticket of each lock the command dropped a moment ago,
	// kept for its next take (park).
	parked map[string]*parkedTicket
	// inTake counts the command's takes of each lock in progress: a ticket
	// is never parked while another take of the same command waits, which
	// would then wait behind its own command's place.
	inTake map[string]int
	// done: the command ended (LeaveQueues); no ticket is parked any more.
	done bool
}

// parkedTicket is a ticket kept after its holder dropped the lock, until
// the command takes the lock again, returnWindow passes or it ends.
type parkedTicket struct {
	t     *queueTicket
	timer *time.Timer
}

// WithArrivals returns ctx on which every take of a store lock keeps the
// place in the queue of the command's first take of that lock. A context
// that already has them is returned as it is. The caller calls LeaveQueues
// with it when the command ends.
//
// Why: a write command takes the store lock twice, to open the store and
// then to write. Served once, it came back as a newcomer and queued behind
// every writer that arrived after it, so the writes reached the store out
// of arrival order. Its first arrival alone did not settle it either: in
// the moment between its two takes it had no ticket, so the writers after
// it could take the lock first (devco:D-1066); now it keeps its ticket
// while it holds the lock and for returnWindow after. The caller marks one
// command's run (wire/host withRun); a long-lived process marks each
// request, never itself, so no caller keeps an old place for ever.
func WithArrivals(ctx context.Context) context.Context {
	if _, ok := ctx.Value(arrivalsKey{}).(*arrivals); ok {
		return ctx
	}
	return context.WithValue(ctx, arrivalsKey{}, &arrivals{
		at:     map[string]time.Time{},
		parked: map[string]*parkedTicket{},
		inTake: map[string]int{},
	})
}

// LeaveQueues gives up every place the command of ctx (WithArrivals) still
// keeps in a store lock queue: the command ended, so the writers behind it
// go on at once and no ticket is left behind. Later takes with ctx queue
// as a command without kept places does. A ctx without arrivals is a no-op.
func LeaveQueues(ctx context.Context) {
	a := commandArrivals(ctx)
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.done = true
	for path, p := range a.parked {
		p.timer.Stop()
		p.t.leave()
		delete(a.parked, path)
	}
}

// commandArrivals is ctx's arrivals, nil without WithArrivals.
func commandArrivals(ctx context.Context) *arrivals {
	a, _ := ctx.Value(arrivalsKey{}).(*arrivals)
	return a
}

// commandArrival is the arrival a take of the lock at path that starts at
// now queues with: the first take's of ctx's command, else now (recorded
// as that first take's).
func commandArrival(ctx context.Context, path string, now time.Time) time.Time {
	a := commandArrivals(ctx)
	if a == nil {
		return now
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if at, seen := a.at[path]; seen && !at.After(now) {
		return at
	}
	a.at[path] = now
	return now
}

// claim takes back the ticket the command parked for the lock at path, nil
// when it has none (its first take, or returnWindow passed).
func (a *arrivals) claim(path string) *queueTicket {
	a.mu.Lock()
	defer a.mu.Unlock()
	p := a.parked[path]
	if p == nil {
		return nil
	}
	delete(a.parked, path)
	p.timer.Stop() // a fire that already started finds it gone (park)
	return p.t
}

// keeps reports whether the command still keeps places (it did not end).
func (a *arrivals) keeps() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.done
}

// taking marks a take of the lock at path in progress until the returned
// func runs.
func (a *arrivals) taking(path string) func() {
	a.mu.Lock()
	a.inTake[path]++
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		a.inTake[path]--
		a.mu.Unlock()
	}
}

// parker is the fileLock.park of a take of the lock at path that holds t.
func (a *arrivals) parker(path string, t *queueTicket) func() {
	return func() { a.park(path, t) }
}

// park keeps t, the ticket of the lock at path the command just dropped,
// for the command's next take, for returnWindow at most. It leaves the
// queue instead when the command ended or another of its takes of the lock
// waits already (that take has its own ticket).
func (a *arrivals) park(path string, t *queueTicket) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.done || a.inTake[path] > 0 {
		t.leave()
		return
	}
	if old := a.parked[path]; old != nil { // one place per lock: keep the newest
		old.timer.Stop()
		old.t.leave()
	}
	p := &parkedTicket{t: t}
	p.timer = time.AfterFunc(returnWindow, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.parked[path] == p { // not claimed or left meanwhile
			delete(a.parked, path)
			p.t.leave()
		}
	})
	a.parked[path] = p
}
