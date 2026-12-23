package engine

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/thesatellite-ai/lore/logic/origin"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// Batch is one bulk action (XQ1): every row it writes carries its one
// bat_ id and its kind on the audit event, so `lore batch list|show` read
// batches from the batch log; a batch is never a row.
type Batch struct {
	ID   ids.ID[ids.Batch]
	Kind string
}

// IsZero reports "no batch".
func (b Batch) IsZero() bool { return b.ID.IsZero() }

// batchKey is the context key of the current batch.
type batchKey struct{}

// BatchTrailer is the commit trailer key naming the bulk action a store
// commit belongs to (XQ1, r3-batch): "Lore-Batch: bat_… <kind>".
const BatchTrailer = "Lore-Batch"

// WithBatch marks every write made with ctx as part of b (XQ1).
func WithBatch(ctx context.Context, b Batch) context.Context {
	return context.WithValue(ctx, batchKey{}, b)
}

// withBatchTrailer attaches the Lore-Batch commit trailer of ctx's batch
// (XQ1, r3-batch), so a backend that commits (a git store clone) names the
// bulk action in its commit; a backend without commits ignores it. It is
// skipped when ctx already carries a trailer naming the same bat_ id (a
// soft delete's Lore-Delete-Batch), so a commit never names it twice.
func withBatchTrailer(ctx context.Context) context.Context {
	b, ok := BatchOf(ctx)
	if !ok {
		return ctx
	}
	for _, t := range store.CommitTrailers(ctx) {
		if strings.Contains(t, b.ID.String()) {
			return ctx
		}
	}
	line := BatchTrailer + ": " + b.ID.String()
	if b.Kind != "" && !strings.ContainsAny(b.Kind, "\n\r") {
		line += " " + b.Kind
	}
	return store.WithCommitTrailers(ctx, line)
}

// BatchOf returns the batch ctx carries.
func BatchOf(ctx context.Context) (Batch, bool) {
	b, ok := ctx.Value(batchKey{}).(Batch)
	return b, ok && !b.IsZero()
}

// importKey is the context key of the current import's _o.import slot.
type importKey struct{}

// WithImport sets the _o.import slot of every row created with ctx
// (XQ9 / PROV9: an importer passes its source and the external id).
func WithImport(ctx context.Context, imp origin.Import) context.Context {
	return context.WithValue(ctx, importKey{}, imp)
}

// importOf returns the import slot ctx carries.
func importOf(ctx context.Context) (origin.Import, bool) {
	i, ok := ctx.Value(importKey{}).(origin.Import)
	return i, ok && !i.IsZero()
}

// Confirmed reports whether the running operation's caller already
// confirmed (--yes, "yes": true). XQ2: a bulk action decides only after
// counting its rows whether it must ask, so it cannot use the spec's
// up-front ConfirmRule; it answers E_NEEDS_CONFIRM itself above
// batch.preview_rows unless this is true (the CLI then prompts a terminal
// and re-runs with yes; REST passes the request's yes). Outside Run: false.
func Confirmed(ctx context.Context) bool {
	c, ok := ctx.Value(callKey{}).(call)
	return ok && c.caller.Yes
}

// WithConfirmed is ctx with the running call marked confirmed, as --yes
// would: for an operation that has already asked the person a question
// naming everything its writes do (`store folder remove --purge
// --confirm` names every row it moves to the trash), so the engine does
// not ask again per write (a cascade's group question). Outside Run it
// is ctx unchanged.
func WithConfirmed(ctx context.Context) context.Context {
	c, ok := ctx.Value(callKey{}).(call)
	if !ok {
		return ctx
	}
	c.caller.Yes = true
	return context.WithValue(ctx, callKey{}, c)
}

// Interactive reports whether the running operation's caller is a person
// at a terminal (op.Caller.Interactive): an op that reads a value from the
// terminal (resource --prompt, RES 3.3) refuses otherwise, so REST and
// pipes never wait. Outside Run: false.
func Interactive(ctx context.Context) bool {
	c, ok := ctx.Value(callKey{}).(call)
	return ok && c.caller.Interactive
}

