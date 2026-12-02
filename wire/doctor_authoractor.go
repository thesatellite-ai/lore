package wire

import (
	"context"
	"strconv"
	"strings"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/store"
)

// DoctorCheckAuthorActor is the "rows whose writer has no actor row in
// the store" check of `lore doctor` (devco:D-1057, bug hunt H-320).
const DoctorCheckAuthorActor DoctorCheck = "author_actor"

// DoctorAuthorActors warns, once per store clone and actor, about rows
// that name an actor as their creator or last writer while no folder of
// the store holds that actor's row: every reader of the store sees a bare
// act_ id where a name belongs. It reads the clone's row files (one git
// grep, gitbackend.OrphanWriters), so it sees a store an older lore
// already pushed that way, whatever cache the repo uses. The finding
// names the count and the repair: `lore doctor --fix` commits the row
// again when this clone's history still holds it (RestoreWriters; the
// roster check decides whether it is this person's to add); the next
// `lore sync` sends it. A row no history here holds is registered again
// by the actor's person (gitbackend.AuthorFix).
func (a *App) DoctorAuthorActors(ctx context.Context, fix bool) ([]DoctorFinding, error) {
	st, err := a.state(ctx)
	if err != nil {
		return nil, err
	}
	name := a.teamActorNamer(ctx)
	var out []DoctorFinding
	seen := map[string]bool{}
	for i, src := range st.eng.Stores() {
		if src == store.SourceMachine || i >= len(st.backends) {
			continue
		}
		gb := gitOf(st.backends[i])
		if gb == nil || seen[gb.Dir()] {
			continue // one check per clone: its folders share the actors rows
		}
		seen[gb.Dir()] = true
		orphans, oerr := gb.OrphanWriters(ctx)
		if oerr != nil {
			return nil, oerr
		}
		if len(orphans) == 0 {
			continue
		}
		restored, failed := false, ""
		if fix {
			note, rerr := gb.RestoreWriters(ctx)
			restored = rerr == nil && note != ""
			if rerr != nil {
				failed = "; putting it back failed: " + rerr.Error()
			}
		}
		left := orphans
		if restored {
			if left, oerr = gb.OrphanWriters(ctx); oerr != nil {
				return nil, oerr
			}
		}
		still := map[string]bool{}
		for _, o := range left {
			still[o.Actor] = true
		}
		for _, o := range orphans {
			// a writer this machine can still name (an agent of a known
			// person) is shown by name with its id, never as a bare id
			who := name(o.Actor)
			if !strings.Contains(who, o.Actor) {
				who += " (" + o.Actor + ")" // the namer's own "unnamed writer act_…" already shows the id
			}
			f := DoctorFinding{Check: DoctorCheckAuthorActor, Level: DoctorWarning, Store: src,
				Message: "store " + string(src) + ": " + strconv.Itoa(o.Rows) + " row(s) name " + who + " as their writer and the store holds no actor row for it, so everyone reading them sees that id instead of a name",
				Fix:     authorActorFix(o)}
			if fix && still[o.Actor] {
				f.Message += failed
			}
			if fix && !still[o.Actor] {
				f.Fixed = true
				f.Message += "; its actor row is back in this machine's copy of the store, and the next lore sync sends it"
			}
			out = append(out, f)
		}
	}
	return out, nil
}

// authorActorFix is the repair line for one orphan writer: what the
// person reading it runs, or who has to.
func authorActorFix(o gitbackend.OrphanWriter) string {
	if o.InHistory {
		return "lore doctor --fix (this machine's copy of the store still has that actor's row in its history: it is committed again), then lore sync"
	}
	return "on the machine of the person it belongs to: " + gitbackend.AuthorFix
}
