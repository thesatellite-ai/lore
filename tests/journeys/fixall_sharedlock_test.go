//go:build journeys && !windows

package journeys

// fixall_sharedlock_test.go — H-367 (devco:D-1102): Dana's six repos are
// already on the current format and all attach one shared store, acme,
// beside her personal store. `lore fix --all --migrate --jobs 8` runs the
// six side by side, and a store's lock is taken in turns; when a turn came
// later than store.lock_timeout, the repo failed its migrate step with
// E_STORE_LOCKED and the false "rows still in the lore 0.1.17 format",
// though it needed no migration. A process that keeps acme's lock longer
// than store.lock_timeout (2 s here) plays the late turn, so the run is
// the same every time.
//
// Now: the migrate step of a current repo opens no store ("current" from
// the files on disk), and a child of --all running beside others waits its
// turn for a store lock (LORE_LOCK_WAIT, up to 5 min), so every repo is ok
// on its first run, none is run a second time alone.

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneyFixAllSharedStoreWaitsItsTurn(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	dana := w.Persona("Dana Reyes", "dana@widgets.example")
	lap := dana.Laptop()
	me := w.Remote("github.com/dana-reyes/lore-me")
	acme := w.Remote("github.com/widgets/acme-notes")
	var repos []*teamharness.Clone

	w.Step("day1/six-current-repos-share-one-store", func() {
		lap.Lore(lap.Home, "store", "init", "--name", "me", "--url", me.SSHURL(), "--yes").OK(t)
		for i, name := range []string{"api", "web", "jobs", "billing", "search", "admin"} {
			c := lap.Clone(w.Remote("github.com/widgets/"+name), name)
			lap.LoreIn(c, "init").OK(t)
			if i == 0 {
				lap.LoreIn(c, "store", "init", "--name", "acme", "--url", acme.SSHURL(), "--yes").OK(t)
			} else {
				lap.LoreIn(c, "store", "add", "--name", "acme", "--url", acme.SSHURL(), "--yes").OK(t)
			}
			lap.LoreIn(c, "rule", "add", "--body", name+": keep handlers small", "--to", "acme", "--yes").OK(t)
			c.CommitAll("lore set up")
			repos = append(repos, c)
		}
		lap.Lore(lap.Home, "config", "set", "--key", "store.lock_timeout", "--value", "2s").OK(t)
	})

	w.Step("day1/fix-all-migrate-waits-for-the-shared-lock", func() {
		release := holdStoreLock(t, lap.Home, "acme-notes", 5*time.Second)
		defer release()
		r := lap.Lore("", "fix", "--all", "--migrate", "--jobs", "8", "--yes", "--dirs", filepath.Dir(repos[0].Dir)).OK(t)
		r.Says(t, "6 repo(s), 6 ok, 0 failed")
		r.Never(t, "E_STORE_LOCKED", "FAILED", "second run", "0.1.17 format", "could not run")
		for _, c := range repos {
			r.Says(t, "== "+c.Dir+"\n", "migrate ("+filepath.Join(c.Dir, ".lore", "data")+"): current")
		}
	})

	w.Step("day1/a-current-repo-migrates-nothing-and-opens-no-store", func() {
		// the lock stays held past store.lock_timeout: only a migrate step
		// that opens no store answers "current" (the steps after it wait)
		release := holdStoreLock(t, lap.Home, "acme-notes", time.Minute)
		defer release()
		r := lap.LoreIn(repos[1], "fix", "--migrate", "--dry-run")
		r.Says(t, "migrate ("+filepath.Join(repos[1].Dir, ".lore", "data")+"): current")
		r.Never(t, "FAILED migrate")
	})
}

// holdStoreLock takes the store lock of the store clone under home whose
// folder is named name (as another lore process would: the OS lock on
// .git/lore/lock) and releases it after hold, or when the returned func
// runs, whichever is first.
func holdStoreLock(t *testing.T, home, name string, hold time.Duration) func() {
	t.Helper()
	var lock string
	_ = filepath.WalkDir(filepath.Join(home, ".lore", "stores"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == "lock" && strings.HasSuffix(filepath.Dir(p), filepath.Join(name, ".git", "lore")) {
			lock = p
		}
		return nil
	})
	if lock == "" {
		t.Fatalf("no store lock for %s under %s", name, home)
	}
	f, err := os.OpenFile(lock, os.O_RDWR, 0) // #nosec G304 -- the test's own sandbox
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	unlock := func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }
	timer := time.AfterFunc(hold, unlock)
	var once sync.Once
	release := func() {
		once.Do(func() {
			timer.Stop()
			unlock()
			_ = f.Close()
		})
	}
	t.Cleanup(release)
	return release
}
