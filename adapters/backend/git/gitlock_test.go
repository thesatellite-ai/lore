package git

// Tests of a git lock file left in a store clone, through the store
// backend's writes (bug hunt H-311, devco:D-1048; the rule is
// adapters/gitlock's): before, one leftover empty .git/index.lock made
// every write to the store fail with a bare E_INTERNAL "git: commit the
// batch".

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/lockholder"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/store"
)

// leaveLock puts a lock file a killed git would leave at <clone>/.git/name,
// with body, last changed age ago.
func leaveLock(t *testing.T, dir, name, body string, age time.Duration) string {
	t.Helper()
	p := filepath.Join(dir, ".git", name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	return p
}

// notices is a run's lock notice lines, collected.
type notices struct {
	mu    sync.Mutex
	lines []string
}

func (n *notices) ctx() context.Context {
	return lockholder.WithNotice(context.Background(), func(l string) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.lines = append(n.lines, l)
	})
}

func (n *notices) all() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return strings.Join(n.lines, "\n")
}

// TestLeftEmptyIndexLockIsTakenOver: an empty index.lock no git holds is
// removed, the write commits, and the run says so once.
func TestLeftEmptyIndexLockIsTakenOver(t *testing.T) {
	b, g := clone(t, newRemote(t, true)), newGen(t)
	lock := leaveLock(t, b.Dir(), "index.lock", "", 10*time.Minute)
	before := gitT(t, b.Dir(), "rev-list", "--count", "HEAD")
	var n notices
	if err := b.Write(n.ctx(), []store.Change{{Row: g.row(newID(t), "a", hlc.HLC{})}}); err != nil {
		t.Fatalf("a write with a left empty index.lock failed: %v", err)
	}
	if after := gitT(t, b.Dir(), "rev-list", "--count", "HEAD"); after == before {
		t.Fatalf("no commit made (%s commits)", after)
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the left lock is still there: %v", err)
	}
	if got := n.all(); !strings.Contains(got, "removed "+lock) || !strings.Contains(got, "ended without releasing it") || strings.Count(got, "\n") != 0 {
		t.Fatalf("notice = %q, want one line naming the removed lock", got)
	}
}

// TestLockWithContentIsRefusedNamed: a lock that holds content is never
// removed; the write fails E_STORE_LOCKED naming the file and how to clear
// it, not E_INTERNAL "git: commit the batch".
func TestLockWithContentIsRefusedNamed(t *testing.T) {
	b, g := clone(t, newRemote(t, true)), newGen(t)
	lock := leaveLock(t, b.Dir(), "index.lock", "DIRC partial", 10*time.Minute)
	err := b.Write(context.Background(), []store.Change{{Row: g.row(newID(t), "a", hlc.HLC{})}})
	if !errs.Has(err, errs.StoreLocked) {
		t.Fatalf("err = %v, want E_STORE_LOCKED", err)
	}
	var e *errs.Error
	if !errors.As(err, &e) || !strings.Contains(e.Message, "commit the batch") || !strings.Contains(e.Message, lock) || !strings.Contains(e.Hint, "rm "+lock) {
		t.Fatalf("message %q hint %q: want the step, the lock file and its rm", e.Message, e.Hint)
	}
	if _, serr := os.Stat(lock); serr != nil {
		t.Fatalf("a lock with content was removed: %v", serr)
	}
	if status := gitT(t, b.Dir(), "--no-optional-locks", "status", "--porcelain"); status != "" {
		t.Fatalf("the refused batch left files behind:\n%s", status)
	}
}
