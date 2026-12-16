package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/branchlayer"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/store"
)

// forkMain rewrites the remote's store branch from its tip's parent: the
// tip is made again with the same tree under another message (a person's
// commit), so every layer based on the old tip is based on a commit that
// is no longer on the branch, as an earlier store-branch rewrite left
// behind. It returns the old tip.
func forkMain(t *testing.T, remote string) string { return forkMainFrom(t, remote, 1) }

// forkMainFrom is forkMain for the last n first-parent commits: each is
// made again (same tree and dates, another message) on the one before,
// from the n-th one's parent on. It returns the old tip.
func forkMainFrom(t *testing.T, remote string, n int) string {
	t.Helper()
	old := strings.Fields(gitT(t, remote, "rev-list", "--first-parent", "--reverse", "-n", strconv.Itoa(n), testBranch))
	parent := gitT(t, remote, "rev-parse", old[0]+"^")
	for _, id := range old {
		date := gitT(t, remote, "log", "-1", "--format=%cI", id)
		cmd := exec.Command("git", "--git-dir", remote, "commit-tree", id+"^{tree}", "-p", parent, "-m", "lore: the store branch made again")
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Boss Person", "GIT_AUTHOR_EMAIL=boss@example.test", "GIT_AUTHOR_DATE="+date,
			"GIT_COMMITTER_NAME=Boss Person", "GIT_COMMITTER_EMAIL=boss@example.test", "GIT_COMMITTER_DATE="+date)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("commit-tree: %v", err)
		}
		parent = strings.TrimSpace(string(out))
	}
	gitT(t, remote, "update-ref", "refs/heads/"+testBranch, parent)
	return old[len(old)-1]
}

// remoteRefs is ref ─▶ tip of the remote's refs under prefix.
func remoteRefs(t *testing.T, remote, prefix string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for l := range strings.SplitSeq(gitT(t, remote, "for-each-ref", "--format=%(refname) %(objectname)", prefix), "\n") {
		if ref, tip, ok := strings.Cut(strings.TrimSpace(l), " "); ok {
			out[ref] = tip
		}
	}
	return out
}

