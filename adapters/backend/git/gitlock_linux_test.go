//go:build linux

package git

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/gitlock"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/store"
)

// liveGit starts a git that runs in dir until the test ends (a hash-object
// reading stdin): a running git that may hold the repository's locks.
func liveGit(t *testing.T, dir string) (*exec.Cmd, io.WriteCloser) {
	t.Helper()
	bin, err := lookGit(DefaultBinary)
	if err != nil {
		t.Fatal(err)
	}
	cmd := &exec.Cmd{Path: bin, Args: []string{bin, "hash-object", "--stdin"}, Dir: dir}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		_ = cmd.Wait()
	})
	return cmd, in
}

// TestHeldLockWaitsThenNamesTheHolder: a lock in a repository where a git
// runs is never removed, however old: the write waits gitlock.Wait, then
// fails E_STORE_LOCKED naming the file and the git's command and pid.
func TestHeldLockWaitsThenNamesTheHolder(t *testing.T) {
	old := gitlock.Wait
	gitlock.Wait = 300 * time.Millisecond
	t.Cleanup(func() { gitlock.Wait = old })
	b, g := clone(t, newRemote(t, true)), newGen(t)
	lock := leaveLock(t, b.Dir(), "index.lock", "", 10*time.Minute)
	holder, _ := liveGit(t, b.Dir())
	start := time.Now()
	err := b.Write(context.Background(), []store.Change{{Row: g.row(newID(t), "a", hlc.HLC{})}})
	if !errs.Has(err, errs.StoreLocked) {
		t.Fatalf("err = %v, want E_STORE_LOCKED", err)
	}
	if took := time.Since(start); took < gitlock.Wait {
		t.Fatalf("gave up after %s, before the %s wait", took, gitlock.Wait)
	}
	var e *errs.Error
	pid := strconv.Itoa(holder.Process.Pid)
	if !errors.As(err, &e) || !strings.Contains(e.Message, lock) || !strings.Contains(e.Message, "`git hash-object`, pid "+pid) || !strings.Contains(e.Hint, "kill "+pid) {
		t.Fatalf("message %q hint %q: want the lock and its holder", e.Message, e.Hint)
	}
	if _, serr := os.Stat(lock); serr != nil {
		t.Fatalf("a held lock was removed: %v", serr)
	}
}

// TestHeldLockReleasedWhileWaiting: the holder lets go within the wait, so
// the write runs again and commits, with nothing said.
func TestHeldLockReleasedWhileWaiting(t *testing.T) {
	b, g := clone(t, newRemote(t, true)), newGen(t)
	lock := leaveLock(t, b.Dir(), "index.lock", "", 10*time.Minute)
	_, in := liveGit(t, b.Dir())
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = os.Remove(lock)
		_ = in.Close()
	}()
	var n notices
	if err := b.Write(n.ctx(), []store.Change{{Row: g.row(newID(t), "a", hlc.HLC{})}}); err != nil {
		t.Fatalf("a write whose lock was let go within the wait failed: %v", err)
	}
	if got := n.all(); got != "" {
		t.Fatalf("a normal wait said %q", got)
	}
}
