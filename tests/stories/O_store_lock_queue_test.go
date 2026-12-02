//go:build stories && !windows

package stories

// O_store_lock_queue_test.go — devco:D-1061 (bug hunt H-324, owner
// decision 12): writers waiting for a store lock were not served in the
// order they came, so with many agent sessions writing one store a writer
// could lose every round, and each gave up with E_STORE_LOCKED after 10 s.
// Now the waiters queue (first come, first served) and the default
// store.lock_timeout is 30 s. devco:D-1066 (H-329): a writer keeps its
// place between its two takes of the lock, so the order is strict.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// oMemID finds a memory id in a command's output.
var oMemID = regexp.MustCompile(`mem_[0-9a-f]{32}`)

// oHoldLock takes the OS lock on path the way another lore process does
// and returns its release.
func oHoldLock(t *testing.T, path string) func() {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release := func() {
		once.Do(func() {
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			_ = f.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// oQueued counts the writers waiting in the queue folder q.
func oQueued(q string) int {
	ents, _ := os.ReadDir(q)
	return len(ents)
}

func TestStoryOStoreLockQueue(t *testing.T) {
	s := New(t, "O")
	m := s.Person("Alice Example", "alice@example.test")
	app := s.Seed(s.Remote("github.com/alice-example/demo-app"), func(dir string) { PlainRepo(t, dir) })
	me := s.Remote("github.com/alice-example/me")
	h := m.Clone(app, "demo-app")
	m.LoreIn(h, "init", "--name", "demo-app", "--yes").OK(t)
	m.LoreIn(h, "store", "init", "--name", "me", "--url", me.SSHURL(), "--yes").OK(t)
	m.LoreIn(h, "memory", "add", "--body", "first note", "--to", "me").OK(t)
	clones := m.ClonesOfStore(me)
	if len(clones) != 1 {
		t.Fatalf("store clones of me: %v", clones)
	}
	clone := clones[0]
	lock := filepath.Join(clone, ".git", "lore", "lock")
	queue := lock + ".queue"

	s.Step("D-1061/a-write-waits-out-a-12s-hold", func() {
		release := oHoldLock(t, lock)
		timer := time.AfterFunc(12*time.Second, release)
		defer timer.Stop()
		m.LoreIn(h, "memory", "add", "--body", "behind a long write", "--to", "me").OK(t).
			Says(t, "waiting for the store lock", "got the store lock after").Never(t, "E_STORE_LOCKED")
	})

	s.Step("D-1061/writers-take-the-lock-in-arrival-order", func() {
		const writers = 6
		// one clone per writer: writers in one clone queue on its live lock
		// first, so only writers of different repos meet at the store lock
		repos := make([]*teamharness.Clone, writers)
		for i := range repos {
			repos[i] = m.Clone(app, fmt.Sprintf("demo-app-%d", i))
			m.LoreIn(repos[i], "init", "--name", "demo-app", "--yes").OK(t)
		}
		release := oHoldLock(t, lock)
		results := make([]teamharness.Result, writers)
		var wg sync.WaitGroup
		for i := range writers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				// m.Actor.Lore, not m.LoreIn: LoreIn keeps a results list that is not safe across goroutines
				results[i] = m.Actor.Lore(repos[i].Dir, "memory", "add", "--body", fmt.Sprintf("queued writer %d", i), "--to", "me")
			}()
			// the next writer comes once this one waits in the queue
			start := time.Now()
			for oQueued(queue) < i+1 && time.Since(start) < 3*time.Second {
				time.Sleep(20 * time.Millisecond)
			}
			t.Logf("writer %d: %d in the queue after %s", i, oQueued(queue), time.Since(start).Round(time.Millisecond))
		}
		release()
		wg.Wait()
		ids := make([]string, writers)
		for i, r := range results {
			r.OK(t)
			if ids[i] = oMemID.FindString(r.Out()); ids[i] == "" {
				t.Fatalf("writer %d printed no id: %s", i, r)
			}
		}
		// the store's commits are the order the writers held the lock in
		log := s.Git(clone, "log", "--reverse", "--name-only", "--format=")
		var served []int
		for _, line := range strings.Split(log, "\n") {
			if i := slices.Index(ids, oMemID.FindString(line)); i >= 0 && !slices.Contains(served, i) {
				served = append(served, i)
			}
		}
		// A write takes the store lock twice (to open the store, then to
		// write) and keeps its place in the queue between the two takes
		// (devco:D-1066), so the writes are served strictly in arrival
		// order, also on a loaded machine where a writer is slow between
		// its takes. Before, a writer had no place between them and the
		// writers after it could write first (the v0.1.82 gate: [1 2 0 3 4 5]).
		if len(served) != writers {
			t.Fatalf("found %d of the %d writers' rows in the store's history: %v", len(served), writers, served)
		}
		for pos, i := range served {
			if pos != i {
				t.Fatalf("the writers held the store lock in the order %v: writer %d came %d but was served %d (strict arrival order)", served, i, i+1, pos+1)
			}
		}
		t.Logf("arrival order 0..5, served %v", served)
		if n := oQueued(queue); n != 0 {
			t.Fatalf("%d tickets left in %s", n, queue)
		}
	})
}