// TestResignKeepsOpenLayersOffTheBranchD1098 is devco:D-1098 (bug hunt
// H-362): `lore store compact --agent-commits` on a store whose branch
// was rewritten once before moved every OPEN layer based on the old fork
// into refs/lore-archive/refs-epoch-N/ and called them "trashed layers
// older than the cut"; its dry run said they would be re-made. From
// nothing: an org store with agent-signed commits; max opens a layer and
// lands another (its ref goes to the trash); the store branch is then
// rewritten (the layers' base is off it); max opens a sibling layer on the
// new branch. The admin's dry run names no ref for the archive, the real
// run archives none, every layer ref is live on the remote, re-signed, on
// the new history, and a fresh clone of max reads every open layer's
// rows. Then the state v0.1.93 left (the open layer under
// refs/lore-archive/refs-epoch-0/) is restored by a re-run: its dry run
// names it, the run brings it back re-signed on the current history and
// deletes only that archive ref; a third run has nothing to do.
// Break-verified: without the off-branch re-make the run archives the
// forked open layer.
func TestResignKeepsOpenLayersOffTheBranchD1098(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	o := newOrgTeam(t)
	signedCommit(t, o.h, "Boss Person via codex", "agent.auto/codex/abc123@lore.invalid", "lore: memory add")
	mx := asWho(t, o.h.remote, o.max.email)
	syncOK(t, mx)
	maxActor, err := ids.Parse[ids.Actor](o.max.actor.String())
	if err != nil {
		t.Fatal(err)
	}
	mg := &gen{t: t, clock: hlc.NewClock(maxActor, time.Now)}
	key := func(branch string) branchlayer.Key {
		return branchlayer.Key{StoreBranch: testBranch, Folder: rowfs.FolderOrg, RepoKey: branchlayer.RepoKey("example.com/acme/app"), Branch: branch}
	}
	forked, landed, sibling := key("feat/forked"), key("feat/landed"), key("feat/sibling")
	inForked, inSibling := newID(t), newID(t)
	layerWrite(t, mx, landed, store.Change{Row: mg.row(newID(t), "on the landed branch", hlc.HLC{})})
	if _, err := mx.LayerPush(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := mx.LayerLand(ctx, LandRequest{Key: landed, Subject: "lore: land feat/landed"}); err != nil {
		t.Fatal(err)
	}
	// based on the landing commit, the tip the rewrite below makes again
	layerWrite(t, mx, forked, store.Change{Row: mg.row(inForked, "on the forked branch", hlc.HLC{})})
	if _, err := mx.LayerPush(ctx); err != nil {
		t.Fatal(err)
	}
	// the layer's second commit: an older lore's agent commit on top
	agentOn(t, o.h.remote, forked.Ref(), gitT(t, o.h.remote, "log", "-1", "--format=%B", forked.Ref())+"\nLore-Agent: codex")
	fork := forkMain(t, o.h.remote)
	if base := trailerValue(gitT(t, o.h.remote, "log", "-1", "--format=%B", forked.Ref()+"^"), TrailerStoreBase); base != fork {
		t.Fatalf("fixture: the forked layer is based on %s, want the rewritten tip %s", base, fork)
	}
	if exec.Command("git", "--git-dir", o.h.remote, "merge-base", "--is-ancestor", fork, testBranch).Run() == nil {
		t.Fatal("fixture: the old tip is still on the store branch")
	}
	mx2 := asWho(t, o.h.remote, o.max.email) // max on another machine, on the new branch
	syncOK(t, mx2)
	layerWrite(t, mx2, sibling, store.Change{Row: mg.row(inSibling, "on the sibling branch", hlc.HLC{})})
	if _, err := mx2.LayerPush(ctx); err != nil {
		t.Fatal(err)
	}
	live := remoteRefs(t, o.h.remote, "refs/lore/")
	var layerRefs []string
	for ref := range live {
		if strings.HasPrefix(ref, branchlayer.RefPrefix) || strings.HasPrefix(ref, branchlayer.TrashPrefix) {
			layerRefs = append(layerRefs, ref)
		}
	}
	slices.Sort(layerRefs)
	if len(layerRefs) != 3 {
		t.Fatalf("fixture: the remote holds layer refs %v, want the forked, the trashed and the sibling one", layerRefs)
	}

	boss := asWho(t, o.h.remote, o.boss.email)
	dry, err := boss.ResignAgentCommits(ctx, ResignRequest{DryRun: true})
	if err != nil || dry.Nothing || len(dry.Archived) != 0 || len(dry.KeptOpen) != 0 {
		t.Fatalf("dry run = %+v, %v; want no ref for the archive", dry, err)
	}
	res, err := boss.ResignAgentCommits(ctx, ResignRequest{})
	if err != nil || res.ToEpoch != 1 || res.LayerNote != "" {
		t.Fatalf("ResignAgentCommits = %+v, %v; want every layer moved", res, err)
	}
	if !slices.Equal(res.Archived, dry.Archived) || !slices.Equal(res.KeptOpen, dry.KeptOpen) {
		t.Fatalf("the run archived %v and kept %v; the dry run said %v and %v", res.Archived, res.KeptOpen, dry.Archived, dry.KeptOpen)
	}
	if gone := remoteRefs(t, o.h.remote, archivedRefPrefix); len(gone) != 0 {
		t.Fatalf("the run moved %v to the archive", gone)
	}
	after := remoteRefs(t, o.h.remote, "refs/lore/")
	for _, ref := range layerRefs {
		tip, ok := after[ref]
		if !ok {
			t.Fatalf("%s is gone from the remote", ref)
		}
		log := gitT(t, o.h.remote, "log", "--format=%an <%ae> %cn <%ce>%n%B", tip)
		for _, bad := range []string{" via ", "@lore.invalid", "Lore-Agent:"} {
			if strings.Contains(log, bad) {
				t.Fatalf("%s still has %q", ref, bad)
			}
		}
		if base := trailerValue(gitT(t, o.h.remote, "log", "-1", "--format=%B", tip), TrailerStoreBase); base != "" && strings.HasPrefix(ref, branchlayer.RefPrefix) {
			if _, err := exec.Command("git", "--git-dir", o.h.remote, "cat-file", "-e", base+"^{commit}").Output(); err != nil {
				t.Fatalf("%s names a base %s the remote does not hold", ref, base)
			}
		}
	}
	reader := asWho(t, o.h.remote, o.max.email)
	syncOK(t, reader)
	reader.fetchLoreRefs(ctx)
	if rows := layerRowsOf(t, reader, forked); rows[inForked.String()].ID.String() != inForked.String() {
		t.Fatalf("the forked layer's row is not readable after the run: %v", rows)
	}
	if rows := layerRowsOf(t, reader, sibling); rows[inSibling.String()].ID.String() != inSibling.String() {
		t.Fatalf("the sibling layer's row is not readable after the run: %v", rows)
	}

	// what v0.1.93 left: the forked open layer's old tip in the archive,
	// its live ref deleted
	oldTip := live[forked.Ref()]
	archived := archivedRefPrefix + "0/" + strings.TrimPrefix(forked.Ref(), "refs/lore/")
	gitT(t, o.h.remote, "update-ref", archived, oldTip)
	gitT(t, o.h.remote, "update-ref", "-d", forked.Ref())
	admin := asWho(t, o.h.remote, o.boss.email)
	plan, err := admin.ResignAgentCommits(ctx, ResignRequest{DryRun: true})
	if err != nil || !slices.Equal(plan.Restored, []string{forked.Ref()}) {
		t.Fatalf("recovery dry run = %+v, %v; want %s named", plan, err, forked.Ref())
	}
	if _, ok := remoteRefs(t, o.h.remote, "refs/lore/")[forked.Ref()]; ok {
		t.Fatal("the recovery dry run changed the remote")
	}
	rec, err := admin.ResignAgentCommits(ctx, ResignRequest{})
	if err != nil || !slices.Equal(rec.Restored, []string{forked.Ref()}) {
		t.Fatalf("recovery = %+v, %v", rec, err)
	}
	if got := remoteRefs(t, o.h.remote, archivedRefPrefix); len(got) != 0 {
		t.Fatalf("the recovery left %v in the archive", got)
	}
	back, ok := remoteRefs(t, o.h.remote, "refs/lore/")[forked.Ref()]
	if !ok || back != after[forked.Ref()] {
		t.Fatalf("the restored layer is at %s, want %s (the same re-signed commits the fixed run makes)", back, after[forked.Ref()])
	}
	again := asWho(t, o.h.remote, o.max.email)
	syncOK(t, again)
	again.fetchLoreRefs(ctx)
	if rows := layerRowsOf(t, again, forked); rows[inForked.String()].ID.String() != inForked.String() {
		t.Fatalf("the restored layer's row is not readable: %v", rows)
	}
	if third, err := admin.ResignAgentCommits(ctx, ResignRequest{DryRun: true}); err != nil || !third.Nothing || len(third.Restored) != 0 {
		t.Fatalf("a third run = %+v, %v; want nothing to do", third, err)
	}
}

// TestCompactKeepsAnOpenLayerOnAnOldForkD1098 is the time-cutoff
// compaction side of devco:D-1098: an open layer based on a fork the
// store branch left behind (an earlier rewrite made its base and the
// commits after it again) and older than the cutoff pulls the cut back to
// where the fork attaches, so the compaction re-makes it instead of
// archiving it; its dry run names no ref for the archive, as the run does.
// Break-verified: without the fork's attach point in closedCut the cut
// stays newer and the open layer cannot move.
func TestCompactKeepsAnOpenLayerOnAnOldForkD1098(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	remote := newRemote(t, true)
	now := time.Now()
	old := openPushAt(t, remote, filepath.Join(t.TempDir(), "old", "store"), WithMerger(newestMerger{}), fixedClock(now.Add(-48*time.Hour)))
	g := newGen(t)
	write(t, old, store.Change{Row: g.row(newID(t), "seed", hlc.HLC{})})
	syncOK(t, old)
	write(t, old, store.Change{Row: g.row(newID(t), "the layer's base", hlc.HLC{})})
	syncOK(t, old)
	key := layerKey("feat/forked")
	inLayer := newID(t)
	layerWrite(t, old, key, store.Change{Row: g.row(inLayer, "on the forked branch", hlc.HLC{})})
	if _, err := old.LayerPush(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		write(t, old, store.Change{Row: g.row(newID(t), "older", hlc.HLC{})})
		syncOK(t, old)
	}
	forkMainFrom(t, remote, 4) // the layer's base and the three after it
	a := openPushAt(t, remote, filepath.Join(t.TempDir(), "a", "store"), WithMerger(newestMerger{}), fixedClock(now))
	write(t, a, store.Change{Row: g.row(newID(t), "new", hlc.HLC{})})
	syncOK(t, a)

	cutoff := now.Add(-24 * time.Hour)
	dry, err := a.Compact(ctx, CompactRequest{Cutoff: cutoff, DryRun: true})
	if err != nil || dry.Nothing || len(dry.Archived) != 0 || len(dry.KeptOpen) != 0 {
		t.Fatalf("dry run = %+v, %v; want no layer for the archive", dry, err)
	}
	res, err := a.Compact(ctx, CompactRequest{Cutoff: cutoff})
	if err != nil || res.Nothing || res.LayerNote != "" || res.Layers != 1 {
		t.Fatalf("Compact = %+v, %v; want the forked open layer re-made", res, err)
	}
	if !slices.Equal(res.Archived, dry.Archived) || !slices.Equal(res.KeptOpen, dry.KeptOpen) {
		t.Fatalf("the run archived %v and kept %v; the dry run said %v and %v", res.Archived, res.KeptOpen, dry.Archived, dry.KeptOpen)
	}
	if gone := remoteRefs(t, remote, archivedRefPrefix); len(gone) != 0 {
		t.Fatalf("the compaction moved %v to the archive", gone)
	}
	if _, ok := remoteRefs(t, remote, "refs/lore/")[key.Ref()]; !ok {
		t.Fatalf("%s is gone from the remote", key.Ref())
	}
	reader := openPushAt(t, remote, filepath.Join(t.TempDir(), "reader", "store"), WithMerger(newestMerger{}))
	syncOK(t, reader)
	reader.fetchLoreRefs(ctx)
	if rows := layerRowsOf(t, reader, key); rows[inLayer.String()].ID.String() != inLayer.String() {
		t.Fatalf("the forked layer's row is not readable after the compaction: %v", rows)
	}
}
