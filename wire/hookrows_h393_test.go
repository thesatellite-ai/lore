package wire

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/gitfast"
	"github.com/thesatellite-ai/lore/model/errs"
	opscheck "github.com/thesatellite-ai/lore/ops/check"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// TestColdCommitCheckFillsNoCacheD1131 is devco:D-1131 (bug hunt H-393):
// the first commit check after lore's caches were emptied spent most of
// its time (~1.4 s of ~2.5 s on a store of the measured shape A) filling
// the SQLite row cache of every attached store, though it reads the secret
// rules, the allows and the leak index's rows from the row files. The
// hook's open is row-only now: no store's cache is filled, and the check
// still reads every row (a passage of a store note in the message is
// refused, with the caches emptied again).
func TestColdCommitCheckFillsNoCacheD1131(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	mira, _ := keptCheckWorld(t)
	ctx := context.Background()
	repo, err := os.Getwd() // keptCheckWorld runs the checks from the client repo
	if err != nil {
		t.Fatal(err)
	}
	msg := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	check := func(text string) (*App, error) {
		t.Helper()
		if err := os.RemoveAll(filepath.Join(mira, cacheDir)); err != nil { // cold: every cache gone
			t.Fatal(err)
		}
		if err := os.WriteFile(msg, []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		l, ok := StandaloneOptions(repo, mira, repo, "test").Local.Leaks.(*standaloneLeaks)
		if !ok {
			t.Fatal("no standalone leak checker")
		}
		_, cerr := l.CheckLeaks(ctx, opscheck.LeaksIn{CommitMsg: msg})
		a, aerr := l.appOf()
		if aerr != nil {
			t.Fatal(aerr)
		}
		t.Cleanup(func() { _ = a.Close() })
		return a, cerr
	}
	unfilled := func(what string, a *App) {
		t.Helper()
		a.mu.Lock()
		st := a.st
		a.mu.Unlock()
		if st == nil {
			t.Fatalf("%s: the check never opened the stores; want the row-only open of a cold check", what)
		}
		if !st.refreshPending {
			t.Errorf("%s: the commit check filled the caches of the stores it opened; want a row-only open (no cache refresh)", what)
		}
		for _, name := range append(st.eng.Stores(), store.SourceRepo) {
			if cur, err := st.caches.Cursor(ctx, name); err == nil && cur != "" {
				t.Errorf("%s: store %s's cache was filled (cursor %q); want it left for a command that queries it", what, name, cur)
			}
		}
	}

	a, err := check("Fix the checkout page")
	if err != nil {
		t.Fatalf("a clean message: %v", err)
	}
	unfilled("a clean message", a)

	a, err = check("Note: the harbor warehouse vendor is paid one week late on purpose every quarter")
	if !errs.Has(err, errs.LeakBlocked) {
		t.Fatalf("a message carrying a store note's passage passed (%v), want E_LEAK_BLOCKED: the row-only open must read every row", err)
	}
	unfilled("a refused message", a)
}

// TestBranchTipVerifiedOnceD1131 is devco:D-1131 (bug hunt H-393): each
// folder of a store asked the code repo for the default branch's tip
// (and a parent layer's branch) with a `git rev-parse` of its own, 36 on a
// code branch's first note with a store of the measured shape A. A tip
// read from its ref file that git already said is a commit is that commit
// now; a moved ref is verified again, a tag that names no commit is not
// one.
func TestBranchTipVerifiedOnceD1131(t *testing.T) {
	ctx := context.Background()
	top := plainRepoD1128(t)
	gitIn := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", top, "-c", "user.name=Ada", "-c", "user.email=ada@acme.example"}, args...)...).CombinedOutput() // #nosec G204 -- fixed git args
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	gitIn("commit", "-q", "--allow-empty", "-m", "one")
	gitIn("branch", "-M", "main")
	t.Setenv(gitfast.EnvOff, "0") // every answer a git process, as where git itself reads
	count, reset := countGitOnPath(t)
	reset()
	one := gitIn("rev-parse", "HEAD")
	reset()
	for range 5 { // five folders, each its own pass
		if at, ok := liveRefCommit(ctx, top, "refs/heads/main"); !ok || at != one {
			t.Fatalf("refs/heads/main = %q %v, want %s", at, ok, one)
		}
	}
	if n := count("rev-parse"); n != 1 {
		t.Errorf("five folders asked the same branch tip with %d git rev-parse, want 1", n)
	}
	gitIn("commit", "-q", "--allow-empty", "-m", "two")
	two := gitIn("rev-parse", "HEAD")
	reset()
	if at, ok := liveRefCommit(ctx, top, "refs/heads/main"); !ok || at != two {
		t.Fatalf("the moved branch = %q %v, want %s", at, ok, two)
	}
	if n := count("rev-parse"); n != 1 {
		t.Errorf("a moved branch was answered with %d git rev-parse, want 1 (its new tip verified)", n)
	}
	blob := gitIn("hash-object", "-w", "--stdin")
	gitIn("update-ref", "refs/tags/blob", blob)
	for range 2 {
		if at, ok := liveRefCommit(ctx, top, "refs/tags/blob"); ok {
			t.Fatalf("a tag naming a blob = %q, want no commit", at)
		}
	}
}
