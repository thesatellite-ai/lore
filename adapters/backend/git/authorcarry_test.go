package git

import (
	"context"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/store"
)

// actorRow is the actors row of g's writer.
func actorRow(t *testing.T, g *gen, name string) store.Row {
	t.Helper()
	v, err := value.TextOf(name)
	if err != nil {
		t.Fatal(err)
	}
	stamp := g.clock.Now(hlc.HLC{})
	r, err := store.FromRow(row.Row{Table: actorsTable, ID: stamp.Actor.Any(), HLC: stamp, UpdatedAt: stamp.Wall, UpdatedBy: stamp.Actor,
		Fields: map[string]value.Value{"display_name": v}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// writerOf is the actor g's rows name as their writer.
func writerOf(g *gen) ids.ID[ids.Actor] { return g.clock.Now(hlc.HLC{}).Actor }

// actorFile is the actors row file of id at the remote's tip ("" when the
// remote holds none).
func actorFile(t *testing.T, remote string, id ids.ID[ids.Actor]) string {
	t.Helper()
	for _, p := range lines(gitT(t, remote, "ls-tree", "-r", "--name-only", testBranch)) {
		if strings.HasSuffix(p, "/"+actorsDir+id.String()+".json") {
			return p
		}
	}
	return ""
}

// rebuiltWithoutActor is a clone whose writer registered its actors row
// in one commit and wrote two rows in the next ones, rebuilt by hand the
// way the report did: back on the remote, then only the row commits. The
// store already holds another writer's actors row (a store with a
// roster). keepHistory false also drops every trace of the registration
// from the clone (reflog and unreachable objects).
func rebuiltWithoutActor(t *testing.T, keepHistory bool) (remote string, a *Backend, g *gen) {
	t.Helper()
	ctx := context.Background()
	remote = newRemote(t, true)
	a = clone(t, remote, WithMerger(newestMerger{}))
	admin := newGen(t)
	write(t, a, store.Change{Row: actorRow(t, admin, "Alice")})
	if _, err := a.SyncWith(ctx, SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	start := gitT(t, a.Dir(), "rev-parse", "HEAD")
	g = newGen(t)
	write(t, a, store.Change{Row: actorRow(t, g, "Bob via codex")})
	var picks []string
	for _, body := range []string{"one", "two"} {
		write(t, a, store.Change{Row: g.row(newID(t), body, hlc.HLC{})})
		picks = append(picks, gitT(t, a.Dir(), "rev-parse", "HEAD"))
	}
	gitT(t, a.Dir(), "reset", "--quiet", "--hard", start)
	for _, c := range picks {
		gitT(t, a.Dir(), "cherry-pick", c)
	}
	if !keepHistory {
		gitT(t, a.Dir(), "reflog", "expire", "--expire=now", "--all")
		gitT(t, a.Dir(), "gc", "--quiet", "--prune=now")
	}
	return remote, a, g
}

// TestPushCarriesTheWritersActorRow (devco:D-1057, bug hunt H-320): rows
// whose writer has no actors row in the store never reach the remote
// alone. The registration commit a hand-made rebuild left out is still in
// the clone's history, so the sync sends the actors row with the rows, in
// every push mode. Break-verified: with missingWriters off the push lands
// and the remote holds two rows naming an actor it has no row for.
func TestPushCarriesTheWritersActorRow(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]SyncOptions{"plain": {}, "squash": {Squash: true}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			remote, a, g := rebuiltWithoutActor(t, true)
			rep, err := a.SyncWith(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			if rep.Held != "" || len(rep.Refused) > 0 || !rep.Pushed {
				t.Fatalf("the sync did not push: %+v", rep)
			}
			if actorFile(t, remote, writerOf(g)) == "" {
				t.Fatalf("the remote holds the rows without their writer's actors row:\n%s", gitT(t, remote, "ls-tree", "-r", "--name-only", testBranch))
			}
			if !strings.Contains(rep.Repair, writerOf(g).String()) {
				t.Fatalf("the sync must say it sent the actor row, got %q", rep.Repair)
			}
			if gitT(t, a.Dir(), "status", "--porcelain") != "" {
				t.Fatal("the carry left the clone's worktree dirty")
			}
			if left, err := a.OrphanWriters(context.Background()); err != nil || len(left) != 0 {
				t.Fatalf("orphan writers after the push: %v %v", left, err)
			}
		})
	}
}

// TestPushWithoutTheWritersActorRowSaysSo (devco:D-1057): when the clone
// holds no trace of the writer's actors row, the rows still go out (a
// migration's rows name writers the store never held), and the sync names
// the actor, the count and how its row is registered again; doctor's view
// lists it until the row is there.
func TestPushWithoutTheWritersActorRowSaysSo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	remote, a, g := rebuiltWithoutActor(t, false)
	rep, err := a.SyncWith(ctx, SyncOptions{Squash: true})
	if err != nil || rep.Held != "" || !rep.Pushed {
		t.Fatalf("sync: %+v %v", rep, err)
	}
	for _, s := range []string{writerOf(g).String(), AuthorFix, "2 row(s)", "holds no actor row"} {
		if !strings.Contains(rep.Repair, s) {
			t.Fatalf("the sync's line lacks %q:\n%s", s, rep.Repair)
		}
	}
	orphans, err := a.OrphanWriters(ctx)
	if err != nil || len(orphans) != 1 || orphans[0].Actor != writerOf(g).String() || orphans[0].Rows != 2 || orphans[0].InHistory {
		t.Fatalf("orphan writers: %+v %v", orphans, err)
	}
	// the writer's row arrives (the fix the line names): nothing is left
	write(t, a, store.Change{Row: actorRow(t, g, "Bob via codex")})
	rep, err = a.SyncWith(ctx, SyncOptions{Squash: true})
	if err != nil || rep.Held != "" || !rep.Pushed || rep.Repair != "" {
		t.Fatalf("the sync after the actors row is back: %+v %v", rep, err)
	}
	if actorFile(t, remote, writerOf(g)) == "" {
		t.Fatal("the remote lacks the actors row")
	}
	if left, err := a.OrphanWriters(ctx); err != nil || len(left) != 0 {
		t.Fatalf("orphan writers after the row is back: %v %v", left, err)
	}
}

// TestRestoreWritersRepairsAStoreAlreadyPushed (devco:D-1057): a store an
// older lore pushed without the writer's actors row. doctor's view names
// the actor with its rows; the restore commits the row from the clone's
// history, and the next sync sends it.
func TestRestoreWritersRepairsAStoreAlreadyPushed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	remote, a, g := rebuiltWithoutActor(t, true)
	gitT(t, a.Dir(), "push", "--quiet", RemoteName, "HEAD:"+testBranch) // what the older lore did
	gitT(t, a.Dir(), "fetch", "--quiet", RemoteName)
	orphans, err := a.OrphanWriters(ctx)
	if err != nil || len(orphans) != 1 || orphans[0].Rows != 2 || !orphans[0].InHistory {
		t.Fatalf("orphan writers: %+v %v", orphans, err)
	}
	note, err := a.RestoreWriters(ctx)
	if err != nil || !strings.Contains(note, writerOf(g).String()) {
		t.Fatalf("restore: %q %v", note, err)
	}
	if rep, err := a.SyncWith(ctx, SyncOptions{}); err != nil || rep.Held != "" {
		t.Fatalf("sync: %+v %v", rep, err)
	}
	if actorFile(t, remote, writerOf(g)) == "" {
		t.Fatal("the remote lacks the restored actors row")
	}
	if left, err := a.OrphanWriters(ctx); err != nil || len(left) != 0 {
		t.Fatalf("orphan writers after the restore: %v %v", left, err)
	}
}
