package git

import (
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/schema"
)

// datedGit is agentScanGit with the commit dated at.
func datedGit(t *testing.T, dir, at string, args ...string) string {
	t.Helper()
	cmd := exec.Command(mustGit(t), append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+filepath.Join(dir, ".nogit"), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_DATE="+at, "GIT_COMMITTER_DATE="+at,
		"GIT_AUTHOR_NAME=x", "GIT_AUTHOR_EMAIL=x@example.com", "GIT_COMMITTER_NAME=x", "GIT_COMMITTER_EMAIL=x@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestCommitGraphBasesAreGits: on histories with crossing and unrelated
// lines, merges of three and commits dated out of order, commitGraph.bases
// is `git merge-base --all`.
func TestCommitGraphBasesAreGits(t *testing.T) {
	t.Parallel()
	for seed := range uint64(4) {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(seed, 96))
			dir := t.TempDir()
			agentScanGit(t, dir, "", "init", "-q", "--bare")
			tree := agentScanGit(t, dir, "", "mktree")
			var made []string
			for i := range 45 {
				args := []string{"commit-tree", tree, "-m", strconv.Itoa(i)}
				if i > 0 && rng.IntN(15) > 0 { // else a line of its own
					var parents []string
					for range 1 + rng.IntN(3) {
						p := made[len(made)-1-rng.IntN(min(len(made), 8))]
						if !slices.Contains(parents, p) {
							parents = append(parents, p)
							args = append(args, "-p", p)
						}
					}
				}
				made = append(made, datedGit(t, dir, "2026-01-"+strconv.Itoa(10+rng.IntN(18))+"T00:00:00Z", args...))
			}
			tip := []string{"commit-tree", tree, "-m", "tip"}
			for _, c := range made {
				tip = append(tip, "-p", c)
			}
			b := &Backend{git: runner{bin: mustGit(t)}, work: dir}
			g, err := b.readGraph(t.Context(), agentScanGit(t, dir, "", tip...))
			if err != nil {
				t.Fatal(err)
			}
			some := 0
			for range 150 {
				x, y := made[rng.IntN(len(made))], made[rng.IntN(len(made))]
				want, err := b.mergeBases(t.Context(), nil, replayCommit{parents: []string{x, y}})
				if err != nil {
					t.Fatal(err)
				}
				got, ok := g.bases(x, y)
				slices.Sort(want)
				slices.Sort(got)
				if !ok || !slices.Equal(got, want) {
					t.Fatalf("bases of %s and %s: %v (known %v), git says %v", x, y, got, ok, want)
				}
				if len(want) > 1 {
					some++
				}
			}
			if some == 0 {
				t.Fatal("no pair had two bases: the histories are too plain to test this")
			}
		})
	}
}

// TestManyMergesAreReadTogether: the replay of a store whose teammates
// sync a lot starts no git process per merge, and judges each merge as
// before. Two such stores of 469 merges took 14 s instead of 4 s on the
// first read of a clone.
func TestManyMergesAreReadTogether(t *testing.T) {
	o := newOrgTeam(t)
	const merges = 30
	rule := func(author person, wall string) (ids.AnyID, map[string]string) {
		id := prefixedID(t, ids.PrefixRule)
		return id, map[string]string{orgPath(string(schema.TableRules), id): ruleAt(id, author.actor, wall, "must", "kept")}
	}
	var last ids.AnyID
	for i := range merges {
		side := "side" + strconv.Itoa(i)
		gitT(t, o.h.dir, "switch", "--quiet", "-c", side)
		id, files := rule(o.boss, "2026-01-03T00:00:00.000Z")
		o.h.commitLocal(o.boss.email, files)
		last = id
		gitT(t, o.h.dir, "switch", "--quiet", testBranch)
		_, files = rule(o.boss, "2026-01-03T00:00:00.500Z")
		o.h.commitLocal(o.boss.email, files)
		o.h.mergeTree(o.boss.email, side)
		o.h.commitLocal(o.boss.email, nil)
	}
	// a member's own change in a merge, after all of them
	o.sideLine(t, "late")
	o.h.mergeTree(o.max.email, "late")
	o.h.commit(o.max.email, map[string]string{orgPath("actor_periods", o.max.period): o.max.periodRowAt("2026-01-04T00:00:00.000Z", "admin", "")})
	if n := strings.Count(gitT(t, o.h.dir, "rev-list", "--merges", "HEAD"), "\n") + 1; n < merges {
		t.Fatalf("the store has %d merges, want at least %d", n, merges)
	}

	calls := countPathGit(t)
	b := orgFolderClone(t, o.h.remote)
	if heldReason(t, b, o.max.period) == "" {
		t.Error("the member's own change in a merge is read, want it held")
	}
	if why := heldReason(t, b, last); why != "" {
		t.Errorf("a rule the admin's merge carried is held: %s", why)
	}
	if calls("diff-tree") == 0 {
		t.Fatal("the count saw no replay")
	}
	if n := calls("merge-base"); n > 0 {
		t.Errorf("%d git merge-base processes for %d merges, want none", n, merges)
	}
	if n := calls("cat-file"); n > merges/3 {
		t.Errorf("%d git cat-file processes for %d merges, want one for many", n, merges)
	}

	// what a full replay read ahead of each chunk's turn (readChunkAhead)
	// gives the verdicts of a replay that reads it when it needs it
	h, err := b.head(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	commits, err := b.replayCommits(t.Context(), h)
	if err != nil {
		t.Fatal(err)
	}
	want, err := b.replay(t.Context(), h, commits)
	if err != nil {
		t.Fatal(err)
	}
	was := replayChunkCommits
	t.Cleanup(func() { replayChunkCommits = was })
	for _, chunk := range []int{was, 25} {
		replayChunkCommits = chunk
		got, err := b.fullReplay(t.Context(), h)
		if err != nil {
			t.Fatal(err)
		}
		sameAuthority(t, got, want)
	}
}
