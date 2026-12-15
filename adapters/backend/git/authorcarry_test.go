package git

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/logic/auditfill"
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

// TestPushWithoutTheWritersActorRowIsKept (devco:D-1063, owner decision
// 14; it was TestPushWithoutTheWritersActorRowSaysSo of D-1057, which let
// the rows out with a line): when the clone holds no trace of the actors
// row of a writer whose rows a person or an agent wrote, nothing is
// pushed, the commits stay local, and the sync names the actor, the
// count, the commits kept and how the actor is registered again; doctor's
// view of the remote stays clean. Once the actors row is there the next
// sync sends everything.
func TestPushWithoutTheWritersActorRowIsKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	remote, a, g := rebuiltWithoutActor(t, false)
	before := gitT(t, remote, "rev-parse", testBranch)
	for _, o := range []SyncOptions{{Squash: true}, {}, {Squash: true}} { // a second and third sync answer the same: nothing was folded
		rep, err := a.SyncWith(ctx, o)
		if err != nil || rep.Pushed || rep.Repair != "" {
			t.Fatalf("sync %+v: %+v %v", o, rep, err)
		}
		for _, s := range []string{writerOf(g).String(), AuthorFix, "2 row(s) to send", "holds no actor row", "2 local commit(s) kept on this machine, not pushed"} {
			if !strings.Contains(rep.Held, s) {
				t.Fatalf("sync %+v: the refusal lacks %q:\n%s", o, s, rep.Held)
			}
		}
		if now := gitT(t, remote, "rev-parse", testBranch); now != before {
			t.Fatalf("sync %+v: the remote moved from %s to %s: rows went out without their writer's actors row", o, before, now)
		}
	}
	// the writer's row arrives (the fix the line names): everything goes
	write(t, a, store.Change{Row: actorRow(t, g, "Bob via codex")})
	rep, err := a.SyncWith(ctx, SyncOptions{Squash: true})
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

// unregistered is a clone of a store with a roster (another writer's
// actors row is pushed) and a writer g that never registered there.
func unregistered(t *testing.T) (remote string, a *Backend, g *gen) {
	t.Helper()
	remote = newRemote(t, true)
	a = clone(t, remote, WithMerger(newestMerger{}))
	write(t, a, store.Change{Row: actorRow(t, newGen(t), "Alice")})
	if _, err := a.SyncWith(context.Background(), SyncOptions{}); err != nil {
		t.Fatal(err)
	}
	return remote, a, newGen(t)
}

// TestSystemWritersRowsGoOutWithALine (devco:D-1063): rows a migration,
// an adopt or a row move wrote keep writers this machine cannot register,
// so their push goes out and the sync names the writer (D-1057's line);
// the same rows under a person's op are kept back. A person's row beside
// a migration's holds the whole push and counts only its own row.
func TestSystemWritersRowsGoOutWithALine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		op   string
		kept bool
	}{
		{"migrate.run", false}, {"store.adopt", false}, {"row.move", false},
		{"memory.add", true}, {"rule.edit", true}, {"batch.apply", true}, {"branch.land", true},
	} {
		t.Run(tc.op, func(t *testing.T) {
			t.Parallel()
			_, a, g := unregistered(t)
			for _, body := range []string{"one", "two"} {
				if err := a.WriteBatch(ctx, Batch{Op: tc.op}, []store.Change{{Row: g.row(newID(t), body, hlc.HLC{})}}); err != nil {
					t.Fatal(err)
				}
			}
			for _, squash := range []bool{false, true} {
				rep, err := a.SyncWith(ctx, SyncOptions{Squash: squash})
				if err != nil {
					t.Fatal(err)
				}
				if tc.kept {
					if rep.Pushed || !strings.Contains(rep.Held, "2 row(s) to send name "+writerOf(g).String()) {
						t.Fatalf("a person's write whose writer has no actors row went out (squash %v): %+v", squash, rep)
					}
					continue
				}
				if rep.Held != "" || (!squash && (!rep.Pushed || !strings.Contains(rep.Repair, "2 row(s) sent name "+writerOf(g).String()))) {
					t.Fatalf("a system writer's rows were kept back or sent without the line (squash %v): %+v", squash, rep)
				}
			}
		})
	}
	t.Run("a person's row beside a migration's", func(t *testing.T) {
		t.Parallel()
		remote, a, g := unregistered(t)
		before := gitT(t, remote, "rev-parse", testBranch)
		for _, op := range []string{"migrate.run", "memory.add"} {
			if err := a.WriteBatch(ctx, Batch{Op: op}, []store.Change{{Row: g.row(newID(t), op, hlc.HLC{})}}); err != nil {
				t.Fatal(err)
			}
		}
		rep, err := a.SyncWith(ctx, SyncOptions{Squash: true})
		if err != nil || rep.Pushed || !strings.Contains(rep.Held, "1 row(s) to send name ") || !strings.Contains(rep.Held, "2 local commit(s) kept") {
			t.Fatalf("sync: %+v %v", rep, err)
		}
		if now := gitT(t, remote, "rev-parse", testBranch); now != before {
			t.Fatal("the remote moved")
		}
	})
}

