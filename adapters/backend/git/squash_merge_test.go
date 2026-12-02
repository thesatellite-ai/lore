package git

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/branchlayer"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/store"
)

// TestSquashNeverHoldsMergedInRows (devco:D-1056): a clone that is behind
// the remote merges it and then squashes its own commits for the push. In
// every shape (behind by 1 or many, 2 to 4 local commits, a branch layer
// naming one of the local commits as its base or none) the push lands on
// the remote tip and changes only the files the local commits changed, and
// no single-parent commit it sends holds a file the merge brought in.
// Break-verified: with a layer base on a local commit the old squash made
// one batch on that base with the merge's tree, so the batch carried every
// row of the remote as the member's own, its message counted them
// ("lore: batch 7 rows" for 2 of his) and the remote tip was no longer in
// the clone's history.
func TestSquashNeverHoldsMergedInRows(t *testing.T) {
	t.Parallel()
	for _, behind := range []int{1, 5} {
		for _, mine := range []int{2, 4} {
			for _, base := range []int{-1, 0, 1} { // index of the local commit a layer names; -1: no layer
				t.Run(fmt.Sprintf("behind%d_mine%d_base%d", behind, mine, base), func(t *testing.T) {
					t.Parallel()
					squashOverMerge(t, behind, mine, base)
				})
			}
		}
	}
}

func squashOverMerge(t *testing.T, behind, mine, base int) {
	ctx := context.Background()
	remote := newRemote(t, true)
	a := clone(t, remote, WithMerger(newestMerger{}))
	other := clone(t, remote, WithMerger(newestMerger{}))
	g := newGen(t)
	// the first write of a clone adds the store's starter files: both
	// clones start level with the remote, past them
	write(t, a, store.Change{Row: g.row(newID(t), "seed", hlc.HLC{})})
	for _, c := range []*Backend{a, other} {
		if _, err := c.SyncWith(ctx, SyncOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	start := gitT(t, a.Dir(), "rev-parse", "HEAD")
	var made []string
	for range mine {
		write(t, a, store.Change{Row: g.row(newID(t), "mine", hlc.HLC{})})
		made = append(made, gitT(t, a.Dir(), "rev-parse", "HEAD"))
	}
	own := lines(gitT(t, a.Dir(), "diff", "--name-only", start, "HEAD"))
	if base >= 0 {
		layer := gitT(t, a.Dir(), "commit-tree", emptyTree, "-m", "lore: notes of feat/a\n\n"+TrailerStoreBase+": "+made[base])
		gitT(t, a.Dir(), "update-ref", branchlayer.RefPrefix+"main/notes/feat-a", layer)
	}
	for range behind {
		write(t, other, store.Change{Row: g.row(newID(t), "theirs", hlc.HLC{})})
		if _, err := other.SyncWith(ctx, SyncOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	tip := gitT(t, remote, "rev-parse", testBranch)
	rep, err := a.SyncWith(ctx, SyncOptions{Squash: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Refused) > 0 || rep.Held != "" {
		t.Fatalf("the sync held something back: %+v", rep)
	}
	pushed := gitT(t, remote, "rev-parse", testBranch)
	if pushed != gitT(t, a.Dir(), "rev-parse", "HEAD") {
		t.Fatalf("the remote is not at the clone's tip:\n%s", gitT(t, a.Dir(), "log", "--graph", "--format=%h %s", "-12"))
	}
	if _, err := exec.Command("git", "-C", remote, "merge-base", "--is-ancestor", tip, pushed).CombinedOutput(); err != nil {
		t.Fatal("the push did not land on the remote tip it merged")
	}
	if got := lines(gitT(t, remote, "diff", "--name-only", tip, pushed)); !slices.Equal(got, own) {
		t.Fatalf("the push changed %v over the remote tip, want only the clone's own files %v", got, own)
	}
	for _, c := range lines(gitT(t, remote, "rev-list", "--no-merges", pushed, "^"+tip)) {
		for _, f := range lines(gitT(t, remote, "diff-tree", "--no-commit-id", "--name-only", "-r", c)) {
			if !slices.Contains(own, f) {
				t.Fatalf("commit %s (%s) holds %s, a file the merge brought in:\n%s", c[:8], gitT(t, remote, "log", "-1", "--format=%s", c), f,
					gitT(t, remote, "log", "--graph", "--format=%h %s", "-12", testBranch))
			}
		}
		if subj := gitT(t, remote, "log", "-1", "--format=%s", c); strings.HasPrefix(subj, batchSubject) {
			n := len(lines(gitT(t, remote, "diff-tree", "--no-commit-id", "--name-only", "-r", c)))
			if want := BatchMessage(n, map[string]int{"memories": n}, nil); subj != want {
				t.Fatalf("a batch of %d files is named %q, want %q", n, subj, want)
			}
		}
	}
	if base >= 0 {
		if _, err := exec.Command("git", "-C", remote, "merge-base", "--is-ancestor", made[base], pushed).CombinedOutput(); err != nil {
			t.Fatal("the layer's base is not on the pushed branch")
		}
	}
}

// lines is the sorted non-empty lines of out.
func lines(out string) []string {
	var l []string
	for s := range strings.SplitSeq(out, "\n") {
		if s = strings.TrimSpace(s); s != "" {
			l = append(l, s)
		}
	}
	slices.Sort(l)
	return l
}
