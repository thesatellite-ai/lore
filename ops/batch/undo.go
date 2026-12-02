package batch

// `lore batch undo <bat_…>` (TSQ6, DELETION 2.8 / 3.13; Q-R3-1 was a
// coordinator default, built by FA-DEL-3):
//
//	undo ─► BatchEvents (this machine's log, Q-R3-8) ─► rows of the batch
//	     ├► any "purge" row, or an "update" row without a before-image
//	     │   (a batch older than R14's log) ─► E_UNSUPPORTED
//	     ├► "update" rows (an edit batch: meta set/unset, resource edit or
//	     │   check, the edits of an import; R14, PASS3-A-6) ─► every row
//	     │   still at the batch's hlc? else E_STALE naming the rows changed
//	     │   since, nothing written (P3-BATCH-1) ─► one new batch of the
//	     │   same kind putting each row back to its image before the batch,
//	     │   staged: one store write (one commit) per store, not one per row
//	     │   (devco:D-1000, store growth item 4)
//	     ├► "trash" rows (a delete batch) ─► Undoer.Restore(bat_) — the same
//	     │   write as `lore trash restore <bat_…>`; rows purged since are
//	     │   listed as skipped, never brought back (DQ4)
//	     └► "create" rows (an import, a bulk add) ─► ask (--yes) ─► one new
//	         delete batch moving each still-alive created row to the trash,
//	         as one delete (ManyDeleter: one commit per store) when the Env
//	         has it

