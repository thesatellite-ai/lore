package gitref

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/errs"
)

// leftLockRepo is a git repository holding one new file and a lock file at
// .git/index.lock with body, ten minutes old, as a killed git leaves it.
func leftLockRepo(t *testing.T, body string) (dir, lock string) {
	t.Helper()
	dir = t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock = filepath.Join(dir, ".git", "index.lock")
	if err := os.WriteFile(lock, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(lock, at, at); err != nil {
		t.Fatal(err)
	}
	return dir, lock
}

// TestExecTakesOverALeftIndexLock (bug hunt H-311): Exec's git calls (the
// live rows' commits and ref moves in a code repo) get past a lock a
// killed git left, and name one lore must not remove.
func TestExecTakesOverALeftIndexLock(t *testing.T) {
	ctx := context.Background()
	dir, lock := leftLockRepo(t, "")
	if _, err := (Exec{}).Run(ctx, Invocation{Dir: dir, Args: []string{"add", "--", "a.txt"}}); err != nil {
		t.Fatalf("git add past a left empty lock: %v", err)
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the left lock is still there: %v", err)
	}
	dir, lock = leftLockRepo(t, "partial")
	_, err := (Exec{}).Run(ctx, Invocation{Dir: dir, Args: []string{"add", "--", "a.txt"}})
	if !errs.Has(err, errs.StoreLocked) || Stderr(err) == "" {
		t.Fatalf("a lock with content: err = %v, want E_STORE_LOCKED over git's *Error", err)
	}
	if _, serr := os.Stat(lock); serr != nil {
		t.Fatalf("a lock with content was removed: %v", serr)
	}
}
