package rowfs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/adapters/lockholder"
	"github.com/thesatellite-ai/lore/adapters/locktrace"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/store"
)

// DefaultLockTimeout is how long a writer waits for the store lock before
// failing with E_STORE_LOCKED (`store.lock_timeout`, spec 6.2).
// ds:def id=sync-locktimeout-yztbqwrs owner=@khanakia stability=stable desc="how long a write waits for the store lock (store.lock_timeout default)"
const DefaultLockTimeout = 30 * time.Second

// EnvLockWait lengthens every store lock wait of this process (never a
// try, WithTryWait) to the duration it names, when that is longer than
// the wait the store or store.lock_timeout gives. Why (devco:D-1102): lore
// fix --all runs each repo in its own lore process beside the others, and
// repos sharing a store (the personal store, an org store) take its lock
// in turns; a repo whose turn came after 30 s failed E_STORE_LOCKED
// although nothing was wrong. The parent sets it for its children; a
// person can set it for one command too.
const EnvLockWait = "LORE_LOCK_WAIT"

// MaxLockWait caps LORE_LOCK_WAIT, as store.lock_timeout is capped: a typo
// must not hang a command for hours behind a stuck lock.
const MaxLockWait = 10 * time.Minute

// EnvLockWaitOf is the wait LORE_LOCK_WAIT's value v names: a Go duration
// in (0, MaxLockWait]; anything else is 0 (no change).
func EnvLockWaitOf(v string) time.Duration {
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil || d <= 0 || d > MaxLockWait {
		return 0
	}
	return d
}

// lockPoll is how often a waiting writer retries the OS lock. Short,
// because writers in one process are already queued on the in-process gate
// (Root.gate) and only cross-process waits poll.
const lockPoll = 5 * time.Millisecond

// errLockBusy is the per-OS primitives' "another handle holds it".
var errLockBusy = errors.New("rowfs: lock busy")

// fileLock is one held OS lock (flock on Unix, LockFileEx on Windows).
//
// Why an OS lock and not the file's existence: the kernel drops it when the
// holder exits or crashes, so a killed lore can never leave a store locked,
// and the file is never deleted to "reclaim" it (deleting a locked file
// lets a third process lock a fresh one; processlock/flock.go).
type fileLock struct {
	file *os.File
	// path is the lock file, for the test builds' lock trace (locktrace).
	path string
	// unlock drops the OS lock before the close. Every platform sets it: a
	// close alone leaves the lock held while a forked child still has a copy
	// of the descriptor (lock_flock.go).
	unlock func() error
	// park, when set, keeps the holder's queue ticket for the command's next
	// take once the lock is dropped (arrivals.park, devco:D-1066).
	park func()
}

// release drops the lock; closing always runs.
func (l *fileLock) release() error {
	if l.path != "" { // a probe (lockprobe.go) never reported a take
		locktrace.Lock(locktrace.Released, l.path)
	}
	var unlockErr error
	if l.unlock != nil {
		unlockErr = l.unlock()
	}
	err := errors.Join(unlockErr, l.file.Close())
	if l.park != nil {
		l.park()
	}
	return err
}

// writeHolder records the holder's pid, time and command in the lock file
// (lockholder.Line), for `lore doctor` and for a command waiting on it;
// nothing decides on it.
func writeHolder(f *os.File) error { return lockholder.Write(f, time.Now()) }