import (
	"bytes"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/plural"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/ops/internal/bulk"
	"github.com/thesatellite-ai/lore/ops/internal/lookup"
	"github.com/thesatellite-ai/lore/ops/internal/textcut"
	"github.com/thesatellite-ai/lore/ops/internal/upgrade"
	"github.com/thesatellite-ai/lore/ops/profilestore"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// OpUndo is `lore batch undo`.
const OpUndo = "batch.undo"

// Batch log actions undo reads (engine.Action values, as the log keeps them).
const (
	actCreate  = string(engine.ActionCreate)
	actUpdate  = string(engine.ActionUpdate)
	actPurge   = string(engine.ActionPurge)
	actDelete  = string(engine.ActionDelete)
	actTrash   = string(engine.ActionTrash)
	actRestore = string(engine.ActionRestore)
)

// ManyDeleter is the optional Env upgrade that moves many rows to the
// trash as one delete, one store write per store (*wire.App: engine
// TrashMany). Why: a 500-row create batch's undo made 500 commits.
type ManyDeleter interface {
	DeleteMany(ctx context.Context, refs []engine.Ref) error
}

// Undoer is the optional Env upgrade undo writes through (*wire.App has it).
type Undoer interface {
	Restore(ctx context.Context, target string) (engine.TrashResult, error)
	Delete(ctx context.Context, ref engine.Ref) (engine.Written, error)
}

// Reverter is the optional Env upgrade an edit batch's undo needs (*wire.App
// has it): the before-images the batch log kept (R14) and the write that
// puts a row back. Without it an edit batch stays E_UNSUPPORTED.
type Reverter interface {
	BatchPriors(ctx context.Context, id ids.ID[ids.Batch]) (map[ids.AnyID]Prior, error)
	Revert(ctx context.Context, ref engine.Ref, want hlc.HLC, before row.Row) (engine.Written, error)
}

// Prior is one row an edit batch changed: the row before the batch's first
// write of it, and the hlc its last write left.
type Prior struct {
	Store  store.Source
	Before row.Row
	After  hlc.HLC
}

// UndoIn is the input of batch.undo.
type UndoIn struct {
	ID string `json:"id" arg:"0" desc:"the batch id (bat_…)"`
}

// UndoOut is the output of batch.undo.
type UndoOut struct {
	Batch string `json:"batch"`
	// Restored lists rows a delete batch's undo brought back.
	Restored []string `json:"restored"`
	// Trashed lists rows a create batch's undo moved to the trash, under
	// the new delete batch Into.
	Trashed []string `json:"trashed"`
	Into    string   `json:"into,omitempty"`
	// Reverted lists rows an edit batch's undo put back to their values
	// before the batch, under the new batch Reverts (itself undoable).
	Reverted []string `json:"reverted"`
	Reverts  string   `json:"reverts,omitempty"`
	// Skipped names rows left alone and why ("purged", "already gone").
	Skipped []Skip `json:"skipped"`
}

// Skip is one row undo left alone.
type Skip struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// undoEntry is the batch.undo operation.
func undoEntry(o ops) op.Entry {
	return op.Define(op.Spec{Name: OpUndo, Summary: "Undo a bulk action: restore a delete batch, put the rows an edit batch changed back, or move the rows a create batch added to the trash",
		Permission: op.PermWrite, Access: op.AccessWrite, Confirm: op.ConfirmRule{MayAsk: true},
		Errors:   []errs.Code{errs.InvalidInput, errs.NotFound, errs.Unsupported, errs.Stale, errs.NeedsConfirm, errs.Cancelled, errs.ParentDeleted, errs.Refused, errs.Internal},
		Examples: []op.Example{{Title: "undo a bulk delete", CLI: "lore batch undo --id bat_<id>", Want: "restored"}}}, o.undo)
}

func (o ops) undo(ctx context.Context, in UndoIn) (UndoOut, error) {
	id, err := ids.Parse[ids.Batch](strings.TrimSpace(in.ID))
	if err != nil {
		return UndoOut{}, lookup.BadID("batch undo: \""+textcut.Cut(strings.TrimSpace(in.ID), maxQuotedID, maxQuotedID)+"\" is not a batch id (bat_…)", err)
	}
	u, ok := upgrade.As[Undoer](o.env)
	if !ok {
		return UndoOut{}, errs.New(errs.Unsupported, "batch undo: this surface cannot write")
	}
	evs, err := o.env.BatchEvents(ctx)
	if err != nil {
		return UndoOut{}, err
	}
	var mine []Event
	for _, ev := range evs {
		if ev.Batch == id {
			mine = append(mine, ev)
		}
	}
	if len(mine) == 0 {
		return UndoOut{}, errs.New(errs.NotFound, "batch "+id.String()+" is not in this machine's batch log").
			WithHint("lore batch list shows the batches run on this machine")
	}
	if ctx, err = o.undoPlace(ctx, id, mine); err != nil {
		return UndoOut{}, err
	}
	var trashed, created, updated []Event
	for _, ev := range mine {
		switch ev.Action {
		case actTrash:
			trashed = append(trashed, ev)
		case actCreate:
			created = append(created, ev)
		case actRestore, actDelete:
			// a restore already undone, or a tombstone row of the cascade: nothing to revert
		case actUpdate:
			updated = append(updated, ev)
		case actPurge:
			return UndoOut{}, errs.New(errs.Unsupported, "batch undo: "+id.String()+" purged "+ev.ID.String()+
				"; purged rows never come back").
				WithHint("see what it changed: lore batch show --id " + id.String() + " --all")
		default:
			return UndoOut{}, errs.New(errs.Unsupported, "batch undo: "+id.String()+" holds a "+strconv.Quote(ev.Action)+" row ("+ev.ID.String()+"); only delete and create batches can be undone")
		}
	}
	if err = o.companyGuard(ctx, id, updated, created); err != nil {
		return UndoOut{}, err
	}
	if err = o.refuseStaleEdits(ctx, id, updated); err != nil {
		return UndoOut{}, err // a later edit refuses the undo before its question
	}
	if len(created) > 0 {
		// asked before anything is written (devco:D-1051): the CLI asks a
		// terminal on E_NEEDS_CONFIRM and runs the undo again, so a question
		// asked after the edits were put back left them written behind a
		// refusal, and the second run found its own put-backs "changed"
		if err = bulk.Ask(ctx, undoQuestion(id, updated, created)); err != nil {
			return UndoOut{}, err
		}
	}
	parts := undoParts{updated: updated, trashed: trashed, created: created}
	if parts.count() > 1 {
		// an undo of several parts (an import's adds and edits) is several
		// writes, so the whole undo runs check-only first: a row any part
		// would refuse stops it before its first row lands (devco:D-1051)
		if err = engine.CheckFirst(ctx, func(cctx context.Context) error {
			check := newUndoOut(id)
			return o.undoAll(cctx, u, id, parts, &check)
		}); err != nil {
			return UndoOut{}, err
		}
	}
	out := newUndoOut(id)
	if err = o.undoAll(ctx, u, id, parts, &out); err != nil {
		return out, err
	}
	return out, nil
}

// refuseStaleEdits is E_STALE (or E_UNSUPPORTED for an edit with no
// before-image) when an edited row of the batch changed after it, checked
// before the undo asks or writes anything (devco:D-1051); undoEdits checks
// again right before its write.
func (o ops) refuseStaleEdits(ctx context.Context, id ids.ID[ids.Batch], updated []Event) error {
	rv, ok := upgrade.As[Reverter](o.env)
	if !ok || len(updated) == 0 {
		return nil // undoEdits answers E_UNSUPPORTED
	}
	priors, err := rv.BatchPriors(ctx, id)
	if err != nil {
		return err
	}
	order, err := editOrder(id, updated, priors)
	if err != nil {
		return err
	}
	_, err = o.refuseChanged(ctx, id, order, priors)
	return err
}

// undoParts is the rows of one batch, by what undo does with them.
type undoParts struct {
	updated, trashed, created []Event
}

// count is how many separate writes the undo makes (edits, restores, trash).
func (p undoParts) count() int {
	n := 0
	for _, evs := range [][]Event{p.updated, p.trashed, p.created} {
		if len(evs) > 0 {
			n++
		}
	}
	return n
}

// newUndoOut is an empty result of undoing batch id (every list non-nil,
// so --json prints [] rather than null).
func newUndoOut(id ids.ID[ids.Batch]) UndoOut {
	return UndoOut{Batch: id.String(), Restored: []string{}, Trashed: []string{}, Reverted: []string{}, Skipped: []Skip{}}
}

// undoAll runs every part of the undo in order. An undo of one part is
// one write already. Several parts run in ONE stage (devco:D-1051): the
// edits' put-backs are staged, and the trash write of the created rows
// (or the restore of a delete batch) takes the stage's rows of its store
// into its own backend write, so each store gets one commit for the
// whole undo; whatever no direct write took is committed at the end. A
// row both created and then edited by the batch is only moved to the
// trash (putting its edit back first would be a second write of the same
// row in that commit). A failure part way never claims "nothing written":
// it names the command that finishes the undo (rows already put back or
// gone are skipped by it).
func (o ops) undoAll(ctx context.Context, u Undoer, id ids.ID[ids.Batch], p undoParts, out *UndoOut) error {
	if p.count() < 2 {
		return o.undoEach(ctx, u, id, p, out)
	}
	trashing := map[ids.AnyID]bool{}
	for _, ev := range p.created {
		trashing[ev.ID] = true
	}
	p.updated = slices.DeleteFunc(slices.Clone(p.updated), func(ev Event) bool { return trashing[ev.ID] })
	sctx := engine.Staging(ctx)
	if err := o.undoEach(sctx, u, id, p, out); err != nil {
		engine.Discard(sctx)
		*out = newUndoOut(id)
		return partlyUndone(ctx, id, err)
	}
	if _, _, err := engine.CommitEach(sctx); err != nil {
		*out = newUndoOut(id)
		return partlyUndone(ctx, id, err)
	}
	return nil
}

// undoEach runs the parts in order: edits first (an import's edited row
// may point at a row it created), then restores, then the trash.
func (o ops) undoEach(ctx context.Context, u Undoer, id ids.ID[ids.Batch], p undoParts, out *UndoOut) error {
	if len(p.updated) > 0 {
		if err := o.undoEdits(ctx, id, p.updated, out); err != nil {
			return err
		}
	}
	if len(p.trashed) > 0 {
		if err := o.undoDelete(ctx, u, id, p.trashed, out); err != nil {
			return err
		}
	}
	if len(p.created) > 0 {
		if err := o.undoCreate(ctx, u, id, p.created, out); err != nil {
			return err
		}
	}
	return nil
}

// partlyUndone is the error of a several-part undo that failed after its
// check-only pass (a race with another writer, an I/O fault). A store
// already written by a direct write of the stage keeps its rows, so the
// error never says "nothing written": it names how to see what changed
// and the command that finishes the undo.
func partlyUndone(ctx context.Context, id ids.ID[ids.Batch], err error) error {
	if engine.CheckOnly(ctx) {
		return err // the check-only pass wrote nothing
	}
	return errs.Prefix("batch undo: "+id.String()+" may be partly undone (see what changed: lore batch list; finish: lore batch undo --id "+id.String()+" --yes, which skips rows already put back or gone)", err)
}

// undoQuestion is the one question an undo that trashes created rows asks,
// before anything is written; it names the edits it puts back too.
func undoQuestion(id ids.ID[ids.Batch], updated, created []Event) string {
	edits := map[ids.AnyID]bool{}
	for _, ev := range updated {
		edits[ev.ID] = true
	}
	also := ""
	if len(edits) > 0 {
		also = " puts back the " + plural.Count(len(edits), "row") + " it edited and"
	}
	return "undoing " + id.String() + also + " moves the " + plural.Count(len(created), "row") + " it created to the trash; continue?"
}

// undoPlace puts the undo's writes where the batch wrote its rows
// (devco:D-1052): a batch whose every row went to the shared notes (run
// with --no-layer, or on a branch without a layer) is undone in the shared
// notes, also from a code branch that has a layer; a batch that wrote into
// a code branch's notes is refused on any other branch (its rows are not
// there), naming the branch to switch to. A batch logged before D-1052
// says neither and is undone where this checkout writes.
func (o ops) undoPlace(ctx context.Context, id ids.ID[ids.Batch], evs []Event) (context.Context, error) {
	shared, tg := true, o.targeter()
	for _, ev := range evs {
		if ev.Notes != NotesShared {
			shared = false
		}
		if ev.Notes != NotesLayer || tg == nil {
			continue
		}
		t, ok := tg.WriteTarget(ctx, ev.Store)
		if !ok || t.Branch == ev.Branch {
			continue
		}
		here := "the shared notes"
		if t.Branch != "" {
			here = "the " + t.Layer
		}
		return ctx, errs.New(errs.Refused, "batch undo: "+id.String()+" wrote its rows to the "+ev.Branch+" notes (a branch layer), and this checkout writes to "+here).
			WithHint("switch to that branch first: git switch " + ev.Branch + ", then run: lore batch undo --id " + id.String())
	}
	if shared {
		ctx = store.WithNoLayer(ctx)
	}
	return ctx, nil
}

// undoEdits puts every row an edit batch changed back to its image before
// the batch (R14, PASS3-A-6). It checks every row first and refuses with
// nothing written when one changed (or was deleted) after the batch
// (P3-BATCH-1: undo never overwrites a later edit); then it writes one new
// batch of the same kind, so the undo is itself undoable.
func (o ops) undoEdits(ctx context.Context, id ids.ID[ids.Batch], evs []Event, out *UndoOut) error {
	rv, ok := upgrade.As[Reverter](o.env)
	if !ok {
		return errs.New(errs.Unsupported, "batch undo: this surface cannot put edited rows back")
	}
	priors, err := rv.BatchPriors(ctx, id)
	if err != nil {
		return err
	}
	order, err := editOrder(id, evs, priors)
	if err != nil {
		return err
	}
	back, err := o.refuseChanged(ctx, id, order, priors)
	if err != nil {
		return err
	}
	todo := make([]ids.AnyID, 0, len(order))
	for _, rid := range order {
		if back[rid] {
			out.Skipped = append(out.Skipped, Skip{ID: rid.String(), Reason: reasonAlreadyBack})
			continue
		}
		todo = append(todo, rid)
	}
	if len(todo) == 0 {
		return nil // undone already (or set back by hand): nothing to write, no new batch
	}
	order = todo
	bctx, into, err := bulk.Begin(ctx, revertKind(evs[0]))
	if err != nil {
		return err
	}
	// Every put-back is staged and written as one store write per store
	// (engine.CommitEach): one commit for the whole undo, not one per row
	// (devco:D-1000). The rows are distinct, so no write reads another's.
	// Inside undoAll's stage (an undo of several parts) the put-backs join
	// it and undoAll commits them with the rest (devco:D-1051).
	if engine.InStage(ctx) {
		for _, rid := range order {
			p := priors[rid]
			if _, werr := rv.Revert(bctx, engine.Ref{Store: p.Store, Table: p.Before.Table, ID: rid}, p.After, p.Before); werr != nil {
				return errs.Prefix("batch undo: "+rid.String()+" could not be put back", werr)
			}
			out.Reverted = append(out.Reverted, rid.String())
		}
		out.Reverts = into.String()
		return nil
	}
	sctx := engine.Staging(bctx)
	for _, rid := range order {
		p := priors[rid]
		if _, werr := rv.Revert(sctx, engine.Ref{Store: p.Store, Table: p.Before.Table, ID: rid}, p.After, p.Before); werr != nil {
			engine.Discard(sctx)
			return errs.Prefix("batch undo: "+rid.String()+" could not be put back, so nothing was written", werr)
		}
	}
	if written, _, cerr := engine.CommitEach(sctx); cerr != nil {
		if len(written) == 0 {
			return errs.Prefix("batch undo: nothing was written", cerr)
		}
		return errs.Prefix("batch undo: stopped after "+plural.Count(len(written), "store")+" of the rows' stores (the rows put back are in batch "+
			into.String()+"; undo: lore batch undo --id "+into.String()+")", cerr)
	}
	for _, rid := range order {
		out.Reverted = append(out.Reverted, rid.String())
	}
	out.Reverts = into.String()
	return nil
}

// companyGuard refuses, before anything is written, an undo that would
// take a company must rule or critical/high hotfix out of what every repo
// of the org is told when the caller is no admin of the org (devco D-664:
// the role check of the one-row and bulk forms, D-637/D-659, did not cover
// undo). An edit batch's undo takes one out when putting it back lowers
// its severity or stamps archived_at again; a create batch's undo trashes
// the rows it added. A delete batch's undo restores rows: it adds, which
// every member may. Rows are read through the optional getter upgrade;
// without it there is nothing to check here.
func (o ops) companyGuard(ctx context.Context, id ids.ID[ids.Batch], updated, created []Event) error {
	g, ok := upgrade.As[getter](o.env)
	if !ok || (len(updated) == 0 && len(created) == 0) {
		return nil
	}
	var hit []profilestore.Placed
	if rv, has := upgrade.As[Reverter](o.env); has && len(updated) > 0 {
		priors, err := rv.BatchPriors(ctx, id)
		if err != nil {
			return err
		}
		seen := map[ids.AnyID]bool{}
		for _, ev := range updated { // the batch's order, so the refusal names rows stably
			p, known := priors[ev.ID]
			if !known || seen[ev.ID] {
				continue
			}
			seen[ev.ID] = true
			rid := ev.ID
			src, cur, gerr := g.Get(ctx, engine.Ref{Store: p.Store, Table: p.Before.Table, ID: rid})
			if gerr != nil || cur.Deleted {
				continue // refuseChanged names it
			}
			if profilestore.TakesOut(cur, backPatch(p.Before)) {
				hit = append(hit, profilestore.Placed{Source: src, Row: cur})
			}
		}
	}
	for _, ev := range created {
		src, cur, gerr := g.Get(ctx, engine.Ref{Store: ev.Store, Table: ev.Table, ID: ev.ID})
		if gerr == nil && !cur.Deleted {
			hit = append(hit, profilestore.Placed{Source: src, Row: cur})
		}
	}
	return profilestore.RequireAdminForRows(ctx, g, hit, "undo batch "+id.String()+", which takes out", "lore batch undo --id "+id.String(), "")
}

// backPatch is the part of a row's image before a batch that decides
// whether putting it back takes it out of the pinned part: its severity
// and archived_at.
func backPatch(before row.Row) map[string]value.Value {
	patch := map[string]value.Value{}
	for _, f := range []string{fieldSeverity, fieldArchivedAt} {
		if v, ok := before.Fields[f]; ok {
			patch[f] = v
		} else if f == fieldArchivedAt {
			patch[f] = value.Null{}
		}
	}
	return patch
}

// Fields backPatch reads (schema rules/hotfixes).
const (
	fieldSeverity   = "severity"
	fieldArchivedAt = "archived_at"
)

// editOrder is each edited row once, in the order the batch first wrote
// it. An update with no before-image (a batch written before the log kept
// them, or by a write path that keeps none) is E_UNSUPPORTED.
func editOrder(id ids.ID[ids.Batch], evs []Event, priors map[ids.AnyID]Prior) ([]ids.AnyID, error) {
	seen := map[ids.AnyID]bool{}
	var order []ids.AnyID
	for _, ev := range evs {
		if seen[ev.ID] {
			continue
		}
		seen[ev.ID] = true
		if _, ok := priors[ev.ID]; !ok {
			return nil, errs.New(errs.Unsupported, "batch undo: "+id.String()+" updated "+ev.ID.String()+
				" but the batch log kept no earlier values for it, so the edit cannot be reverted").
				WithHint("see what it changed: lore batch show --id " + id.String() + " --all")
		}
		order = append(order, ev.ID)
	}
	return order, nil
}

// reasonAlreadyBack is the Skip reason of an edited row that already holds
// its values from before the batch (the batch was undone already, or the
// values were set back by hand): putting it back would change nothing.
const reasonAlreadyBack = "already at its values before the batch"

// refuseChanged is E_STALE naming every row that changed (or was deleted)
// after the batch, before anything is written. A row whose values are the
// ones it had before the batch is not a later edit undo would overwrite: it
// is returned in back (the batch was undone already, or set back by hand),
// so a second undo says "nothing to undo" like a delete batch does.
func (o ops) refuseChanged(ctx context.Context, id ids.ID[ids.Batch], order []ids.AnyID, priors map[ids.AnyID]Prior) (map[ids.AnyID]bool, error) {
	back := map[ids.AnyID]bool{}
	g, ok := upgrade.As[getter](o.env)
	if !ok {
		return back, nil // Revert checks each row again under its Expect
	}
	var changed []string
	for _, rid := range order {
		p := priors[rid]
		_, cur, err := g.Get(ctx, engine.Ref{Store: p.Store, Table: p.Before.Table, ID: rid})
		switch {
		case errs.Has(err, errs.NotFound):
			changed = append(changed, rid.String()+" (gone)")
		case err != nil:
			return nil, err
		case cur.Deleted:
			changed = append(changed, rid.String()+" (deleted)")
		case cur.HLC.Compare(p.After) == 0:
			// untouched since the batch: undo puts it back
		case sameValues(cur, p.Before):
			back[rid] = true
		default:
			changed = append(changed, rid.String())
		}
	}
	if len(changed) == 0 {
		return back, nil
	}
	return nil, errs.New(errs.Stale, "batch undo: "+id.String()+" not undone: "+strconv.Itoa(len(changed))+" of its rows changed after the batch: "+
		strings.Join(changed, ", ")+"; nothing written (undo never overwrites a later edit)").
		WithHint("lore batch list shows later bulk edits; undo those first, or set the values back by hand")
}

// sameValues reports whether cur holds exactly the content a revert to
// before would write: its fields and metadata (engine.Revert puts back
// only those). The envelope is set aside: the write stamps, the format
// version, the origin and the reserved keys, which a revert keeps from the
// current row or stamps afresh. Why (devco:D-1051): every save stamps `_w`
// with the writer's lore version and machine, so a row last written by
// another machine or lore version and put back by this same undo never
// matched its before-image again, and a second run of the undo called its
// own put-backs "changed after the batch" (E_STALE). A row that cannot be encoded is never "the same" (the
// caller then treats it as changed: E_STALE).
func sameValues(cur, before row.Row) bool {
	before.HLC, before.UpdatedAt, before.UpdatedBy, before.SourceVersion = cur.HLC, cur.UpdatedAt, cur.UpdatedBy, cur.SourceVersion
	before.CreatedAt, before.CreatedBy, before.Origin, before.Reserved = cur.CreatedAt, cur.CreatedBy, cur.Origin, cur.Reserved
	a, aerr := row.Encode(cur)
	b, berr := row.Encode(before)
	return aerr == nil && berr == nil && bytes.Equal(a, b)
}

// getter is the read refuseChanged uses (*wire.App has it).
type getter interface {
	Get(ctx context.Context, ref engine.Ref) (store.Source, row.Row, error)
}

// revertKind is the kind of the batch an undo of edits writes: the kind
// of the batch undone, except that an import's edits are put back as an
// edit of their noun (the undo imports nothing).
func revertKind(ev Event) bulk.Kind {
	if ev.Kind != bulk.KindImport {
		return ev.Kind
	}
	switch {
	case strings.HasPrefix(ev.Op, "meta."):
		return bulk.KindMeta
	case strings.HasPrefix(ev.Op, "task."):
		return bulk.KindTask
	default:
		return bulk.KindResource
	}
}

// undoDelete restores a delete batch: the same write as `lore trash
// restore <bat_…>` (DELETION 2.8). Rows of the batch no longer in the
// trash (purged since, or restored already) are reported as skipped.
func (o ops) undoDelete(ctx context.Context, u Undoer, id ids.ID[ids.Batch], evs []Event, out *UndoOut) error {
	res, err := u.Restore(ctx, id.String())
	if err != nil && !errs.Has(err, errs.NotFound) {
		return err
	}
	back := map[ids.AnyID]bool{}
	for _, t := range res.Rows {
		back[t.Row.ID] = true
		out.Restored = append(out.Restored, t.Row.ID.String())
	}
	for _, ev := range evs {
		if !back[ev.ID] {
			out.Skipped = append(out.Skipped, Skip{ID: ev.ID.String(), Reason: "not in the trash (purged or restored since)"})
		}
	}
	return nil
}

// undoCreate moves every row a create batch added and that is still alive
// to the trash, as one new delete batch (undo asked first, --yes, before
// any part wrote): an undo of an import is a delete, and a delete is
// restorable (DQ8).
func (o ops) undoCreate(ctx context.Context, u Undoer, id ids.ID[ids.Batch], evs []Event, out *UndoOut) error {
	dctx, into, err := bulk.Begin(ctx, bulk.KindDelete)
	if err != nil {
		return err
	}
	dctx = engine.WithDeleteReason(dctx, "undo of "+id.String())
	incidental := rosterIncidental(evs)
	md, many := upgrade.As[ManyDeleter](o.env)
	g, canGet := upgrade.As[getter](o.env)
	many = many && canGet
	var refs []engine.Ref
	var listed []string
	for _, ev := range evs {
		if incidental && rosterTable(ev.Table) {
			out.Skipped = append(out.Skipped, Skip{ID: ev.ID.String(), Reason: keptReason(ev.Table)})
			continue
		}
		ref := engine.Ref{Store: ev.Store, Table: ev.Table, ID: ev.ID}
		if many {
			// one delete for every live row (devco:D-1000: one commit per
			// store, not one per row); a row gone already is named here
			_, cur, gerr := g.Get(dctx, ref)
			switch {
			case gerr == nil && cur.Deleted, errs.Has(gerr, errs.InTrash), errs.Has(gerr, errs.NotFound):
				out.Skipped = append(out.Skipped, Skip{ID: ev.ID.String(), Reason: reasonAlreadyDeleted})
			case gerr != nil:
				return gerr
			default:
				refs, listed = append(refs, ref), append(listed, ev.ID.String())
			}
			continue
		}
		_, derr := u.Delete(dctx, ref)
		switch {
		case derr == nil:
			out.Trashed = append(out.Trashed, ev.ID.String())
		case errs.Has(derr, errs.InTrash), errs.Has(derr, errs.NotFound):
			out.Skipped = append(out.Skipped, Skip{ID: ev.ID.String(), Reason: reasonAlreadyDeleted})
		default:
			return derr
		}
	}
	if len(refs) > 0 {
		if err := md.DeleteMany(engine.WithConfirmed(dctx), refs); err != nil {
			return err
		}
		out.Trashed = append(out.Trashed, listed...)
	}
	if len(out.Trashed) > 0 {
		out.Into = into.String()
	}
	return nil
}

// reasonAlreadyDeleted is the skip reason of a created row that is gone
// already (in the trash, purged).
const reasonAlreadyDeleted = "already deleted"

// reasonRosterKept is the skip reason of a roster row an undo keeps.
const reasonRosterKept = "kept: the writer's own roster row, made by the batch's first write in that store"

// reasonProjectKept is the skip reason of a folder's project row an undo
// keeps (devco:D-1052).
const reasonProjectKept = "kept: the folder's project row, made by the batch's first write in that folder"

// rosterTable reports the rows a write makes beside its own on its first
// write into a store or folder: the person's actor row, the machine row,
// and the folder's project row. Every later note of the folder points at
// that project row, so trashing it with the batch's notes left the folder
// refusing every write with E_NOT_FOUND (devco:D-1052).
func rosterTable(t row.Table) bool {
	return t == schema.TableActors || t == schema.TableMachines || t == schema.TableProjects
}

// keptReason is the skip reason of an incidental row of table t.
func keptReason(t row.Table) string {
	if t == schema.TableProjects {
		return reasonProjectKept
	}
	return reasonRosterKept
}

// rosterIncidental reports whether a create batch's roster rows rode along
// with rows of other tables (devco:D-925): the first write of `lore batch
// apply` into a store adds the writer's machine (and actor) row under the
// batch, and undoing the notes must not take the writer out of the
// roster. A batch that created only roster rows undoes them as before.
func rosterIncidental(evs []Event) bool {
	other := false
	roster := false
	for _, ev := range evs {
		if rosterTable(ev.Table) {
			roster = true
		} else {
			other = true
		}
	}
	return roster && other
}

// Text implements op.Texter.
func (o UndoOut) Text() string {
	var b strings.Builder
	if len(o.Restored) > 0 {
		b.WriteString("✓ restored " + plural.Count(len(o.Restored), "row") + " of batch " + o.Batch + "\n")
	}
	if len(o.Trashed) > 0 {
		b.WriteString("✓ moved " + plural.Count(len(o.Trashed), "row") + " batch " + o.Batch + " created to the trash (batch " + o.Into +
			"; restore: lore trash restore --id " + o.Into + ")\n")
	}
	if len(o.Reverted) > 0 {
		b.WriteString("✓ restored " + plural.Count(len(o.Reverted), "row") + " to their values before " + o.Batch +
			"; batch " + o.Reverts + " (undo: lore batch undo --id " + o.Reverts + ")\n")
	}
	if len(o.Restored) == 0 && len(o.Trashed) == 0 && len(o.Reverted) == 0 {
		b.WriteString("nothing to undo in batch " + o.Batch + "\n")
	}
	if len(o.Skipped) > 0 {
		b.WriteString("  skipped " + strconv.Itoa(len(o.Skipped)) + ":\n")
		for _, s := range o.Skipped {
			b.WriteString("    " + s.ID + " " + s.Reason + "\n")
		}
	}
	return b.String()
}