// Staged writes (PC-RES-1, FB-RES-1): a multi-row operation that must land
// all or none (resource import) runs its ordinary Create / Update calls
// with a staging ctx. Every row is validated, scanned and policy-checked
// as usual, but put hands its backend changes to the stage instead of the
// backend, and finishW hands it the cache rows and audit events. Commit
// then writes every staged change in ONE Backend.Write (all or none by the
// store contract, the audit records in the same batch on an AuditJournal
// backend) and only then refreshes the cache and records the audit.
//
//	Staging(ctx) → Create/Update… (put: stage.addWrite; finishW: stage.addFinish)
//	Commit(ctx)  → one store? → writeChanges(all) → finishW(all rows, all events)
//	error / no Commit → nothing was written
//
// Staged rows are NOT visible to reads made with the staging ctx (List,
// Get read the backend; a check-only stage is the exception, stagedView): the caller resolves references between its own
// rows itself (the import pins ids). A stage that spans two stores is
// refused at Commit before any write, because no backend batch covers two
// stores.
type stage struct {
	mu      sync.Mutex
	engines []*Engine // every engine that staged a write here, each holding the stage in open
	closed  bool
	order   []store.Source
	bySrc   map[store.Source]*stagedStore
	// scanned: the scanner's rules were refreshed for this stage (detect)
	scanned bool
}

// stageScanned reports whether ctx's open stage already refreshed the
// scanner's rules, and marks it so: the first write of a stage refreshes.
// Outside a stage: false (every write refreshes).
func stageScanned(ctx context.Context) bool {
	s := stageOf(ctx)
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.scanned
	s.scanned = true
	return was
}

// stagedStore is what one store's part of a stage holds.
type stagedStore struct {
	// e is the engine that staged the part's first write and writes it. A
	// stage may hold the parts of several engines: each line of `lore batch
	// apply` run in a store clone opens the store it names (devco:D-1182),
	// and an engine knows (cache, audit, guard) only its own stores.
	e       *Engine
	st      Attached
	changes []store.Change
	journal []Event // put's events, for the backend's audit journal
	docs    []store.Row
	events  []Event // finishW's full events, recorded after the write
	// written is the rows the part's changes hold and created the ones whose
	// create event is staged. Per store, never per stage (devco:D-1182): one
	// file writing two folders makes the caller's actor row in each, and the
	// second folder's was dropped as a second create of the first's.
	written map[store.Key]bool
	created map[store.Key]bool
}

// stages reports whether r is the version of its row the part's changes
// hold (a dropped duplicate create is not).
func (p *stagedStore) stages(r store.Row) bool {
	for _, c := range p.changes {
		if c.Row.Key() == r.Key() {
			return c.Row.HLC == r.HLC
		}
	}
	return false
}

// stageKey is the context key of the current stage.
type stageKey struct{}

// Staging returns ctx with a new, empty stage: every engine write made
// with it is held until Commit (FB-RES-1). Nesting replaces the stage.
func Staging(ctx context.Context) context.Context {
	return context.WithValue(ctx, stageKey{}, &stage{bySrc: map[store.Source]*stagedStore{}})
}

// stageOf returns ctx's open stage, nil when there is none (or it was
// committed: Commit's own write must reach the backend).
func stageOf(ctx context.Context) *stage {
	s, ok := ctx.Value(stageKey{}).(*stage)
	if !ok || s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	return s
}

// SideRecord returns ctx for a machine bookkeeping write made while a
// caller's write runs (cmd/lore's session row, written or touched by the
// first audit event of a process): its open stage and its bulk action
// (batch) are hidden, every other value kept, so the bookkeeping row is
// neither part of the caller's store batch nor listed (and undone, or
// counted as "changed after the batch") by `lore batch show|undo`.
func SideRecord(ctx context.Context) context.Context {
	return context.WithValue(unstaged(ctx), batchKey{}, Batch{})
}