// acquireFile takes the OS lock at path, polling until wait has passed or
// ctx ends. A timeout is store.ErrLocked (E_STORE_LOCKED).
//
// With a queue (lockqueue.go) the waiters take the lock in arrival order: a
// writer that finds nobody waiting and the lock free takes it at once, one
// that has to wait joins the queue and tries the lock only while it is the
// first in it. Without one (the zero lockQueue) every waiter polls.
func acquireFile(ctx context.Context, path string, wait time.Duration, q lockQueue) (*fileLock, error) {
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return nil, errs.FileIO("create the lock folder", filepath.Dir(path), err)
	}
	start := time.Now()
	deadline := start.Add(wait)
	// a wait past lockholder.NoticeAfter says who holds the lock (devco:D-1043)
	w := lockholder.Begin(ctx, "the store lock", path, start)
	ordered := q.usable()
	// arrival is when this command first came for the lock: now, or the
	// arrival of its earlier take (a write opens the store under the lock,
	// then writes under it), so its second take keeps its place
	arrival := commandArrival(ctx, path, start)
	// ticket is this waiter's place in the queue once it had to wait; until
	// then (and for a lock without a queue) it tries the lock directly. A
	// command that held the lock a moment ago still has its place: it takes
	// that ticket back instead of queueing behind the writers that came
	// after it (devco:D-1066).
	var ticket *queueTicket
	cmd := commandArrivals(ctx)
	if ordered && cmd != nil {
		ticket = cmd.claim(path)
		defer cmd.taking(path)()
	}
	kept := false
	defer func() {
		if ticket != nil && !kept {
			ticket.leave()
		}
	}()
	for waited := false; ; waited = true {
		poll := lockPoll
		// A newcomer goes behind the writers already waiting, also when the
		// lock happens to be free at this moment: the first of them takes it.
		try := ticket == nil && (!ordered || q.empty())
		if ticket != nil {
			// The first tries the lock; the second polls as often, so it
			// takes over the moment the first is served; the rest look
			// less often (nothing can reach them before two releases).
			ahead := q.ahead(ticket, time.Now(), queueNear)
			try = ahead == 0
			if ahead >= queueNear {
				poll = queuePoll
			}
		}
		if try {
			l, err := tryLock(path)
			if err == nil {
				l.path = path
				if ordered && cmd != nil && cmd.keeps() {
					// The command keeps its place while it holds the lock
					// and for its next take: a write takes the lock twice
					// (open, then write), and between the two the writers
					// that came after it must not go first.
					if ticket == nil {
						ticket, _ = q.join(arrival) // no ticket: only unordered
					}
					if ticket != nil {
						kept = true
						l.park = cmd.parker(path, ticket)
					}
				}
				locktrace.Lock(locktrace.Taken, path)
				w.Got(time.Now())
				return l, nil
			}
			if errs.CodeOf(err) == errs.SymlinkDB {
				return nil, err
			}
			if !errors.Is(err, errLockBusy) {
				return nil, errs.FileIO("take the store lock", path, err)
			}
		}
		if !waited {
			locktrace.Lock(locktrace.Busy, path)
		}
		// A done ctx is the answer before the hold timeout: under load the
		// wait left to this call (the caller's budget minus its gate wait)
		// can be spent already, and a cancelled caller is told it was
		// cancelled, not that the store is locked.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		now := time.Now()
		if !now.Before(deadline) {
			return nil, heldErr(path, wait, now)
		}
		if ordered && ticket == nil {
			// Queue from the first wait on. A queue that cannot be joined
			// (its folder cannot be made) only loses the order: the OS
			// lock decides who writes, so this waiter polls like before.
			t, err := q.join(arrival)
			if err != nil {
				ordered = false
			} else {
				ticket = t
				w.Ahead = func() int { return q.ahead(t, time.Now(), 0) }
				continue // first in the queue? then try at once, not a poll later
			}
		}
		w.Tick(now)
		t := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

// LockFile takes the same OS lock as the store lock (flock on Unix,
// LockFileEx on Windows) on any path, waiting up to wait, for a file that
// several lore processes rewrite (~/.lore/config.yaml). The kernel drops it
// when the holder dies. The caller makes the folder (with its own mode);
// a timeout is E_STORE_LOCKED. These locks are held for one small rewrite
// by a few commands, so their waiters are not queued (lockqueue.go orders
// the store lock's).
func LockFile(ctx context.Context, path string, wait time.Duration) (release func() error, err error) {
	l, err := acquireFile(ctx, path, wait, lockQueue{})
	if err != nil {
		return nil, err
	}
	return l.release, nil
}

// refuseLinkedLock refuses a lock file that is a symbolic link
// (E_SYMLINK_DB). Taking the lock truncates the file and writes the holder
// line into it, and .lore/lock sits inside the repository, where a cloned
// repository can commit a symlink (a .gitignore entry does not stop a
// committed file): following it would overwrite whatever file it points
// at. The per-OS tryLock calls this before opening; on Unix the open also
// carries O_NOFOLLOW, so a link swapped in after this check still fails.
func refuseLinkedLock(path string) error {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return nil // missing: created as a regular file; other errors: the open reports them
	}
	return errs.New(errs.SymlinkDB, "rowfs: refusing the store lock "+path+": it is a symbolic link").
		WithHint("lore never writes its lock through a link; remove " + path + " (lore creates a plain one)")
}

// heldErr is the E_STORE_LOCKED error of a wait for the lock at path that
// ran out: it names the holder (lockholder.Held), so the person sees which
// command kept it.
func heldErr(path string, wait time.Duration, now time.Time) error {
	return errs.Wrap(errs.StoreLocked, "rowfs: "+lockholder.Held("the store lock", path, wait, now), store.ErrLocked).
		WithHint("retry once it ends; `lore doctor` names the holder")
}

// lockedErr is the E_STORE_LOCKED error after waiting wait.
func lockedErr(wait time.Duration) error {
	return errs.Wrap(errs.StoreLocked, "rowfs: the store lock stayed held for "+wait.String(), store.ErrLocked).
		WithHint("retry; `lore doctor` names the holder")
}
