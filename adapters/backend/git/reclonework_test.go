package git

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/branchlayer"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/store"
)

// TestLocalOnlyWorkAfterAnEpochD1108 is devco:D-1108 (bug hunt H-372):
// after an admin re-signed the store's agent commits (epoch 0 -> 1), a
// clone still on epoch 0 that fetched the new history counted every
// commit of its old history as one the remote does not have, so
// `lore store reclone` refused it ("holds 9837 commit(s) …") although the
// remote holds each one re-made or archived. From nothing: an org store
// with an agent-signed commit; max (two machines) pushes a layer; on one
// machine max writes one row on the store branch and one on the layer and
// does not push; the admin re-signs. After a fetch, the machine with no
// writes of its own has no local work (every old-epoch commit is
// replaced), the other has exactly its two writes, and both see the new
// epoch; once that machine syncs, nothing is left. Break-verified: counting
// every commit no fetched ref reaches (the old count) fails the first
// check.
func TestLocalOnlyWorkAfterAnEpochD1108(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	o := newOrgTeam(t)
	signedCommit(t, o.h, "Boss Person via codex", "agent.auto/codex/abc123@lore.invalid", "lore: memory add")
	maxActor, err := ids.Parse[ids.Actor](o.max.actor.String())
	if err != nil {
		t.Fatal(err)
	}
	mg := &gen{t: t, clock: hlc.NewClock(maxActor, time.Now)}
	key := layerKey("feat/widgets")
	mx := asWho(t, o.h.remote, o.max.email)
	syncOK(t, mx)
	layerWrite(t, mx, key, store.Change{Row: mg.row(newID(t), "pushed on the layer", hlc.HLC{})})
	if _, err := mx.LayerPush(ctx); err != nil {
		t.Fatal(err)
	}
	write(t, mx, store.Change{Row: mg.row(newID(t), "pushed on the branch", hlc.HLC{})})
	syncOK(t, mx)
	idle := asWho(t, o.h.remote, o.max.email) // max's other machine: nothing of its own
	syncOK(t, idle)
	idle.fetchLoreRefs(ctx)
	write(t, mx, store.Change{Row: mg.row(newID(t), "local on the branch", hlc.HLC{})})
	layerWrite(t, mx, key, store.Change{Row: mg.row(newID(t), "local on the layer", hlc.HLC{})})

	boss := asWho(t, o.h.remote, o.boss.email)
	if res, err := boss.ResignAgentCommits(ctx, ResignRequest{}); err != nil || res.ToEpoch != 1 {
		t.Fatalf("ResignAgentCommits = %+v, %v; want epoch 1", res, err)
	}

	for _, c := range []struct {
		name string
		b    *Backend
		own  int
	}{{"the clone with no writes of its own", idle, 0}, {"the clone with two unpushed writes", mx, 2}} {
		if err := c.b.Fetch(ctx); err != nil {
			t.Fatal(err)
		}
		w, err := c.b.LocalOnlyWork(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(w.Commits) != c.own || !w.NewEpoch || w.Replaced == 0 {
			t.Fatalf("%s: LocalOnlyWork = %d own commit(s) %+v, %d replaced, new epoch %v; want %d own, some replaced, the new epoch seen",
				c.name, len(w.Commits), w.Commits, w.Replaced, w.NewEpoch, c.own)
		}
		if n, err := c.b.LocalOnlyCommits(ctx); err != nil || n != c.own {
			t.Fatalf("%s: LocalOnlyCommits = %d, %v; want %d", c.name, n, err, c.own)
		}
	}

	// the sync replays the two writes onto the new history: nothing is left
	syncOK(t, mx)
	if w, err := mx.LocalOnlyWork(ctx); err != nil || len(w.Commits) != 0 || w.NewEpoch {
		t.Fatalf("after the sync LocalOnlyWork = %+v, %v; want nothing of its own, on the new epoch", w, err)
	}
}

// epochWindow is the fixture of the rewrite-window tests: an org store
// with an agent-signed commit, max's pushed layer, and max's clone with
// one unpushed write on that layer.
type epochWindow struct {
	o   orgTeam
	mx  *Backend
	key string // the layer ref
}

// newEpochWindow builds epochWindow.
func newEpochWindow(t *testing.T) epochWindow {
	t.Helper()
	ctx := context.Background()
	o := newOrgTeam(t)
	signedCommit(t, o.h, "Boss Person via codex", "agent.auto/codex/abc123@lore.invalid", "lore: memory add")
	maxActor, err := ids.Parse[ids.Actor](o.max.actor.String())
	if err != nil {
		t.Fatal(err)
	}
	mg := &gen{t: t, clock: hlc.NewClock(maxActor, time.Now)}
	key := branchlayer.Key{StoreBranch: testBranch, Folder: rowfs.FolderOrg, RepoKey: branchlayer.RepoKey("example.com/acme/app"), Branch: "feat/widgets"}
	mx := asWho(t, o.h.remote, o.max.email)
	syncOK(t, mx)
	layerWrite(t, mx, key, store.Change{Row: mg.row(newID(t), "pushed on the layer", hlc.HLC{})})
	if rep, err := mx.LayerPush(ctx); err != nil || len(rep.Pushed) != 1 {
		t.Fatalf("fixture: LayerPush = %+v, %v", rep, err)
	}
	layerWrite(t, mx, key, store.Change{Row: mg.row(newID(t), "local on the layer", hlc.HLC{})})
	return epochWindow{o: o, mx: mx, key: key.Ref()}
}

// TestSyncHoldsOldEpochLayersInTheRewriteWindowD1108 is devco:D-1108
// (bug hunt H-372, the rewrite window): an older lore's re-signing pushed
// the store branch at the new epoch first and the layer refs one by one
// after it. A teammate who synced in between, with a write waiting on a
// layer, failed the sync (the remote's copy of the layer "moved": its
// adoption had re-made the fetched copy), and a second sync merged the
// remote's old-epoch copy into the re-made layer and pushed it, putting
// the replaced (agent-signed) history back on the remote for good. From
// nothing: the re-signing, then the remote's layer refs put back to their
// old tips (the window). Both syncs in the window pass with the layer
// held (store.SyncReport.Waiting) and leave the remote's layer as it
// was; once the layer refs are moved, the next sync pushes the held
// write and no remote ref reaches the replaced history. Break-verified:
// without the hold the first sync is refused and the second one puts the
// old history back.
func TestSyncHoldsOldEpochLayersInTheRewriteWindowD1108(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEpochWindow(t)
	remote := w.o.h.remote
	before := remoteRefs(t, remote, "refs/lore/")
	boss := asWho(t, remote, w.o.boss.email)
	if res, err := boss.ResignAgentCommits(ctx, ResignRequest{}); err != nil || res.ToEpoch != 1 {
		t.Fatalf("ResignAgentCommits = %+v, %v", res, err)
	}
	after := remoteRefs(t, remote, "refs/lore/")
	if after[w.key] == before[w.key] {
		t.Fatalf("fixture: the re-signing did not move the layer: before %v after %v", before, after)
	}
	gitT(t, remote, "update-ref", w.key, before[w.key]) // the window: the layer still on the old history
	oldOnly := strings.Fields(gitT(t, remote, "rev-list", ArchiveRefPrefix+"0", "--not", testBranch))
	if len(oldOnly) == 0 {
		t.Fatal("fixture: the archive holds no commit the new history replaced")
	}
	for i := 1; i <= 2; i++ {
		rep, err := w.mx.Sync(ctx)
		if err != nil || len(rep.Refused) != 0 {
			t.Fatalf("sync %d in the window = %+v, %v; want it to pass with the layer held", i, rep.Refused, err)
		}
		if !strings.Contains(rep.Waiting, "1 branch layer(s) wait") {
			t.Fatalf("sync %d in the window: Waiting = %q; want the held layer named", i, rep.Waiting)
		}
		if got := remoteRefs(t, remote, "refs/lore/")[w.key]; got != before[w.key] {
			t.Fatalf("sync %d in the window moved the remote's layer %s -> %s", i, before[w.key], got)
		}
	}
	gitT(t, remote, "update-ref", w.key, after[w.key], before[w.key]) // the rewriter's layer push lands
	rep, err := w.mx.Sync(ctx)
	if err != nil || len(rep.Refused) != 0 || rep.Waiting != "" {
		t.Fatalf("sync after the window = %+v, %v, waiting %q; want the layer pushed", rep.Refused, err, rep.Waiting)
	}
	tip := remoteRefs(t, remote, "refs/lore/")[w.key]
	if tip == after[w.key] {
		t.Fatal("the held write on the layer was not pushed after the window")
	}
	reach := map[string]bool{}
	for _, id := range strings.Fields(gitT(t, remote, "rev-list", tip, testBranch)) {
		reach[id] = true
	}
	for _, id := range oldOnly {
		if reach[id] {
			t.Fatalf("the remote's branch or layer reaches %s of the replaced history", id)
		}
	}
}

// TestRewritePushesBranchAndLayersAtomicallyD1108 is the rewriter's side
// of devco:D-1108: the store branch at the new epoch and every re-made
// layer ref go out in ONE atomic push, so no clone can see one without
// the other. From nothing: a remote that refuses any update of a layer ref
// (a pre-receive hook); the re-signing fails with nothing changed on the
// remote's branch, and the admin's clone keeps its layer refs as they
// were. Break-verified: pushed one after the other, the branch moved to
// the new epoch while the layer push failed.
func TestRewritePushesBranchAndLayersAtomicallyD1108(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newEpochWindow(t)
	remote := w.o.h.remote
	boss := asWho(t, remote, w.o.boss.email)
	syncOK(t, boss)
	boss.fetchLoreRefs(ctx)
	main0 := gitT(t, remote, "rev-parse", testBranch)
	layers0 := remoteRefs(t, remote, "refs/lore/layer/")
	hook := filepath.Join(remote, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nwhile read old new ref; do case \"$ref\" in refs/lore/layer/*) echo \"layer refs are read-only here\" >&2; exit 1;; esac; done\nexit 0\n"), 0o755); err != nil { // #nosec G306 -- a test remote's hook must be executable
		t.Fatal(err)
	}
	local0 := gitT(t, boss.work, "for-each-ref", "--format=%(refname) %(objectname)", LayerTrackingPrefix)
	if _, err := boss.ResignAgentCommits(ctx, ResignRequest{}); err == nil {
		t.Fatal("the re-signing passed although the remote refused its layer refs")
	}
	if got := gitT(t, remote, "rev-parse", testBranch); got != main0 {
		t.Fatalf("the remote's branch moved to %s while its layer refs were refused; want it at %s", got, main0)
	}
	if got := remoteRefs(t, remote, "refs/lore/layer/"); !maps.Equal(got, layers0) {
		t.Fatalf("the remote's layer refs changed: %v, want %v", got, layers0)
	}
	if got := gitT(t, boss.work, "for-each-ref", "--format=%(refname) %(objectname)", LayerTrackingPrefix); got != local0 {
		t.Fatalf("the admin's clone kept re-made layer copies after a refused push:\n%s\nwant\n%s", got, local0)
	}
}