// Discard closes ctx's open stage without writing anything (a refused
// write's batch): the stage's rows are dropped and no later lookup sees
// them. No stage, or one already closed: no-op.
func Discard(ctx context.Context) {
	s, ok := ctx.Value(stageKey{}).(*stage)
	if !ok || s == nil {
		return
	}
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.untrack()
}

// untrack removes s, closed, from the open stages of every engine that
// staged a write in it.
func (s *stage) untrack() {
	s.mu.Lock()
	engines := slices.Clone(s.engines)
	s.mu.Unlock()
	for _, e := range engines {
		e.trackStage(s, false)
	}
}

// trackStage adds (on) or removes s from the engine's open stages.
func (e *Engine) trackStage(s *stage, on bool) {
	e.openMu.Lock()
	defer e.openMu.Unlock()
	if !on {
		delete(e.open, s)
		if len(e.open) == 0 {
			e.settingsMemo = nil // the stage's rows are in the store now: read settings afresh
		}
		return
	}
	if e.open == nil {
		e.open = map[*stage]bool{}
	}
	e.open[s] = true
}

// stagedActor is the actors row id a still-open stage of this engine
// writes into store name (its last staged change there), for lookups that
// carry no context (agentOwner through ActorAs). ok is false when no open
// stage holds it there.
func (e *Engine) stagedActor(name store.Source, id ids.AnyID) (store.Row, bool) {
	e.openMu.Lock()
	stages := make([]*stage, 0, len(e.open))
	for s := range e.open {
		stages = append(stages, s)
	}
	e.openMu.Unlock()
	for _, s := range stages {
		s.mu.Lock()
		if p, ok := s.bySrc[name]; ok {
			for i := len(p.changes) - 1; i >= 0; i-- {
				if r := p.changes[i].Row; r.Table == schema.TableActors && r.ID == id && !r.Deleted {
					s.mu.Unlock()
					return r, true
				}
			}
		}
		s.mu.Unlock()
	}
	return store.Row{}, false
}

// InStage reports whether ctx carries an open stage (Staging, not yet
// committed): a caller that would open its own stage joins this one.
func InStage(ctx context.Context) bool { return stageOf(ctx) != nil }

