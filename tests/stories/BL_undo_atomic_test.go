//go:build stories && !windows

package stories

// BL_undo_atomic_test.go — devco:D-1051 (bug hunt H-314, owner's
// branch-layer trap 1): on a code branch with its own notes, `lore batch
// undo` of a batch that added and edited rows put the edits back (one
// store commit), then asked before trashing the added rows; the re-run
// after the answer found its own put-backs "changed after the batch"
// (E_STALE, "nothing written") because every save stamps the writer's
// machine into the row and the rows were last written by a teammate. Now
// the undo checks every row and asks before it writes anything, and the
// whole undo is one commit.

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// TestStoryBLBatchUndoAtomic: a teammate's notes edited on feat/x by a
// batch apply, undone from the same branch.
func TestStoryBLBatchUndoAtomic(t *testing.T) {
	s := New(t, "BL")
	w := blStart(s)
	dev, devApp := w.blJoin(blDev)
	var seeded []string
	var bat string
	dir := t.TempDir()

	s.Step("D-1051/a-teammate-writes-the-shared-notes", func() {
		for i := range 3 {
			r := dev.LoreIn(devApp, "memory", "add", "--body", "seed note "+strconv.Itoa(i)+" about the checkout").OK(t)
			seeded = append(seeded, idIn(t, blMemID, r))
		}
		dev.LoreIn(devApp, "sync").OK(t)
		w.admin.LoreIn(w.aapp, "sync").OK(t)
	})

	s.Step("D-1051/a-batch-on-the-branch-adds-edits-and-archives", func() {
		w.aapp.Git("switch", "-q", "-c", "feat/undo")
		lines := []string{
			oApplyLine("memory add", map[string]any{"body": "branch note one"}),
			oApplyLine("memory add", map[string]any{"body": "branch note two"}),
			oApplyLine("memory edit", map[string]any{"id": seeded[0], "body": "seed note 0 rewritten on the branch"}),
			oApplyLine("memory edit", map[string]any{"id": seeded[1], "body": "seed note 1 rewritten on the branch"}),
			oApplyLine("memory archive", map[string]any{"id": seeded[2]}),
		}
		out := w.admin.LoreIn(w.aapp, "batch", "apply", "--file", oWriteLines(t, dir, "mixed.jsonl", lines), "--yes").OK(t).
			Says(t, "feat/undo notes of "+blFolder, "applied 5 line(s) in 1 store write(s)").Out()
		bat = blBatchID.FindString(out)
		if bat == "" {
			t.Fatalf("batch apply printed no batch id:\n%s", out)
		}
	})

	s.Step("D-1051/undo-asks-before-it-writes", func() {
		before := blLayerCommits(t, w, "feat%2Fundo")
		r := w.admin.LoreIn(w.aapp, "batch", "undo", "--id", bat).Refused(t, "E_NEEDS_CONFIRM")
		if got := blLayerCommits(t, w, "feat%2Fundo"); got != before {
			t.Fatalf("an unanswered undo made %d commits on the branch notes, want 0", got-before)
		}
		w.admin.LoreIn(w.aapp, "memory", "show", "--id", seeded[0]).OK(t).Says(t, "rewritten on the branch")
		r.Says(t, "puts back the 3 rows it edited and moves the 2 rows it created to the trash")
	})

	s.Step("D-1051/the-answered-undo-is-one-commit", func() {
		before := blLayerCommits(t, w, "feat%2Fundo")
		w.admin.LoreIn(w.aapp, "batch", "undo", "--id", bat, "--yes").OK(t).
			Says(t, "moved 2 rows", "restored 3 rows to their values before "+bat).
			Never(t, "E_STALE", "skipped")
		if got := blLayerCommits(t, w, "feat%2Fundo"); got != before+1 {
			t.Fatalf("the undo made %d commits on the branch notes, want 1", got-before)
		}
		w.admin.LoreIn(w.aapp, "memory", "show", "--id", seeded[0]).OK(t).Says(t, "seed note 0 about the checkout")
		w.admin.LoreIn(w.aapp, "memory", "list").OK(t).Never(t, "branch note one")
	})

	s.Step("D-1051/a-second-undo-has-nothing-to-do", func() {
		before := blLayerCommits(t, w, "feat%2Fundo")
		w.admin.LoreIn(w.aapp, "batch", "undo", "--id", bat, "--yes").OK(t).Never(t, "E_STALE", "moved", "restored")
		if got := blLayerCommits(t, w, "feat%2Fundo"); got != before {
			t.Fatalf("a second undo made %d commits", got-before)
		}
	})
}

// blBatchID matches a batch id in an output.
var blBatchID = regexp.MustCompile(`bat_[0-9a-f]{32}`)

// blLayerCommits is how many commits the admin's local store clone has
// on the layer ref of branch (escaped, feat%2Fx); 0 before it exists.
func blLayerCommits(t *testing.T, w *blWorld, branch string) int {
	t.Helper()
	for _, pat := range []string{"*", "*/*", "*/*/*"} {
		hits, _ := filepath.Glob(filepath.Join(w.admin.Home, ".lore", "stores", pat, ".git"))
		for _, h := range hits {
			clone := filepath.Dir(h)
			refs := strings.Fields(w.s.TryGit(clone, "for-each-ref", "--format=%(refname)", "refs/lore/layer/").Stdout)
			for _, ref := range refs {
				if !strings.HasSuffix(ref, "/"+branch) {
					continue
				}
				n, err := strconv.Atoi(strings.TrimSpace(w.s.TryGit(clone, "rev-list", "--count", ref).Stdout))
				if err != nil {
					t.Fatalf("rev-list %s in %s: %v", ref, clone, err)
				}
				return n
			}
		}
	}
	return 0
}
