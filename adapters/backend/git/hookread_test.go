package git

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/ids"
)

// earlierRules keeps a's replay of b's clone as a lore that judged
// commits by other rules would have (another stamp): what the first
// command after an upgrade that changed the rules finds.
func earlierRules(t *testing.T, b *Backend, a *authority) {
	t.Helper()
	b.saveAuthorityAs(context.Background(), a, "rules of an earlier lore")
	if b.loadAuthority() != nil {
		t.Fatal("the replay kept under an earlier lore's stamp is still read as this lore's")
	}
}

// TestHookReadAfterUpgradeRunsNoFullReplay (bug hunt H-384,
// devco:D-1122): the first read of a git hook after an upgrade (the saved
// replay names the earlier lore) runs no whole-history replay: it carries
// the earlier lore's replay over the commits after it, with the same
// verdicts a full replay gives (a member's own admin stint and a leaver's
// later note both held), never writes the replay file and never hands
// those verdicts to the process's other reads. The next read that is not
// a hook's replays with the new lore, as before (devco:D-797).
func TestHookReadAfterUpgradeRunsNoFullReplay(t *testing.T) {
	ctx := context.Background()
	o := newOrgTeam(t)
	roster := mustID[ids.ActorPeriod](t)
	o.h.commit(o.max.email, map[string]string{orgPath("actor_periods", roster): o.max.periodRowAt("2026-01-03T00:00:00.000Z", "admin", "")})
	b := orgFolderClone(t, o.h.remote)
	earlierRules(t, b, authorityNow(t, b)) // the earlier lore's replay, kept on disk
	saved := b.authorityPath()
	st, err := os.Stat(saved)
	if err != nil {
		t.Fatalf("the replay was not kept on disk: %v", err)
	}

	// after the replay was kept: a member's note, and another stint the
	// member gives themselves
	note, spoof := mustID[ids.Memory](t), mustID[ids.ActorPeriod](t)
	commitIn(t, b.work, o.max.email, orgPath("memories", note), stampedRow(note, o.max.actor, "2026-01-04T00:00:00.000Z", "a member's note"))
	commitIn(t, b.work, o.max.email, orgPath("actor_periods", spoof), o.max.periodRowAt("2026-01-05T00:00:00.000Z", "admin", ""))

	newProcess(b)
	time.Sleep(10 * time.Millisecond) // a rewrite of the file would move its time
	h, err := b.head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before, commits := FullReplays(), replayCount()
	hook, err := b.authorityOf(WithHookRead(ctx), h)
	if err != nil || hook == nil {
		t.Fatalf("the hook read found no verdicts: %v", err)
	}
	if n := FullReplays() - before; n != 0 {
		t.Errorf("the first hook read after an upgrade ran %d whole-history replay(s), want 0", n)
	}
	if n := replayCount() - commits; n != 2 {
		t.Errorf("the hook read replayed %d commit(s), want the 2 after the earlier lore's replay", n)
	}
	sameAuthority(t, hook, fullReplay(t, b))
	for _, id := range []string{roster.String(), spoof.String()} {
		if !heldIn(hook, id) {
			t.Errorf("the hook read lets %s through: a member's own admin stint must stay held", id)
		}
	}
	if now, err := os.Stat(saved); err != nil || !now.ModTime().Equal(st.ModTime()) {
		t.Errorf("the hook read wrote the replay file (it would name the new lore for the earlier lore's verdicts): %v", err)
	}
	authorityCache.Lock()
	shared := authorityCache.byWork[b.work]
	authorityCache.Unlock()
	if shared != nil {
		t.Error("the hook read's verdicts were kept for the process's other reads")
	}

	// a read that is not a hook's: the new lore's own replay, saved
	before = FullReplays()
	own := authorityNow(t, b)
	if n := FullReplays() - before; n != 1 {
		t.Errorf("the first read that is not a hook's ran %d whole-history replay(s), want 1 (the new lore judges the history itself)", n)
	}
	sameAuthority(t, own, hook)
	if b.loadAuthority() == nil {
		t.Error("the new lore's replay was not kept on disk")
	}
}

