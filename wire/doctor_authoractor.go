package wire

import (
	"context"
	"slices"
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
// grep, gitbackend.OrphanWriters; kept per clone in the lore home's
// cache/writerscan, so a later run reads only the rows changed since:
// OrphanWritersKept, devco:D-1123), so it sees a store an older lore
// already pushed that way, whatever cache the repo uses. The finding
// names the count and the repair: `lore doctor --fix` commits the row
// again when this clone's history still holds it (RestoreWriters; the
// roster check decides whether it is this person's to add); the next
// `lore sync` sends it. A row no history here holds is registered again
// by the actor's person (gitbackend.AuthorFix).
//
// devco:D-1092: in an org's store, another person's missing actor row
// that this clone's history no longer holds is not the reader's to
// repair (the person it belongs to registers it again): for a member it
// is a note (authorActorOthersLine) and --fix leaves it. One this clone
// can put back (lore doctor --fix, anyone may) and the member's own keep
// their warning and repair.
func (a *App) DoctorAuthorActors(ctx context.Context, fix bool) ([]DoctorFinding, error) {
	st, err := a.state(ctx)
	if err != nil {
		return nil, err
	}
	name := a.teamActorNamer(ctx)
	var own map[string]bool // read once, only when a member's finding needs it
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
		keep := gitbackend.WriterScanFile(a.opts.Home, gb.Dir()) // devco:D-1123: a later run reads only the rows changed since
		orphans, oerr := gb.OrphanWritersKept(ctx, keep)
		if oerr != nil {
			return nil, oerr
		}
		if len(orphans) == 0 {
			continue
		}
		org, admin := a.storeHistoryAdmin(ctx, gb.RemoteURL(), gb.Dir())
		othersOnly := func(o gitbackend.OrphanWriter) bool { return false }
		if !admin {
			if own == nil {
				own = a.ownActorIDs(ctx)
			}
			othersOnly = func(o gitbackend.OrphanWriter) bool { return !o.InHistory && !own[o.Actor] }
		}
		mineToFix := slices.ContainsFunc(orphans, func(o gitbackend.OrphanWriter) bool { return !othersOnly(o) })
		// devco:D-1099: a writer another attached store still holds (the
		// repo or store rows were moved from) is copied by --fix
		known := map[string]bool{}
		var copyable []string
		for _, o := range orphans {
			if !o.InHistory && a.knownWriter(ctx, st, src, o.Actor) {
				known[o.Actor] = true
				copyable = append(copyable, o.Actor)
			}
		}
		restored, failed := false, ""
		if fix && mineToFix {
			note, rerr := gb.RestoreWriters(ctx)
			restored = rerr == nil && note != ""
			if rerr != nil {
				failed = "; putting it back failed: " + rerr.Error()
			}
		}
		if fix && len(copyable) > 0 {
			if cerr := a.restoreKnownWriters(ctx, src, copyable); cerr != nil {
				failed = "; copying it failed: " + cerr.Error()
			} else {
				restored = true
			}
		}
		left := orphans
		if restored {
			if left, oerr = gb.OrphanWritersKept(ctx, keep); oerr != nil {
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
			if othersOnly(o) && !known[o.Actor] && !(fix && !still[o.Actor]) {
				out = append(out, DoctorFinding{Check: DoctorCheckAuthorActor, Level: DoctorNote, Store: src,
					Message: "store " + string(src) + ": " + strconv.Itoa(o.Rows) + " row(s) name " + who + " as their writer and the store holds no actor row for it; " + authorActorOthersLine(org)})
				continue
			}
			f := DoctorFinding{Check: DoctorCheckAuthorActor, Level: DoctorWarning, Store: src,
				Message: "store " + string(src) + ": " + strconv.Itoa(o.Rows) + " row(s) name " + who + " as their writer and the store holds no actor row for it, so everyone reading them sees that id instead of a name",
				Fix:     authorActorFix(o, known[o.Actor])}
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

// authorActorOthersLine is a member's line for another person's writer
// whose actor row no history here holds.
func authorActorOthersLine(org string) string {
	return "the person it belongs to (or an admin of " + org + ") can clean this up; nothing for you to do"
}

// authorActorFix is the repair line for one orphan writer: what the
// person reading it runs, or who has to. known: another attached store
// holds the actor's row and it is the reader's to copy (knownWriter).
func authorActorFix(o gitbackend.OrphanWriter, known bool) string {
	if o.InHistory {
		return "lore doctor --fix (this machine's copy of the store still has that actor's row in its history: it is committed again), then lore sync"
	}
	if known {
		return "lore doctor --fix (another store this repo reads still has that actor's row, as when rows were moved here without it: it is copied), then lore sync"
	}
	return "on the machine of the person it belongs to: " + gitbackend.AuthorFix
}
