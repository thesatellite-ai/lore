package wire

// move_writers.go — a moved row keeps a writer every reader can name
// (devco:D-1099, bug hunt H-363).
//
// A row names its creator and last writer (created_by, updated_by: act_
// ids); a reader shows the name from the actors row of that id in the
// store. A move copies the rows and, before, only the mover's own actors
// row: rows an agent (or an older local identity of the person) wrote in
// the repo or another store reached the target with writers it held no
// row for, so every reader there saw a bare act_ id, and `lore doctor`
// warned author_actor with a repair nobody could run (the agent may be
// long gone). A move of 891 rows from a repo into a team store, then on
// to a second store, left 799 such rows.
//
//	moved rows ─▶ their writers ─▶ the target (or a folder of its clone)
//	                               already holds the actors row?  yes ─▶ done
//	                                 │ no
//	                                 ▼
//	                 the row is readable in another attached store
//	                 (the move's source, the repo, a personal store)
//	                 and adding it is the mover's to do (movedWriterIsMine)
//	                   yes ─▶ the row is staged in the move's batch, under
//	                          the same id (an agent's owner first)
//	                   no  ─▶ left: `lore doctor` names it for the person it
//	                          belongs to (author_actor)
//
// The other side (devco:D-1103, bug hunt H-365): the move deletes the rows
// in each store it takes them from, and those deletion records name the
// mover as their last writer. A member who never wrote in that store
// (an org's second store) left it naming them with no actors row, so its
// readers saw a bare act_ id and doctor warned author_actor; the mover's
// own row is now written there too (ensureMoveSourceActors), as a delete
// (trash) does.