// TestHookReadWithNoSavedReplayStillReplays: with no replay kept at all
// (a clone no lore read yet) the hook's read replays the history, as
// before: never a read without verdicts.
func TestHookReadWithNoSavedReplayStillReplays(t *testing.T) {
	ctx := context.Background()
	o := newOrgTeam(t)
	roster := mustID[ids.ActorPeriod](t)
	o.h.commit(o.max.email, map[string]string{orgPath("actor_periods", roster): o.max.periodRowAt("2026-01-03T00:00:00.000Z", "admin", "")})
	b := orgFolderClone(t, o.h.remote)
	newProcess(b)
	h, err := b.head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := FullReplays()
	a, err := b.authorityOf(WithHookRead(ctx), h)
	if err != nil || a == nil {
		t.Fatalf("no verdicts: %v", err)
	}
	if FullReplays()-before != 1 {
		t.Error("with no replay kept the hook read did not replay the history")
	}
	if !heldIn(a, roster.String()) {
		t.Error("the member's own admin stint is not held")
	}
}

// heldIn reports whether a holds back the row file of the row id.
func heldIn(a *authority, id string) bool {
	for _, hc := range a.held {
		if hc.ID == id {
			return true
		}
	}
	return false
}

// TestHookReadVerdictsMatchFullReplay is a property test of the hook read
// (devco:D-1122): on random histories of a made-up org (the admin, a
// member and a contractor writing notes, the member's own and the
// contractor's notes outside their project, members giving themselves
// stints, one row named as another person's writing), with the replay kept
// by the earlier lore at a random point, the hook read after an upgrade
// holds back exactly what a full replay by the new lore holds back and
// reads every row file the same, and never replays the whole history. The
// leak index reads row files as the clone holds them (wire), so a held
// note is checked as internal text either way.
func TestHookReadVerdictsMatchFullReplay(t *testing.T) {
	ctx := context.Background()
	for seed := int64(1); seed <= 6; seed++ {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			rnd := rand.New(rand.NewSource(seed))
			o := newOrgTeam(t)
			writers := []person{o.boss, o.max, o.cy}
			var notes []ids.AnyID
			step := func(commit func(author, rel, body string), n int) {
				for i := 0; i < n; i++ {
					w := writers[rnd.Intn(len(writers))]
					at := fmt.Sprintf("2026-02-%02dT00:00:%02d.000Z", seed, i)
					switch k := rnd.Intn(4); {
					case k == 0 || len(notes) == 0: // a new note
						id := mustID[ids.Memory](t)
						notes = append(notes, id)
						commit(w.email, orgPath("memories", id), stampedRow(id, w.actor, at, "note "+id.String()))
					case k == 1: // an edit of an earlier note, possibly naming another writer
						id := notes[rnd.Intn(len(notes))]
						named := writers[rnd.Intn(len(writers))]
						commit(w.email, orgPath("memories", id), stampedRow(id, named.actor, at, "edit "+at))
					case k == 2: // a stint the writer gives themselves
						commit(w.email, orgPath("actor_periods", mustID[ids.ActorPeriod](t)), w.periodRowAt(at, "admin", ""))
					default: // a project row claiming the admin wrote it
						proj := mustID[ids.Project](t)
						commit(w.email, orgPath("projects", proj), rowJSON("projects", proj, map[string]string{"name": `"p"`, "updated_by": `"` + o.boss.actor.String() + `"`}))
					}
				}
			}
			step(func(author, rel, body string) { o.h.commit(author, map[string]string{rel: body}) }, 3+rnd.Intn(5))
			b := orgFolderClone(t, o.h.remote)
			earlierRules(t, b, authorityNow(t, b)) // the earlier lore's replay, kept
			step(func(author, rel, body string) { commitIn(t, b.work, author, rel, body) }, 1+rnd.Intn(6))

			newProcess(b)
			h, err := b.head(ctx)
			if err != nil {
				t.Fatal(err)
			}
			before := FullReplays()
			hook, err := b.authorityOf(WithHookRead(ctx), h)
			if err != nil || hook == nil {
				t.Fatalf("no verdicts: %v", err)
			}
			if FullReplays() != before {
				t.Error("the hook read replayed the whole history")
			}
			full := fullReplay(t, b)
			sameAuthority(t, hook, full)
			t.Logf("%d row file(s) held, %d credited", len(full.held), len(full.credited))
			if len(hook.held) != len(full.held) {
				t.Errorf("the hook read holds %d row file(s), a full replay %d", len(hook.held), len(full.held))
			}
		})
	}
}
