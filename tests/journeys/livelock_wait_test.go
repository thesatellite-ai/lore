//go:build journeys && !windows

package journeys

// livelock_wait_test.go — several sessions in one clone queue on
// .git/lore/live.lock; a command that waits more than a second says which
// command holds the lock and how long it waited (devco:D-1043, issue #226
// item 4). Before, `lore task list` behind a held lock printed nothing for
// up to 30 s and looked like a hang.
//
//	another session holds live.lock (holder line: `lore task add`, its pid)
//	lore task list ── waits ──▶ "waiting for the live lock (…) held by `lore task add`, pid N"
//	holder lets go ──────────▶ "got the live lock after …s", the list answers

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneyLiveLockWaitNamesTheHolder(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	ana := w.Persona("Ana Diaz", "ana@widgets.example")
	remote := w.Remote("github.com/widgets/lockwait")
	var a *teamharness.Clone

	w.Step("day1/a-project-with-a-live-task", func() {
		a = ana.Laptop().Clone(remote, "lockwait")
		a.WriteFile("README.md", "lockwait\n")
		a.CommitAll("init")
		a.Git("push", "-q", "origin", "HEAD:main")
		ana.Laptop().LoreIn(a, "init", "--non-interactive", "--name=lockwait").OK(t)
		ana.Laptop().LoreIn(a, "task", "add", "--title", "ship the widget").OK(t)
	})

	w.Step("day1/a-command-behind-a-held-live-lock-says-whom-it-waits-for", func() {
		path := filepath.Join(a.Dir, ".git", "lore", "live.lock")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
		holder := fmt.Sprintf("%d %s lore task add\n", os.Getpid(), time.Now().UTC().Format(time.RFC3339Nano))
		if err := f.Truncate(0); err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt([]byte(holder), 0); err != nil {
			t.Fatal(err)
		}
		go func() {
			// let go only once the command waits in the lock's queue, and
			// then past the second after which it says so: a command slow
			// to start would find the lock free and say nothing (devco:D-1181)
			queue := filepath.Join(a.Dir, ".git", "lore", "live.queue")
			for deadline := time.Now().Add(testtime.Scale(time.Minute)); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if waiting, _ := os.ReadDir(queue); len(waiting) > 0 {
					break
				}
			}
			time.Sleep(2500 * time.Millisecond)
			_ = f.Truncate(0)
			_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		}()
		ana.Laptop().LoreIn(a, "task", "list").OK(t).Says(t,
			fmt.Sprintf("lore: waiting for the live lock (%s) held by `lore task add`, pid %d, since ", path, os.Getpid()),
			"lore: got the live lock after ",
			"ship the widget",
		)
	})

	w.Step("day1/an-uncontended-command-says-nothing-about-the-lock", func() {
		ana.Laptop().LoreIn(a, "task", "list").OK(t).Never(t, "waiting for the live lock", "got the live lock")
	})
}
