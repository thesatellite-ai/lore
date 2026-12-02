package git

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/branchlayer"
	"github.com/thesatellite-ai/lore/model/ids"
)

// TestRepairRebuildsSwallowedCommit (devco:D-1056): a member's clone
// holds what the old squash left: a local commit a branch layer names as
// its base, then one batch commit with one parent that holds his rows and
// every row the merge brought in (other people's notes, a new person's
// actor row), then a later commit of his.
//
//   - a plain sync holds the push and its line never offers the revert
//     (it would drop his own rows): it names the repair command.
//   - a sync that asks for the repair makes his commits again with only
//     his rows, merges the remote and pushes; the push changes only his
//     files, the layer's base keeps its commit, the old tip is in a
//     backup ref.
//   - the repair again finds nothing to do and leaves the clone as it is.
//
// Break-verified: the old hold line ended in "git revert --no-edit" of the
// batch commit, and there was no repair.
func TestRepairRebuildsSwallowedCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	boss, mallory, carol := newPerson(t, "boss@example.test"), newPerson(t, "mallory@example.test"), newPerson(t, "carol@example.test")
	mem := func(body string) (string, map[string]string) {
		id := mustID[ids.Memory](t)
		p := orgPath("memories", id)
		return p, map[string]string{p: rowJSON("memories", id, map[string]string{"body": `"` + body + `"`})}
	}
	h := newHandStore(t)
	h.commit(boss.email, map[string]string{
		orgPath("actors", boss.actor): boss.actorRow(), orgPath("actor_periods", boss.period): boss.periodRow("admin", ""),
		orgPath("actors", mallory.actor): mallory.actorRow(), orgPath("actor_periods", mallory.period): mallory.periodRow("member", ""),
	})
	a := orgFolderClone(t, h.remote)
	local := func(files map[string]string) string {
		t.Helper()
		for p, body := range files {
			full := filepath.Join(a.Dir(), filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			gitT(t, a.Dir(), "add", p)
		}
		gitT(t, a.Dir(), "-c", "user.name=x", "-c", "user.email="+mallory.email, "commit", "--quiet", "--no-verify", "--author", "x <"+mallory.email+">", "-m", "lore: memory add")
		return gitT(t, a.Dir(), "rev-parse", "HEAD")
	}
	p1, f1 := mem("mine one")
	p2, f2 := mem("mine two")
	p3, f3 := mem("mine three")
	base := local(f1)
	layer := gitT(t, a.Dir(), "commit-tree", emptyTree, "-m", "lore: notes of feat/a\n\n"+TrailerStoreBase+": "+base)
	gitT(t, a.Dir(), "update-ref", branchlayer.RefPrefix+"main/notes/feat-a", layer)
	local(f2)
	// the remote moves: the admin adds a note and a new person
	_, theirs := mem("the admin's note")
	h.commit(boss.email, theirs)
	h.commit(boss.email, map[string]string{orgPath("actors", carol.actor): carol.actorRow(), orgPath("actor_periods", carol.period): carol.periodRow("member", "")})
	tip := gitT(t, h.remote, "rev-parse", testBranch)
	// what the old squash made: the merge's tree as one commit on the layer's base
	gitT(t, a.Dir(), "fetch", "--quiet", "origin")
	gitT(t, a.Dir(), "-c", "user.name=x", "-c", "user.email="+mallory.email, "merge", "--quiet", "--no-verify", "--no-ff", "-m", "merge", tip)
	bad := gitT(t, a.Dir(), "-c", "user.name=x", "-c", "user.email="+mallory.email, "commit-tree", "HEAD^{tree}", "-p", base, "-m", batchSubject+"4 rows (actor_periods 1, actors 1, memories 2)")
	gitT(t, a.Dir(), "reset", "--quiet", "--hard", bad)
	old := local(f3)
	own := []string{p1, p2, p3}
	slices.Sort(own)

	rep, err := a.SyncWith(ctx, SyncOptions{Squash: true})
	if err != nil || rep.Held == "" { // rep.Pushed is the layer ref's push; the branch is checked below
		t.Fatalf("plain sync = %+v, %v; want the push held", rep, err)
	}
	if strings.Contains(rep.Held, "revert") || strings.Contains(rep.Held, "to drop yours") || !strings.Contains(rep.Held, RepairCommand) {
		t.Fatalf("the hold line must name %q and never a revert of the commit that holds the member's own rows:\n%s", RepairCommand, rep.Held)
	}
	if got := gitT(t, h.remote, "rev-parse", testBranch); got != tip {
		t.Fatal("a held change was published")
	}

	held := gitT(t, a.Dir(), "rev-parse", "HEAD") // the plain sync may have merged the remote on top
	rep, err = a.SyncWith(WithRepair(ctx), SyncOptions{Squash: true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rep.Repair, "repaired: ") || rep.Held != "" || len(rep.Refused) > 0 || !rep.Pushed {
		t.Fatalf("repairing sync = %+v; want it repaired and pushed", rep)
	}
	pushed := gitT(t, h.remote, "rev-parse", testBranch)
	if got := lines(gitT(t, h.remote, "diff", "--name-only", tip, pushed)); !slices.Equal(got, own) {
		t.Fatalf("the push changed %v over the remote tip, want only the member's own files %v", got, own)
	}
	for _, c := range lines(gitT(t, h.remote, "rev-list", "--no-merges", pushed, "^"+tip)) {
		for _, f := range lines(gitT(t, h.remote, "diff-tree", "--no-commit-id", "--name-only", "-r", c)) {
			if !slices.Contains(own, f) {
				t.Fatalf("commit %s still holds %s, a file of the remote", c[:8], f)
			}
		}
	}
	if !slices.Contains(lines(gitT(t, h.remote, "rev-list", pushed)), base) {
		t.Fatal("the layer's base is not on the pushed branch")
	}
	if got := gitT(t, a.Dir(), "rev-parse", repairBackupPrefix+held[:shortCommitLen]); got != held {
		t.Fatalf("the backup ref is at %s, want the old tip %s (first bad tip %s)", got, held, old)
	}
	if n, _ := a.Unpushed(ctx); n != 0 {
		t.Fatalf("Unpushed after the repair = %d", n)
	}

	rep, err = a.SyncWith(WithRepair(ctx), SyncOptions{Squash: true})
	if err != nil || rep.Repair != repairNothing {
		t.Fatalf("second repair = %+v, %v; want %q", rep, err, repairNothing)
	}
	if got := gitT(t, a.Dir(), "rev-parse", "HEAD"); got != pushed {
		t.Fatal("a repair with nothing to do moved the clone")
	}
}
