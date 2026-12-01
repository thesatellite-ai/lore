package gitlock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/lockholder"
	"github.com/thesatellite-ai/lore/model/errs"
)

// lockIn puts a lock file at <dir>/.git/index.lock with body, last changed
// age ago, as a killed git leaves it.
func lockIn(t *testing.T, dir, body string, age time.Duration) string {
	t.Helper()
	p := filepath.Join(dir, ".git", "index.lock")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(p, at, at); err != nil {
		t.Fatal(err)
	}
	return p
}

// stderrFor is git's message for a lock it could not create.
func stderrFor(p string) string {
	return "fatal: Unable to create '" + p + "': File exists.\n\nAnother git process seems to be running in this repository"
}

// TestPathReadsGitsMessage: the lock path comes from git's own message,
// for the index and a ref, made absolute against the call's folder.
func TestPathReadsGitsMessage(t *testing.T) {
	cases := map[string]string{
		stderrFor("/w/acme/.git/index.lock"): "/w/acme/.git/index.lock",
		"error: cannot lock ref 'refs/heads/main': Unable to create '/w/acme/.git/refs/heads/main.lock': File exists.": "/w/acme/.git/refs/heads/main.lock",
		stderrFor(".git/index.lock"):  "/w/acme/.git/index.lock",
		"fatal: not a git repository": "",
	}
	for stderr, want := range cases {
		if got := Path(stderr, "/w/acme"); got != filepath.FromSlash(want) && !(want == "" && got == "") {
			t.Errorf("Path(%q) = %q, want %q", stderr, got, want)
		}
	}
}

// TestHandleTakesOverALeftEmptyLock: an empty lock no git holds is removed,
// the call runs again, and the person is told in one line.
func TestHandleTakesOverALeftEmptyLock(t *testing.T) {
	dir := t.TempDir()
	p := lockIn(t, dir, "", 10*time.Minute)
	var said []string
	ctx := lockholder.WithNotice(context.Background(), func(l string) { said = append(said, l) })
	retry, err := Handle(ctx, dir, stderrFor(p), errors.New("git add exited 128"))
	if !retry || err != nil {
		t.Fatalf("Handle = %v, %v; want a retry", retry, err)
	}
	if _, serr := os.Stat(p); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("the left lock is still there: %v", serr)
	}
	if len(said) != 1 || !strings.Contains(said[0], "removed "+p) {
		t.Fatalf("said %q, want one line naming the lock", said)
	}
}

// TestHandleNamesALockWithContent: a lock with content is never removed;
// the error is E_STORE_LOCKED naming the file, its rm, git's error under
// it, and kept through an E_INTERNAL wrap.
func TestHandleNamesALockWithContent(t *testing.T) {
	dir := t.TempDir()
	p := lockIn(t, dir, "DIRC partial", 10*time.Minute)
	cause := errors.New("git commit exited 128")
	retry, err := Handle(context.Background(), dir, stderrFor(p), cause)
	if retry || !errs.Has(err, errs.StoreLocked) || !errors.Is(err, cause) {
		t.Fatalf("Handle = %v, %v; want E_STORE_LOCKED over git's error", retry, err)
	}
	w := errs.Wrap(errs.Internal, "git: commit the batch", errors.Join(err, errors.New("undo")))
	if w.Code != errs.StoreLocked || !strings.Contains(w.Message, "git: commit the batch: git's lock file "+p) || !strings.Contains(w.Hint, "rm "+p) {
		t.Fatalf("wrapped = %+v", w)
	}
	if _, serr := os.Stat(p); serr != nil {
		t.Fatalf("a lock with content was removed: %v", serr)
	}
}

// TestFreshEmptyLockIsNotStale: an empty lock younger than staleAfter may
// belong to a git that just created it; content is never stale.
func TestFreshEmptyLockIsNotStale(t *testing.T) {
	p := lockIn(t, t.TempDir(), "", 0)
	st := readLock(p, time.Now())
	if st.stale() {
		t.Fatalf("a lock created just now counts as left behind: %+v", st)
	}
	st.age = staleBlind
	if !st.stale() {
		t.Fatalf("an empty lock %s old no git holds is not stale: %+v", staleBlind, st)
	}
	st.size = 1
	if st.stale() {
		t.Fatalf("a lock with content counts as stale: %+v", st)
	}
}

// TestHandleIgnoresOtherFailures: a failure that is not a lock leaves
// git's own error alone.
func TestHandleIgnoresOtherFailures(t *testing.T) {
	if retry, err := Handle(context.Background(), t.TempDir(), "fatal: not a git repository", errors.New("x")); retry || err != nil {
		t.Fatalf("Handle = %v, %v", retry, err)
	}
}
