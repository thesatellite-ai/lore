package orgcfg

// devco:D-1128 (bug hunt H-390): the org layer's reads of a store clone
// in lore sync and lore render, where git itself reads: the unpushed
// check lists each ref pair once (it asked git for each lore ref's
// tracking copy one by one), the org file and roster reads of fixed
// content are kept for the run, and one resolution fetches each store at
// most once.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestUnpushedListsEachPairOnceD1128: a clone with many lore refs (branch
// layers and their trash), all pushed but two: the unpushed check names
// the same refs as before with two listings and one ancestry check, never
// a git call per ref.
func TestUnpushedListsEachPairOnceD1128(t *testing.T) {
	ctx := context.Background()
	origin := storeOrigin(t)
	c := Clones{Home: t.TempDir()}
	if d := c.Doctor(ctx, testNorm, origin, []string{"main"}); len(d.Problems) != 0 {
		t.Fatalf("store: %+v", d)
	}
	dir := c.Dir(testNorm)
	track := testGit(t, dir, "rev-parse", "refs/remotes/origin/main")
	testGit(t, dir, "update-ref", "refs/heads/main", track)
	for i := range 40 {
		testGit(t, dir, "update-ref", fmt.Sprintf("refs/lore/layer/main/app/k%02d/feat", i), track)
		testGit(t, dir, "update-ref", fmt.Sprintf("refs/lore-remote/origin/layer/main/app/k%02d/feat", i), track)
	}
	tree := testGit(t, dir, "rev-parse", track+"^{tree}")
	ahead := testGit(t, dir, "commit-tree", "-p", track, "-m", "local", tree)
	testGit(t, dir, "update-ref", "refs/lore/layer/main/app/k05/feat", ahead) // a layer note not pushed yet
	testGit(t, dir, "update-ref", "refs/lore/live", ahead)                    // no tracking ref at all
	var calls, perRef atomic.Int32
	c.Run = func(ctx context.Context, args ...string) (string, error) {
		calls.Add(1)
		if slices.Contains(args, "rev-parse") {
			perRef.Add(1)
		}
		return gitRun(ctx, args...)
	}
	got, err := c.unpushed(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"refs/lore/layer/main/app/k05/feat", "refs/lore/live"}; !slices.Equal(got, want) {
		t.Errorf("unpushed = %v, want %v", got, want)
	}
	if perRef.Load() > 0 || calls.Load() > 3 {
		t.Errorf("the unpushed check of 42 lore refs ran %d git calls (%d rev-parse), want 2 listings and 1 ancestry check", calls.Load(), perRef.Load())
	}
}

// TestFixedContentReadsAreKeptD1128: the org file and roster reads that
// name content by a full commit or blob id are immutable reads (answered
// once per run), a `git grep` of a commit that matched nothing is kept
// as that answer, and reads of a ref, the work tree or the index are not.
func TestFixedContentReadsAreKeptD1128(t *testing.T) {
	oid := strings.Repeat("ab", 20)
	for _, c := range []struct {
		args []string
		want bool
	}{
		{[]string{"-C", "d", "cat-file", "blob", oid + ":org/lore-org.yaml"}, true},
		{[]string{"-C", "d", "cat-file", "blob", oid}, true},
		{[]string{"-C", "d", "cat-file", "-e", oid + ":org/lore-org.yaml"}, true},
		{[]string{"-C", "d", "rev-parse", oid + ":org/lore-org.yaml"}, true},
		{[]string{"-C", "d", "rev-parse", "--verify", "--quiet", oid + ":org/lore-org.yaml"}, true},
		{[]string{"-C", "d", "grep", "-l", "-i", "-E", "-e", "a@example\\.com", oid, "--", "org/actors"}, true},
		{[]string{"-C", "d", "cat-file", "blob", "HEAD:org/lore-org.yaml"}, false},
		{[]string{"-C", "d", "cat-file", "-e", oid}, false},
		{[]string{"-C", "d", "rev-parse", "--verify", "--quiet", "refs/remotes/origin/main^{commit}"}, false},
		{[]string{"-C", "d", "rev-parse", oid + ":"}, false},
		{[]string{"-C", "d", "grep", "-l", "--untracked", "-e", "x", oid, "--", "org"}, false},
		{[]string{"-C", "d", "grep", "-l", "-e", "x", "--", "org"}, false},
	} {
		if got := immutableRead(c.args); got != c.want {
			t.Errorf("immutableRead(%v) = %v, want %v", c.args[2:], got, c.want)
		}
	}

	ctx := context.Background()
	origin := storeOrigin(t)
	cl := Clones{Home: t.TempDir()}
	if d := cl.Doctor(ctx, testNorm, origin, []string{"main"}); len(d.Problems) != 0 {
		t.Fatalf("store: %+v", d)
	}
	dir := cl.Dir(testNorm)
	head := testGit(t, dir, "rev-parse", "HEAD")
	grep := []string{"-C", dir, "grep", "-l", "-i", "-E", "-e", "nobody@example\\.com", head, "--", storeMarkerFile}
	_, err := gitRun(ctx, grep...)
	if err == nil {
		t.Fatal("the grep matched")
	}
	if kept, ok := memoNone(grep); !ok || kept == nil {
		t.Errorf("a grep of a commit that matched nothing was not kept (%v %v)", kept, ok)
	}
	if _, err2 := gitRun(ctx, grep...); err2 == nil || err2.Error() != err.Error() {
		t.Errorf("the kept answer %v differs from git's %v", err2, err)
	}
	bad := []string{"-C", dir, "grep", "-l", "-e", "x", strings.Repeat("0", 40), "--", storeMarkerFile}
	if _, err := gitRun(ctx, bad...); err == nil {
		t.Fatal("a grep of a commit the clone does not hold passed")
	}
	if _, ok := memoNone(bad); ok {
		t.Error("a failed grep (not \"no match\") was kept")
	}
}

// TestOneResolutionFetchesEachStoreOnceD1128: inside one resolution
// (Gather) a store fetched once is not fetched again; outside one, every
// fetch runs.
func TestOneResolutionFetchesEachStoreOnceD1128(t *testing.T) {
	ctx := context.Background()
	origin := storeOrigin(t)
	cl := Clones{Home: t.TempDir()}
	if d := cl.Doctor(ctx, testNorm, origin, []string{"main"}); len(d.Problems) != 0 {
		t.Fatalf("store: %+v", d)
	}
	dir := cl.Dir(testNorm)
	t1, t2 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), time.Date(2026, 1, 2, 3, 9, 5, 0, time.UTC)
	rctx := withFetchOnce(ctx)
	for _, at := range []time.Time{t1, t2} {
		if err := fetchLocked(rctx, nil, dir, at); err != nil {
			t.Fatal(err)
		}
	}
	if got := lastFetch(dir); !got.Equal(t1) {
		t.Errorf("a second fetch in one resolution ran (last fetch %s, want %s)", got, t1)
	}
	if err := fetchLocked(ctx, nil, dir, t2); err != nil {
		t.Fatal(err)
	}
	if got := lastFetch(dir); !got.Equal(t2) {
		t.Errorf("a fetch outside a resolution did not run (last fetch %s, want %s)", got, t2)
	}
}