// TestUnknownWriterIsNeverMissing (devco:D-1094, bug hunt H-358): a
// migration from lore 0.1.17 names the reserved `unknown` actor as the
// writer of every row that version wrote without one. No store holds an
// actors row for it, so the push guard must let such rows out without a
// line, and doctor's view must not list it, whatever op made the commit
// (a person's op here, the strictest case). Break-verified: without
// reservedWriter in missingWriters the push is held naming act_0000…;
// without it in OrphanWriters doctor lists it.
func TestUnknownWriterIsNeverMissing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	remote, a, _ := unregistered(t)
	before := gitT(t, remote, "rev-parse", testBranch)
	unknown := &gen{t: t, clock: hlc.NewClock(auditfill.UnknownActor(), time.Now)}
	for _, body := range []string{"one", "two"} {
		if err := a.WriteBatch(ctx, Batch{Op: "memory.add"}, []store.Change{{Row: unknown.row(newID(t), body, hlc.HLC{})}}); err != nil {
			t.Fatal(err)
		}
	}
	if left, err := a.OrphanWriters(ctx); err != nil || len(left) != 0 {
		t.Fatalf("doctor's view lists the reserved unknown actor as a writer with no actors row: %v %v", left, err)
	}
	rep, err := a.SyncWith(ctx, SyncOptions{Squash: true})
	if err != nil || rep.Held != "" || !rep.Pushed || rep.Repair != "" {
		t.Fatalf("rows naming the reserved unknown actor were kept back or sent with a repair line: %+v %v", rep, err)
	}
	if now := gitT(t, remote, "rev-parse", testBranch); now == before {
		t.Fatal("the remote did not move")
	}
}

// TestSystemWriteClass (devco:D-1063) pins the one list that says which
// rows only warn: a change here is a change of owner decision 14.
func TestSystemWriteClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		table, subject string
		system         bool
	}{
		{"memories", "lore: migrate run mem_1 (3 rows)", true},
		{"memories", "lore: store adopt mem_1", true},
		{"memories", "lore: row move mem_1", true},
		{"memories", "lore: move 3 row(s) from kb to team", true},
		{"memories", "lore: batch 3 rows (memories 3)", true},
		// a migration's layout commits move rows and change no writer (devco:D-1094, H-358)
		{"memories", FlattenSubject, true},
		{"memories", StoreDirSubject, true},
		{"memories", PersonalFlattenSubject, true},
		{"memories", "", true}, // no local commit wrote it: merged in from the remote
		{projectsTable, "lore: project add prj_1", true},
		{"machines", "lore: machine register mch_1", true},
		{"memories", "lore: memory add mem_1", false},
		{"memories", "lore: memory save mem_1", false},
		{"rules", "lore: rule edit rul_1", false},
		{"decisions", "lore: decision add dec_1", false},
		{"tasks", "lore: task claim tsk_1", false},
		{"memories", "lore: batch apply: 3 ops from notes.jsonl, batch bat_1 (3 rows)", false},
		{"memories", "lore: branch promote mem_1", false},
		{"memories", "lore: land feat into main (app)", false},
		{"memories", "a commit made by hand", false},
		{"memories", "lore: migrated by hand", false},
	} {
		if got := systemWrite(tc.table, tc.subject); got != tc.system {
			t.Errorf("systemWrite(%q, %q) = %v, want %v", tc.table, tc.subject, got, tc.system)
		}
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