import (
	"context"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/auditfill"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// carryMovedWriters stages, in the move's batch (ctx), the actors row of
// every creator and last writer of rows that to cannot name yet. Why: the
// move keeps the rows' writers, so their rows must travel with them or the
// target shows bare ids (see the file comment). A client store keeps its
// own projections (ensureNamedActors) and the machine store keeps no
// actors, so both are left alone.
func (a *App) carryMovedWriters(ctx context.Context, st *state, to store.Source, rows []row.Row) error {
	if to == store.SourceMachine || st.eng.IsClient(to) {
		return nil
	}
	c := movedWriters{a: a, st: st, to: to, done: map[ids.ID[ids.Actor]]bool{}}
	for _, r := range rows {
		for _, id := range []ids.ID[ids.Actor]{r.CreatedBy, r.UpdatedBy} {
			if err := c.carry(ctx, id, 0); err != nil {
				return err
			}
		}
	}
	return nil
}

// moveSources are the stores refs are taken from, but to, the repo and
// the machine store, resolved before the move (after it a ref without a
// store finds the copy in to). Why the repo is left out: its rows keep no
// writer stamps, and a linked repo keeps nothing of a row that left it
// (devco D-731). A ref whose row cannot be read is left to the move, which
// reports it.
func moveSources(ctx context.Context, st *state, to store.Source, refs []engine.Ref) []store.Source {
	done := map[store.Source]bool{to: true, store.SourceRepo: true, store.SourceMachine: true}
	var out []store.Source
	for _, r := range refs {
		src := r.Store
		if src == "" {
			s, _, err := st.eng.Get(ctx, r)
			if err != nil {
				continue
			}
			src = s
		}
		if src = st.eng.StoreName(src); !done[src] {
			done[src] = true
			out = append(out, src)
		}
	}
	return out
}

// ensureMoveSourceActors writes the mover's actors row into each of srcs
// (ensureActor) once the move's deletion records landed there. Why: those
// records name the mover as their writer, and a store must hold the row of
// every writer its rows name (see the file comment). The write is direct,
// not staged with the move: a stage holds one write per row key, so the
// same actors row staged for the target would swallow it, and a single
// move writes its tombstone straight to the source store anyway.
func (a *App) ensureMoveSourceActors(ctx context.Context, st *state, srcs []store.Source) error {
	ctx = engine.Unstaged(ctx)
	for _, src := range srcs {
		if err := a.ensureActor(ctx, st, src); err != nil {
			return errs.Prefix("move: write your actor row to store "+string(src)+", whose moved rows' deletion records name you", err)
		}
	}
	return nil
}

// movedWriters is one move's carry of its writers' actors rows.
type movedWriters struct {
	a    *App
	st   *state
	to   store.Source
	done map[ids.ID[ids.Actor]]bool
	// mine is the mover's own act_ ids (ownActorIDs), read on first need
	mine map[string]bool
	// orgChecked/admin: whether to is an org's store whose roster the mover
	// may not add to (read once)
	orgChecked, admin bool
}

// maxOwnerDepth bounds the owner chain carry follows (an agent's owner is a
// person; a longer chain is a broken row, never followed forever).
const maxOwnerDepth = 2

// carry stages id's actors row in the target when it is missing there and
// known elsewhere, its owner's row first.
func (c *movedWriters) carry(ctx context.Context, id ids.ID[ids.Actor], depth int) error {
	if id.IsZero() || c.done[id] || auditfill.IsUnknown(id) || depth > maxOwnerDepth {
		return nil
	}
	c.done[id] = true
	ref := engine.Ref{Store: c.to, Table: schema.TableActors, ID: id.Any()}
	if _, cur, err := c.st.eng.Get(ctx, ref); err == nil && !cur.Deleted {
		return nil
	} else if err != nil && !errs.Has(err, errs.NotFound) {
		return err
	}
	if held, err := actorHeldBySibling(ctx, c.st, c.to, id); err != nil || held {
		return err
	}
	src, ok, err := actorRowElsewhere(ctx, c.st, c.to, id)
	if err != nil || !ok {
		return err // no attached store knows it: doctor's author_actor names it
	}
	owner, _ := ids.Parse[ids.Actor](fieldText(src, rosterFieldOwner))
	if !c.isMine(ctx, id, owner) {
		return nil // another person's actor in an org store: theirs (or an admin's) to add
	}
	if err := c.carry(ctx, owner, depth+1); err != nil {
		return err
	}
	fields := make(map[string]value.Value, len(src.Fields))
	for k, v := range src.Fields {
		if v != nil {
			fields[k] = v
		}
	}
	if _, err := c.st.eng.CreateWithID(ctx, c.to, schema.TableActors, id.Any(), fields); err != nil && !errs.Has(err, errs.Stale) {
		return errs.Prefix("move: carry the actor row of writer "+id.String()+" to store "+string(c.to), err)
	}
	return nil
}

// isMine reports whether the mover may add actor id (owned by owner, zero
// for a person) to the target: always outside an org's store and for an
// admin of the org; else only the mover's own identities and their agents,
// the rows the push's roster check lets a member add (carryAuthors).
func (c *movedWriters) isMine(ctx context.Context, id, owner ids.ID[ids.Actor]) bool {
	if !c.orgChecked {
		c.orgChecked, c.admin = true, true
		if gb := gitOf(c.st.byName[c.to]); gb != nil {
			_, c.admin = c.a.storeHistoryAdmin(ctx, gb.RemoteURL(), gb.Dir())
		}
	}
	if c.admin {
		return true
	}
	if c.mine == nil {
		c.mine = c.a.ownActorIDs(ctx)
		c.mine[c.st.actor.String()] = true
		if !c.st.agentOwner.IsZero() {
			c.mine[c.st.agentOwner.String()] = true
		}
	}
	return c.mine[id.String()] || (!owner.IsZero() && c.mine[owner.String()])
}

// knownWriter reports whether actor id, missing from store to, is held by
// another attached store and is the person's to add there (isMine): `lore
// doctor --fix` then copies it (restoreKnownWriters). Read errors count as
// not known, so the check falls back to the owner's repair line.
func (a *App) knownWriter(ctx context.Context, st *state, to store.Source, actor string) bool {
	id, err := ids.Parse[ids.Actor](actor)
	if err != nil || st.eng.IsClient(to) {
		return false
	}
	src, ok, err := actorRowElsewhere(ctx, st, to, id)
	if err != nil || !ok {
		return false
	}
	owner, _ := ids.Parse[ids.Actor](fieldText(src, rosterFieldOwner))
	c := movedWriters{a: a, st: st, to: to, done: map[ids.ID[ids.Actor]]bool{}}
	return c.isMine(ctx, id, owner)
}

// restoreKnownWriters writes into store to, in one batch, the actors row of
// each of actors that another attached store holds and the person may add
// (movedWriters.carry): the repair of rows a move brought in before
// devco:D-1099 without their writers. The next sync sends the rows.
func (a *App) restoreKnownWriters(ctx context.Context, to store.Source, actors []string) error {
	st, err := a.writeState(ctx)
	if err != nil {
		return err
	}
	_, err = a.withActorRows(ctx, st, func(ctx context.Context) (engine.Written, error) {
		c := movedWriters{a: a, st: st, to: to, done: map[ids.ID[ids.Actor]]bool{}}
		for _, s := range actors {
			id, perr := ids.Parse[ids.Actor](s)
			if perr != nil {
				continue
			}
			if cerr := c.carry(ctx, id, 0); cerr != nil {
				return engine.Written{}, cerr
			}
		}
		return engine.Written{}, nil
	})
	return err
}