// stagedLive is the row a stage holds for (name, table, id) when its last
// staged change there is a live row (a create or an edit waiting for
// Commit), so a reference to it from a later write of the same stage
// resolves (checkRefs, holders): the wire writes the caller's actor row
// and the row that names it as one batch.
func stagedLive(ctx context.Context, name store.Source, table row.Table, id ids.AnyID) (store.Row, bool) {
	s := stageOf(ctx)
	if s == nil {
		return store.Row{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.bySrc[name]
	if !ok {
		return store.Row{}, false
	}
	for i := len(p.changes) - 1; i >= 0; i-- {
		if r := p.changes[i].Row; r.Table == table && r.ID == id {
			return r, !r.Deleted
		}
	}
	return store.Row{}, false
}

// unstaged returns ctx with its open stage hidden (every other value
// kept). A side record made in the middle of a staged batch, such as the
// secret audit of an import row, is not one of the batch's rows: whatever
// its sink writes with ctx (cmd/lore's first audit event of a process
// writes the session row to the machine store) goes straight to its own
// store, so it can neither join the caller's batch nor make it span two
// stores (E_INVALID_INPUT "one batch cannot write to two stores").
func unstaged(ctx context.Context) context.Context {
	if stageOf(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, stageKey{}, (*stage)(nil))
}

// absorbStaged takes ctx's open stage's part for store name out of the
// stage and returns it (zero when there is none). A write that cannot be
// staged and goes straight to the store (a soft delete, a restore, a hard
// delete, a purge: they may span stores) puts that part's changes and
// journal events FIRST in its own one backend batch, and its cache rows
// and audit events in its own finish, so the rows staged for it (the
// caller's actor row, wire withActorRows) land with it or not at all: a
// failed write leaves neither, and no later Commit can write the actor
// row of a delete that never happened, or fail after the delete landed.
// The taken part is gone from the stage: its Commit no longer writes it.
func absorbStaged(ctx context.Context, name store.Source) stagedStore {
	s := stageOf(ctx)
	if s == nil {
		return stagedStore{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.bySrc[name]
	if !ok {
		return stagedStore{}
	}
	delete(s.bySrc, name)
	s.order = slices.DeleteFunc(s.order, func(n store.Source) bool { return n == name })
	return *p
}

// withDirect is the batch a direct write sends: the absorbed staged part's
// changes and journal events before the write's own.
func (p stagedStore) withDirect(changes []store.Change, evs []Event) ([]store.Change, []Event) {
	if len(p.changes) == 0 {
		return changes, evs
	}
	return append(slices.Clone(p.changes), changes...), append(slices.Clone(p.journal), evs...)
}

// finishDirect is what a direct write finishes: the absorbed part's cache
// rows and audit events before the write's own.
func (p stagedStore) finishDirect(docs []store.Row, evs []Event) ([]store.Row, []Event) {
	if len(p.docs) == 0 && len(p.events) == 0 {
		return docs, evs
	}
	return append(slices.Clone(p.docs), docs...), append(slices.Clone(p.events), evs...)
}

// part returns (making it) the staged part of store st.
func (s *stage) part(e *Engine, st Attached) *stagedStore {
	if !slices.Contains(s.engines, e) {
		s.engines = append(s.engines, e)
		e.trackStage(s, true)
	}
	p, ok := s.bySrc[st.Name]
	if !ok {
		p = &stagedStore{e: e, st: st, written: map[store.Key]bool{}, created: map[store.Key]bool{}}
		s.bySrc[st.Name] = p
		s.order = append(s.order, st.Name)
	}
	return p
}

// addWrite holds one put's changes and journal events. A second create of
// a row the stage already creates in that store (an actor row two staged writes both
// ensure) is dropped: the first one stands. Any other second write of a
// staged row is ErrBatch unless the stage reads its rows back (over: a
// check-only stage, or WithStagedReads): the write was then checked
// against the staged version and replaces it. In a stage that commits,
// the replacing change keeps the first change's Expect, the store state
// the whole batch was checked against (D-1002: an import sets a status on
// a task it created in the same batch).
func (s *stage) addWrite(e *Engine, st Attached, changes []store.Change, evs []Event, over bool) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	main := changes[0].Row.Key()
	p := s.part(e, st)
	if p.written[main] && changes[0].Expect.IsZero() {
		return false, nil
	}
	changes = slices.Clone(changes) // the caller's slice keeps its own Expects
	for i, c := range changes {
		k := c.Row.Key()
		if p.written[k] {
			if !over {
				return false, errs.Wrap(errs.InvalidInput, "staged batch writes "+k.ID.String()+" twice", store.ErrBatch)
			}
			// devco:D-932: a check-only stage is never committed, so a
			// later write of a row it holds (an add, then its checklist)
			// replaces the staged copy the later reads see (stagedView)
			for _, x := range p.changes {
				if x.Row.Key() == k {
					changes[i].Expect = x.Expect // D-1002: the store as the batch found it
				}
			}
			p.changes = slices.DeleteFunc(p.changes, func(x store.Change) bool { return x.Row.Key() == k })
		}
		p.written[k] = true
	}
	p.changes = append(p.changes, changes...)
	p.journal = append(p.journal, evs...)
	return true, nil
}

// addFinish holds one write's cache rows and audit events. Rows of a
// dropped duplicate create (addWrite) are skipped, so the cache and the
// audit see each row once.
func (s *stage) addFinish(e *Engine, source store.Source, rows []store.Row, evs []Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := e.stores[source]
	if !ok {
		st = Attached{Name: source}
	}
	p := s.part(e, st)
	have := map[store.Key]bool{}
	for _, d := range p.docs {
		have[d.Key()] = true
	}
	for _, r := range rows {
		if !have[r.Key()] {
			p.docs = append(p.docs, r)
			have[r.Key()] = true
			continue
		}
		if p.stages(r) {
			// a later write replaced the row (addWrite, over): the cache
			// gets the version Commit writes, not the first
			for i := range p.docs {
				if p.docs[i].Key() == r.Key() {
					p.docs[i] = r
				}
			}
		}
	}
	for _, ev := range evs {
		k := store.Key{Table: ev.Table, ID: ev.ID}
		if ev.Action == ActionCreate && p.created[k] {
			continue // the dropped duplicate create's event
		}
		if ev.Action == ActionCreate {
			p.created[k] = true
		}
		p.events = append(p.events, ev)
	}
}

// Commit writes everything staged on ctx as one backend batch, then
// refreshes the cache and records the audit (FB-RES-1). Nothing staged:
// no-op. A stage naming two stores is E_INVALID_INPUT with nothing
// written. A failed write leaves the store as it was (Backend.Write is
// all or none). The stage is closed either way: a second Commit is a
// no-op, and a write made with ctx afterwards goes straight to the store.
func Commit(ctx context.Context) ([]Warning, error) {
	s, ok := ctx.Value(stageKey{}).(*stage)
	if !ok || s == nil {
		return nil, nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, nil
	}
	s.closed = true
	order := slices.Clone(s.order)
	s.mu.Unlock()
	defer s.untrack() // committed rows are read from the backend from now on
	var touched []store.Source
	for _, name := range order {
		if len(s.bySrc[name].changes) > 0 {
			touched = append(touched, name)
		}
	}
	if len(touched) > 1 {
		names := make([]string, len(touched))
		for i, n := range touched {
			names[i] = string(n)
		}
		return nil, errs.New(errs.InvalidInput, "one batch cannot write to two stores ("+strings.Join(names, ", ")+"); nothing written").
			WithHint("write each store's rows as its own batch")
	}
	if len(touched) == 0 {
		return nil, nil
	}
	p := s.bySrc[touched[0]]
	if err := p.e.writeChanges(ctx, p.st, p.changes, p.journal); err != nil {
		return nil, err
	}
	return p.e.finishW(ctx, p.st.Name, p.docs, p.events...)
}

// createIDKey is the context key of a pinned create id.
type createIDKey struct{}

// WithCreateID makes the next Create of a row of id's table made with ctx
// use id instead of a fresh one (FB-RES-1: an import pins each new row's
// id first, so refs between the rows of the file resolve before any of
// them is written). It is CreateWithID through the ordinary Create path,
// so every guard a surface wraps around Create still runs. Creates of
// other tables made with ctx (an actor row the write ensures) are not
// affected; the row must not exist yet (E_STALE), as with CreateWithID.
func WithCreateID(ctx context.Context, id ids.AnyID) context.Context {
	return context.WithValue(ctx, createIDKey{}, id)
}

// createIDOf is ctx's pinned create id when its prefix is p.
func createIDOf(ctx context.Context, p ids.Prefix) (ids.AnyID, bool) {
	id, ok := ctx.Value(createIDKey{}).(ids.AnyID)
	if !ok || id.IsZero() || id.Prefix() != p {
		return ids.AnyID{}, false
	}
	return id, true
}

// Unstaged is unstaged for the wire: a write lore makes for the caller in
// another store than the open stage's (devco D-486: an agent's actor row
// written once into the roster folder of a store clone while the task
// edit it rides with is staged for a product folder) goes straight to its
// own store instead of making the batch span two stores.
func Unstaged(ctx context.Context) context.Context { return unstaged(ctx) }
