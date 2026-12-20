package engine

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/logic/auditfill"
	"github.com/thesatellite-ai/lore/logic/merge"
	"github.com/thesatellite-ai/lore/logic/scan"
	"github.com/thesatellite-ai/lore/logic/validate"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// Ref names one row. Store "" searches every attached store (an id found in
// two is E_AMBIGUOUS_ID, spec 7.4); Table "" takes the table from the id's
// prefix.
type Ref struct {
	Store store.Source
	Table row.Table
	ID    ids.AnyID
}

// Create validates fields against table's definition, checks references,
// scans text, stamps a new id, HLC, audit fields and _o, and writes the row
// to target ("" = the call's target, else the default). The returned row is
// exactly what the backend stored.
func (e *Engine) Create(ctx context.Context, target store.Source, table row.Table, fields map[string]value.Value) (Written, error) {
	return e.create(ctx, target, table, ids.AnyID{}, fields)
}

// CreateWithID is Create with an id the caller pins (a natural id it
// derived itself, e.g. the actor row of an identity). The id's prefix must
// be the table's (E_INVALID_ID otherwise), and a row with that id must not
// exist in target yet (E_STALE: the write expects no row), so it never
// overwrites.
func (e *Engine) CreateWithID(ctx context.Context, target store.Source, table row.Table, id ids.AnyID, fields map[string]value.Value) (Written, error) {
	if id.IsZero() {
		return Written{}, errs.New(errs.InvalidID, "CreateWithID needs an id")
	}
	return e.create(ctx, target, table, id, fields)
}

// create is Create's path; pin, when set, is the id to use.
func (e *Engine) create(ctx context.Context, target store.Source, table row.Table, pin ids.AnyID, fields map[string]value.Value) (Written, error) {
	cl := e.callOf(ctx)
	if target == "" {
		target = cl.target
	}
	def, err := e.tableDef(table)
	if err != nil {
		return Written{}, err
	}
	if target, err = e.routeTable(target, def); err != nil { // P3-LOCAL-1
		return Written{}, err
	}
	st, err := e.writable(ctx, target)
	if err != nil {
		return Written{}, err
	}
	typed, err := validate.Fields(def, fields, validate.Whole)
	if err != nil {
		return Written{}, err
	}
	dropNulls(typed)
	if typed, err = e.placeFolderProject(ctx, target, def, typed); err != nil { // D-718
		return Written{}, err
	}
	names := slices.Sorted(maps.Keys(typed))
	if err = refuseMarkers(typed, names); err != nil {
		return Written{}, err
	}
	if err = e.checkRefs(ctx, target, def, typed, names); err != nil {
		return Written{}, err
	}
	e.fillCreator(ctx, target, def, typed, e.actorOf(cl))
	if pin.IsZero() { // FB-RES-1: an id pinned on ctx (WithCreateID)
		if p, ok := createIDOf(ctx, def.Prefix); ok {
			pin = p
		}
	}
	if !pin.IsZero() && pin.Prefix() != def.Prefix {
		return Written{}, errs.New(errs.InvalidID, ""+pin.String()+" is not an id of "+string(table))
	}
	keyFields, keyParts, natural := naturalKey(def, typed)
	var id ids.AnyID
	switch {
	case !pin.IsZero():
		id, natural = pin, false
	case natural:
		id, err = NaturalID(def.Prefix, naturalParts(st, def, keyParts)...)
	default:
		id, err = e.ids.NewID(def.Prefix)
	}
	if err != nil {
		return Written{}, err
	}
	// the fields' findings are answered together with the metadata's
	// (one count, one question; P3-METASEC-2): detect now, resolve in the
	// metadata step, or below when that step scanned nothing
	sc, err := e.detect(ctx, cl, target, id, typed, names)
	if err != nil {
		return Written{}, err
	}
	// metadata riding on this create (engine/meta.go; R13)
	// (createMeta also applies the 3.19 defaults and required keys)
	var rmeta map[ids.ID[ids.MetaKey]]value.JSON
	mw, hasMeta := metaFor(ctx, table, ids.AnyID{})
	var mwarn []Warning
	if rmeta, mwarn, err = e.createMetaScreened(ctx, cl, target, def, id, mw, hasMeta, &sc); err != nil {
		return Written{}, err
	}
	sc.warnings = append(sc.warnings, mwarn...)
	if !sc.resolved {
		if err = e.resolve(ctx, cl, target, id, &sc, nil); err != nil {
			return Written{}, err
		}
	}
	if err = enforceRow(sc.pol, def, sc.fields); err != nil {
		return Written{}, err
	}
	origin, err := e.originOf(ctx, cl.op, st)
	if err != nil {
		return Written{}, err
	}
	if noOriginCopy(table, st) {
		origin = value.JSON{}
	}
	actor := e.actorOf(cl)
	stamp := e.clock.Now()
	r := row.Row{
		Table: table, ID: id, HLC: stamp, Origin: origin, Fields: sc.fields, Meta: rmeta,
		CreatedAt: stamp.Wall, CreatedBy: actor, UpdatedAt: stamp.Wall, UpdatedBy: actor,
	}
	allows, err := e.allowRows(cl, sc.accepted, id, actor, stamp)
	if err != nil {
		return Written{}, err
	}
	got, err := e.put(ctx, st, r, hlc.HLC{}, allows...)
	if natural && (errors.Is(err, store.ErrStale) || errs.Has(err, errs.Purged)) {
		taken := err // why the id is taken (kept: allowRows below reuses err)
		// the re-created row gets a fresh id: its allow entries follow it
		if allows, err = e.allowRows(cl, sc.accepted, ids.AnyID{}, actor, stamp); err != nil {
			return Written{}, err
		}
		got, err = e.recreateNatural(ctx, st, def, keyFields, r, taken, allows)
		id = got.row.ID
	}
	if err != nil {
		return Written{}, err
	}
	ev := Event{Op: cl.op, Action: ActionCreate, Store: target, Table: table, ID: id, HLC: got.row.HLC, Actor: actor,
		SecretsAccepted: sc.accepted, SecretsRedacted: sc.redacted}
	aw, err := e.finishW(ctx, target, got.docs(), append(got.allowEvents(cl.op, target), ev)...)
	return Written{Row: got.row, Warnings: append(sc.warnings, aw...)}, err
}

// recreateNatural handles a natural-id create whose id is taken (stale is
// the put's ErrStale; natural-id re-create, L89 + L93). Tombstones are
// kept forever (DQ4), so a deleted tag, commit link, var, policy or kind
// could otherwise never be added again: when the row at the natural id is
// a tombstone and no LIVE row of the table in that store holds the same
// key (an earlier re-create got a random id), the row is written under a fresh random id instead. A live
// row with the key stays "already exists". Two machines re-creating the
// same key offline get two rows (spec-deltas; a merge by key is later
// work).
func (e *Engine) recreateNatural(ctx context.Context, st Attached, def schema.TableDef, keyFields []string, r row.Row, stale error, allows []row.Row) (stored, error) {
	exists := func(id ids.AnyID) error {
		return errs.Wrap(errs.NameTaken, takenKeyMessage(def, keyFields, r.Fields, id), stale).
			WithHint("use the existing row " + id.String() + ", or pick another " + takenKeyNames(keyFields))
	}
	_, cur, err := e.locate(ctx, Ref{Store: st.Name, Table: def.Name, ID: r.ID})
	switch {
	case errs.Has(err, errs.NotFound) && errs.Has(stale, errs.Purged):
		// purged and its tombstone file gone: the id is still taken for good
	case err != nil:
		return stored{}, err
	case !cur.Deleted && sameKey(cur.Fields, r.Fields, keyFields):
		return stored{}, exists(r.ID)
	}
	// A live row at the natural id whose key fields were edited since
	// (`lore scope move` relabels a scope: ids never follow a label)
	// does not hold this key any more: like a tombstone, the new row
	// takes a fresh random id unless another live row holds the key.
	live, err := e.List(ctx, st.Name, def.Name)
	if err != nil {
		return stored{}, err
	}
	for _, l := range live {
		if sameKey(l.Fields, r.Fields, keyFields) {
			return stored{}, exists(l.ID)
		}
	}
	if r.ID, err = e.ids.NewID(def.Prefix); err != nil {
		return stored{}, err
	}
	if allows, err = pointAllows(allows, r.ID); err != nil {
		return stored{}, err
	}
	return e.put(ctx, st, r, hlc.HLC{}, allows...)
}

// sameKey reports whether a and b hold equal values in every key field.
// takenKeyMessage words the refusal of a write onto a natural key a live
// row already holds (INTEG-QUESTIONS-1: E_NAME_TAKEN, exit 23, as
// docs/reference/errors.md promises): the table in words, each key field
// a person typed with its value, and the live row's id. Reference fields
// (project_id, store_id …) are left out of the wording because they are
// the place, not the name; when every key field is a reference they are
// named anyway so the message never says nothing.
func takenKeyMessage(def schema.TableDef, keyFields []string, fields map[string]value.Value, holder ids.AnyID) string {
	shown := userKeyFields(keyFields)
	parts := make([]string, 0, len(shown))
	for _, f := range shown {
		parts = append(parts, f+" "+strconv.Quote(fields[f].String()))
	}
	return strings.ReplaceAll(string(def.Name), "_", " ") + ": " + strings.Join(parts, ", ") + " already exists (" + holder.String() + ")"
}

// takenKeyNames is the key fields of takenKeyMessage joined for a hint.
func takenKeyNames(keyFields []string) string {
	return strings.Join(userKeyFields(keyFields), ", ")
}

// userKeyFields drops the reference fields (names ending in "_id") from a
// natural key, keeping them only when nothing else is left.
func userKeyFields(keyFields []string) []string {
	out := make([]string, 0, len(keyFields))
	for _, f := range keyFields {
		if !strings.HasSuffix(f, "_id") {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return keyFields
	}
	return out
}

func sameKey(a, b map[string]value.Value, keyFields []string) bool {
	for _, f := range keyFields {
		x, okx := a[f]
		y, oky := b[f]
		if !okx || !oky || x.String() != y.String() {
			return false
		}
	}
	return true
}

// Update applies patch to a live row: a value sets a field, value.Null
// clears an optional one. The whole result is validated, changed refs are
// checked, changed text is scanned, and the row is written with Expect set
// to the HLC read. A concurrent write in between (ErrStale) is merged field
// by field and retried once (spec 5.3); a text clash, a second race or a
// concurrent delete is E_STALE, so no edit is ever lost silently.
func (e *Engine) Update(ctx context.Context, ref Ref, patch map[string]value.Value) (Written, error) {
	src, cur, err := e.locate(ctx, ref)
	if err != nil {
		return Written{}, err
	}
	// a field saved from a masked read keeps the stored value under each
	// mask (devco:D-717, maskedit.go): the mask is never stored over it
	patch, kept, err := e.keepMaskedSpans(ctx, src, cur, patch)
	if err != nil {
		return Written{}, err
	}
	return e.updateFrom(withKeptSpans(ctx, kept), src, cur, patch)
}

// updateFrom is Update of the row cur of store src: Update reads cur
// from the cache, the pick-up of a hand edit (handedit.go) passes the row
// as the last commit holds it.
func (e *Engine) updateFrom(ctx context.Context, src store.Source, cur row.Row, patch map[string]value.Value) (Written, error) {
	cl := e.callOf(ctx)
	st, err := e.writable(ctx, src)
	if err != nil {
		return Written{}, err
	}
	if cur.Deleted {
		return Written{}, deletedErr(ctx, st, cur, "is deleted")
	}
	def, err := e.tableDef(cur.Table)
	if err != nil {
		return Written{}, err
	}
	typedPatch, err := validate.Fields(def, patch, validate.Patch)
	if err != nil {
		return Written{}, err
	}
	names := slices.Sorted(maps.Keys(typedPatch))
	if err = refuseMarkers(typedPatch, names); err != nil {
		return Written{}, err
	}
	next := retype(def, cur.Fields)
	maps.Copy(next, typedPatch)
	dropNulls(next)
	next, overruled := setAsideOverruled(next) // a merge's note, not a table field (overruled.go)
	whole, err := validate.Fields(def, next, validate.Whole)
	if err != nil {
		return Written{}, err
	}
	if err = e.checkRefs(ctx, src, def, whole, names); err != nil {
		return Written{}, err
	}
	if err = e.refuseTakenKeyOnEdit(ctx, src, def, cur, whole); err != nil {
		return Written{}, err
	}
	// fields and metadata answered together (P3-METASEC-2, as Create)
	sc, err := e.detect(ctx, cl, src, cur.ID, whole, names)
	if err != nil {
		return Written{}, err
	}
	actor := e.actorOf(cl)
	// base is the stored row with its metadata labels refreshed from the
	// registry (METADATA 3.8/3.12, meta_refresh.go): the write lands them,
	// a key answers to its new name, and the no-op check below compares
	// against base, so a refresh alone never makes a write.
	base := cur
	if base.Meta, err = e.refreshMetaLabels(ctx, cur.Meta); err != nil {
		return Written{}, err
	}
	ours := base
	// metadata riding on this update (engine/meta.go; R13)
	if mw, ok := metaFor(ctx, cur.Table, cur.ID); ok {
		var mwarn []Warning
		if ours.Meta, mwarn, err = e.applyMetaScreened(ctx, cl, src, def, cur.ID, base.Meta, mw, &sc); err != nil {
			return Written{}, err
		}
		sc.warnings = append(sc.warnings, mwarn...)
	}
	if !sc.resolved {
		if err = e.resolve(ctx, cl, src, cur.ID, &sc, nil); err != nil {
			return Written{}, err
		}
	}
	if err = enforceRow(sc.pol, def, sc.fields); err != nil {
		return Written{}, err
	}
	ours.Fields = putBackOverruled(sc.fields, overruled)
	if unchangedUpdate(ctx, def, base, ours, sc) {
		// the same write twice is a no-op (LORE_TEAM_SPEC F2 step 3): no
		// new HLC, no updated_at, so the store sees no change and a live
		// ref makes no commit and no push
		return Written{Row: cur, Warnings: sc.warnings}, nil
	}
	ours.HLC = e.clock.Now(cur.HLC)
	ours.UpdatedAt, ours.UpdatedBy = ours.HLC.Wall, actor
	if ours.CreatedBy.IsZero() {
		// a row written before 0.1.18 has no creator: the edit writes the
		// one `lore migrate run` would (auditfill.Defaults, never the
		// editor), so the new version is whole and migrate has nothing
		// left to fill on it (an actor copy refreshed by the source of
		// truth is the common case).
		filled, _ := auditfill.Defaults(cur)
		ours.CreatedBy = filled.CreatedBy
	}

	allows, err := e.allowRows(cl, sc.accepted, cur.ID, actor, ours.HLC)
	if err != nil {
		return Written{}, err
	}
	got, merged, err := e.putMerging(ctx, st, def, cur, ours, allows)
	if err != nil {
		return Written{}, err
	}
	ev := Event{Op: cl.op, Action: ActionUpdate, Store: src, Table: cur.Table, ID: cur.ID, HLC: got.row.HLC, Actor: actor,
		Merged: merged, SecretsAccepted: sc.accepted, SecretsRedacted: sc.redacted}
	aw, err := e.finishW(ctx, src, got.docs(), append(got.allowEvents(cl.op, src), ev)...)
	return Written{Row: got.row, Warnings: append(sc.warnings, aw...)}, err
}

// unchangedUpdate reports an Update that changes nothing: every field and
// every metadata value equals the stored row's, no secret finding was
// accepted or redacted, and no explicit --live moves the row (an edit with
// --live and no field change still moves a branch row into live, F1).
func unchangedUpdate(ctx context.Context, def schema.TableDef, cur, ours row.Row, sc screened) bool {
	if len(sc.accepted) > 0 || len(sc.redacted) > 0 {
		return false
	}
	if store.LiveChoiceFrom(ctx).For(cur.Table) != store.LiveDefault {
		return false
	}
	was := retype(def, cur.Fields)
	if len(was) != len(ours.Fields) || len(cur.Meta) != len(ours.Meta) {
		return false
	}
	for k, v := range ours.Fields {
		if !value.Equal(was[k], v) {
			return false
		}
	}
	for k, v := range ours.Meta {
		old, ok := cur.Meta[k]
		if !ok || !value.Equal(old, v) {
			return false
		}
	}
	return true
}

// retype returns a copy of a stored row's fields with every field the
// definition declares re-decoded as its declared kind. A row read back
// from a store carries inferred values (value.Infer: a JSON string is
// Text), so a json column holding a string, or a dns/url/date column,
// would fail the whole-row check of an Update that does not patch it. A
// field that does not parse as its kind is kept as read: validation then
// reports it, as before. Fields the definition does not declare are kept.
// An empty-string ref (v0.1.17's "no ref", emptyref.go) becomes null.
func retype(def schema.TableDef, fields map[string]value.Value) map[string]value.Value {
	out := make(map[string]value.Value, len(fields))
	for name, v := range fields {
		out[name] = v
		f, ok := def.Field(name)
		if ok && emptyRef(f, v) {
			out[name] = value.Null{} // v0.1.17's "" for "no ref" (emptyref.go)
			continue
		}
		if !ok || v.Kind() == f.Kind || v.Kind() == value.KindNull {
			continue
		}
		raw, err := v.MarshalJSON()
		if err != nil {
			continue
		}
		var typed value.Value
		if f.Kind == value.KindList && f.Elem != "" {
			typed, err = value.ParseList(f.Elem, raw)
		} else {
			typed, err = value.Parse(f.Kind, raw)
		}
		if err == nil {
			out[name] = typed
		}
	}
	return out
}

// putMerging writes ours over base; on ErrStale it re-reads, merges
// (logic/merge) and retries once. merged reports the retry.
func (e *Engine) putMerging(ctx context.Context, st Attached, def schema.TableDef, base, ours row.Row, allows []row.Row) (stored, bool, error) {
	got, err := e.put(ctx, st, ours, base.HLC, allows...)
	if !errors.Is(err, store.ErrStale) {
		return got, false, err
	}
	latest, err := st.Backend.Get(ctx, base.Table, base.ID)
	if err != nil {
		return stored{}, false, err
	}
	theirs, err := latest.Decode()
	if err != nil {
		return stored{}, false, err
	}
	// Rows read back carry inferred kinds (a JSON array reads as a list):
	// retype base and theirs as Update retypes cur, or the merged row fails
	// the whole-row check on every json field (found by PC-LEAK-1's merge
	// matrix: a merged task update with time_entries was E_RESOURCE_INVALID).
	base.Fields, theirs.Fields = retype(def, base.Fields), retype(def, theirs.Fields)
	res, err := merge.Rows(merge.PolicyFor(def), base, ours, theirs)
	if err != nil {
		return stored{}, false, err
	}
	if res.Row.Deleted {
		return stored{}, false, errs.New(errs.Stale, ""+base.ID.String()+" was deleted while you edited it; your edit was not applied").
			WithHint("restore it from the trash first if the edit should stand")
	}
	if !res.Clean() {
		return stored{}, false, e.staleErr(ctx, base.ID, res.Conflicts, def)
	}
	m := res.Row
	rest, overruled := setAsideOverruled(m.Fields) // a merge's note, not a table field (overruled.go)
	whole, err := validate.Fields(def, rest, validate.Whole)
	if err != nil {
		return stored{}, false, err
	}
	m.Fields = putBackOverruled(whole, overruled)
	m.HLC = e.clock.Now(theirs.HLC, ours.HLC)
	m.UpdatedAt, m.UpdatedBy = m.HLC.Wall, ours.UpdatedBy
	got, err = e.put(ctx, st, m, theirs.HLC, allows...)
	if errors.Is(err, store.ErrStale) {
		return stored{}, false, errs.Wrap(errs.Stale, ""+base.ID.String()+" kept changing while it was merged", err).
			WithHint("rerun the command")
	}
	return got, err == nil, err
}

// Conflict is the detail of an E_STALE text clash: both values of every
// clashing field, reachable with errors.As so a surface can print them.
// Sensitive fields carry no values (only the name).
type Conflict struct {
	ID     ids.AnyID
	Fields []merge.FieldConflict
}

// Error names the clashing fields, never their values.
func (c *Conflict) Error() string {
	names := make([]string, len(c.Fields))
	for i, f := range c.Fields {
		names[i] = f.Field
	}
	return "both sides changed " + strings.Join(names, ", ")
}

// staleErr builds the E_STALE error of a text clash. The message carries
// both values of every clashing field (newer side first) so a person can
// pick one; a sensitive field, a resource's entry fields and a sensitive
// metadata entry show no values (staleHidden), and a value the scanner
// flags is masked (scan.Mask), so the error never leaks a secret.
func (e *Engine) staleErr(ctx context.Context, id ids.AnyID, fs []merge.FieldConflict, def schema.TableDef) error {
	c := &Conflict{ID: id}
	parts := make([]string, 0, len(fs))
	for _, f := range fs {
		if e.staleHidden(ctx, f, def) {
			f.Newer, f.Older = nil, nil
			parts = append(parts, f.Field+" (sensitive: values not shown)")
		} else {
			parts = append(parts, f.Field+": newer "+e.shown(f.Field, f.Newer)+", older "+e.shown(f.Field, f.Older))
		}
		c.Fields = append(c.Fields, f)
	}
	return errs.Wrap(errs.Stale, ""+id.String()+" changed while you edited it; "+strings.Join(parts, "; "), c).
		WithHint("both values are above: rerun the edit with the one to keep (or a merge of both)")
}

// staleShownMax bounds how many characters of one value an E_STALE message
// repeats.
const staleShownMax = 200

// shown renders one clashing value for an error: quoted, cut at
// staleShownMax, masked when the scanner flags it, "(none)" when absent.
func (e *Engine) shown(field string, v value.Value) string {
	if v == nil || v.Kind() == value.KindNull {
		return "(none)"
	}
	s := v.String()
	if found, _ := e.scanText(field, s); len(found) > 0 {
		return strconv.Quote(scan.Mask(s))
	}
	if r := []rune(s); len(r) > staleShownMax {
		s = string(r[:staleShownMax]) + "…"
	}
	return strconv.Quote(s)
}

// Delete moves a live row into the trash (DQ8, DELETION 3.1; softDelete in
// trash.go): restrict refuses while live rows point at it
// (E_HAS_DEPENDENTS), cascade dependents join its batch, referrers stay as
// they are (D8). A row already in the trash answers E_IN_TRASH. remove
// below is the tombstone write purge runs: every relation's on-delete rule
// applies there (DOCS O2), and tombstones are kept forever (DQ4).
func (e *Engine) Delete(ctx context.Context, ref Ref) (Written, error) {
	src, cur, err := e.locate(ctx, ref)
	if err != nil {
		return Written{}, err
	}
	if err = refuseActorDelete(cur); err != nil {
		return Written{}, err
	}
	st, err := e.writable(ctx, src)
	if err != nil {
		return Written{}, err
	}
	if cur.Deleted {
		return Written{}, deletedErr(ctx, st, cur, "is already deleted") // E_IN_TRASH for a trashed row
	}
	return e.softDelete(ctx, src, cur) // DQ8: every delete is soft, into the trash (DELETION 3.1)
}

// remove is Delete's write for the live row cur of store src. With purge
// every store the plan tombstones in must be a Purger, and each tombstoned
// id is also added to that folder's _purged.json in the same batch.
func (e *Engine) remove(ctx context.Context, src store.Source, cur row.Row, purge bool) (Written, error) {
	plan, err := e.planDelete(ctx, src, cur, purge)
	if err != nil {
		return Written{}, err
	}
	return e.writeRemove(ctx, []ids.AnyID{cur.ID}, plan, purge)
}

// removeMany is remove for several live rows as ONE write per store (a
// trash purge of many rows, owner report 2026-11-12: a plan over every
// store and a commit per row). The plans share one read of the stores
// (depindex.go) and are merged: a row two plans reach is written once (a
// tombstone wins over a cleared field). Roots are not reported in Also.
func (e *Engine) removeMany(ctx context.Context, items []trashItem, purge bool) (Written, error) {
	// The plans share one read of each store (bug hunt G-8: a purge's
	// purgedWith read every store again per row); the write below drops
	// the snapshot of each backend it writes (readsnap.go).
	ctx = EnsureReadSnapshot(withDepIndex(ctx))
	merged := deletePlan{byStore: map[store.Source][]step{}}
	at := map[ids.AnyID][2]int{} // row id → index of its step: store order slot, position
	storeSlot := map[store.Source]int{}
	var slots []store.Source
	for _, it := range items {
		plan, err := e.planDelete(ctx, it.src, it.row, purge)
		if err != nil {
			return Written{}, err
		}
		for name, steps := range plan.byStore {
			if _, ok := storeSlot[name]; !ok {
				storeSlot[name] = len(slots)
				slots = append(slots, name)
			}
			for _, st := range steps {
				if pos, seen := at[st.row.ID]; seen {
					if st.clear == "" { // a tombstone wins over a cleared field
						merged.byStore[slots[pos[0]]][pos[1]] = st
					}
					continue
				}
				at[st.row.ID] = [2]int{storeSlot[name], len(merged.byStore[name])}
				merged.byStore[name] = append(merged.byStore[name], st)
			}
		}
	}
	roots := make([]ids.AnyID, 0, len(items))
	for _, it := range items {
		roots = append(roots, it.row.ID)
	}
	return e.writeRemove(ctx, roots, merged, purge)
}

// writeRemove writes a delete plan: one backend write per store. The
// first root's row is w.Row; every row that is no root is in Also and
// records the first root as the delete it cascaded from.
func (e *Engine) writeRemove(ctx context.Context, roots []ids.AnyID, plan deletePlan, purge bool) (Written, error) {
	cl := e.callOf(ctx)
	root := roots[0]
	isRoot := make(map[ids.AnyID]bool, len(roots))
	for _, r := range roots {
		isRoot[r] = true
	}
	for name := range plan.byStore {
		st, err := e.writable(ctx, name) // check every store before writing any
		if err != nil {
			return Written{}, err
		}
		if _, ok := st.Backend.(Purger); purge && !ok {
			return Written{}, errs.New(errs.Unsupported, "store "+string(name)+" cannot record purged ids")
		}
	}
	actor := e.actorOf(cl)
	var w Written
	for _, name := range e.allStores() { // P3-LOCAL-1: a plan may tombstone machine-local rows
		steps := plan.byStore[name]
		if len(steps) == 0 {
			continue
		}
		st, err := e.writable(ctx, name)
		if err != nil {
			return Written{}, err
		}
		if err = e.gate(ctx, st, stepRows(steps)...); err != nil {
			return Written{}, err // FORMAT_EVOLUTION rule 2
		}
		changes := make([]store.Change, 0, len(steps))
		rows := make([]store.Row, 0, len(steps))
		events := make([]Event, 0, len(steps))
		var purged []ids.AnyID
		for _, s := range steps {
			next, action := e.applyStep(s, actor)
			if purge && next.Deleted {
				purged = append(purged, next.ID)
				action = ActionPurge
			}
			if err = e.refuseNeverClient(st, next.Table); err != nil {
				return Written{}, err // TS-3
			}
			next = e.forStore(st, next)
			if next, err = e.stampWrite(st, next); err != nil { // a set_null clear changes content: _w (OQ7)
				return Written{}, err
			}
			sr, ferr := store.FromRow(next)
			if ferr != nil {
				return Written{}, ferr
			}
			changes = append(changes, store.Change{Row: sr, Expect: s.row.HLC})
			rows = append(rows, sr)
			ev := Event{Op: cl.op, Action: action, Store: name, Table: next.Table, ID: next.ID, HLC: next.HLC, Actor: actor}
			switch {
			case next.ID == root:
				w.Row = next
			case isRoot[next.ID]:
			default:
				ev.Cascade = root
				w.Also = append(w.Also, Changed{Store: name, Row: next})
			}
			events = append(events, ev)
		}
		var werr error
		pre := absorbStaged(ctx, name)
		bc, bev := pre.withDirect(changes, events)
		if p, ok := st.Backend.(Purger); purge && ok && len(purged) > 0 {
			werr = e.writePurge(ctx, st, p, bc, purged, bev) // later 542: audit in the purge's batch
		} else {
			werr = e.writeChanges(ctx, st, bc, bev) // CLEANUP Qs: audit in the same batch
		}
		if werr != nil {
			if errors.Is(werr, store.ErrStale) {
				return Written{}, errs.Wrap(errs.Stale, "a row changed while "+root.String()+" was deleted", werr).WithHint("rerun the command")
			}
			return Written{}, werr
		}
		fd, fev := pre.finishDirect(rows, events)
		aw, err := e.finishW(unstaged(ctx), name, fd, fev...) // written directly (with the stage's part for this store, absorbStaged): the cache and audit follow now
		w.Warnings = append(w.Warnings, aw...)
		if err != nil {
			return w, err
		}
	}
	return w, nil
}

// step is one row change of a delete: a tombstone, or a cleared field.
type step struct {
	row   row.Row
	clear string // set_null: the field to clear; "" = tombstone
	// drop: with clear, remove only this id from the list field clear
	// (a many-to-many link to the deleted row); zero clears the field.
	drop ids.AnyID
}

// deletePlan groups a delete's steps by store.
type deletePlan struct {
	byStore map[store.Source][]step
}

// planDelete walks the relations from the deleted row (cascades
// recursively, each row once) and refuses on the first restrict. With
// purge, every comment and link on a row of the plan (live or in the
// trash) joins it as a cascade (INTEG-TRASH-6, purge_with.go): a purged
// row leaves no orphan comments or links.
func (e *Engine) planDelete(ctx context.Context, src store.Source, root row.Row, purge bool) (deletePlan, error) {
	p := deletePlan{byStore: map[store.Source][]step{}}
	type item struct {
		src store.Source
		row row.Row
	}
	seen := map[ids.AnyID]bool{root.ID: true}
	cleared := map[string]bool{}
	queue := []item{{src, root}}
	p.byStore[src] = append(p.byStore[src], step{row: root})
	for len(queue) > 0 {
		it := queue[0]
		queue = queue[1:]
		deps, err := e.dependents(ctx, it.row.Table, it.row.ID)
		if err != nil {
			return deletePlan{}, err
		}
		if purge {
			cs, cerr := e.purgedWith(ctx, it.row.Table, it.row.ID)
			if cerr != nil {
				return deletePlan{}, cerr
			}
			for _, c := range cs {
				if !seen[c.row.ID] {
					seen[c.row.ID] = true
					p.byStore[c.source] = append(p.byStore[c.source], step{row: c.row})
					queue = append(queue, item{c.source, c.row})
				}
			}
		}
		for _, d := range deps {
			if seen[d.row.ID] {
				continue
			}
			if d.rule.list {
				switch d.rule.onDelete {
				case schema.Restrict:
					return deletePlan{}, errs.New(errs.HasDependents, ""+d.row.ID.String()+" ("+string(d.rule.table)+"."+d.rule.field+") still lists "+it.row.ID.String()).
						WithHint("remove it from the list first")
				case schema.Cascade, schema.SetNull:
					key := d.row.ID.String() + "." + d.rule.field + "." + it.row.ID.String()
					if !cleared[key] {
						cleared[key] = true
						p.byStore[d.source] = append(p.byStore[d.source], step{row: d.row, clear: d.rule.field, drop: it.row.ID})
					}
				case schema.TombstoneOnly:
				}
				continue
			}
			switch d.rule.onDelete {
			case schema.Restrict:
				return deletePlan{}, errs.New(errs.HasDependents, ""+d.row.ID.String()+" ("+string(d.rule.table)+"."+d.rule.field+") still points at "+it.row.ID.String()).
					WithHint("delete or move the pointing rows first")
			case schema.Cascade:
				seen[d.row.ID] = true
				p.byStore[d.source] = append(p.byStore[d.source], step{row: d.row})
				queue = append(queue, item{d.source, d.row})
			case schema.SetNull:
				key := d.row.ID.String() + "." + d.rule.field
				if !cleared[key] {
					cleared[key] = true
					p.byStore[d.source] = append(p.byStore[d.source], step{row: d.row, clear: d.rule.field})
				}
			case schema.TombstoneOnly:
			}
		}
	}
	// A row both cleared and tombstoned: the tombstone wins, one change per row.
	for name, steps := range p.byStore {
		var keep []step
		for _, s := range steps {
			if s.clear != "" && seen[s.row.ID] {
				continue
			}
			keep = append(keep, s)
		}
		p.byStore[name] = mergeClears(keep)
	}
	return p, nil
}

// stepRows is the rows a delete plan's steps touch (for the format gate).
func stepRows(steps []step) []row.Row {
	out := make([]row.Row, 0, len(steps))
	for _, s := range steps {
		out = append(out, s.row)
	}
	return out
}

// mergeClears folds several set_null steps of one row into one step per
// row (a batch may name a row once), clearing every field (or, for a list
// link, dropping just the deleted id).
func mergeClears(steps []step) []step {
	var out []step
	idx := map[ids.AnyID]int{}
	for _, s := range steps {
		if i, ok := idx[s.row.ID]; ok && s.clear != "" {
			out[i].row = clearIn(out[i].row, s)
			continue
		}
		if s.clear != "" {
			s.row = clearIn(s.row, s)
		}
		idx[s.row.ID] = len(out)
		out = append(out, s)
	}
	return out
}

// clearIn returns r with step s applied: the field cleared, or the id
// s.drop removed from the list field (an emptied list is cleared).
func clearIn(r row.Row, s step) row.Row {
	r.Fields = maps.Clone(r.Fields)
	if !s.drop.IsZero() {
		// any form: a List of refs (in memory), of texts, or a JSON array
		// (a row file Infer could not type); the kept ids become refs
		var keep []value.Value
		for _, it := range value.ItemStrings(r.Fields[s.clear]) {
			if it == s.drop.String() {
				continue
			}
			id, err := ids.ParseAny(it)
			if err != nil {
				return clearAll(r, s.clear) // not a list of ids: clearing is the safe answer
			}
			ref, err := value.RefOf(id)
			if err != nil {
				return clearAll(r, s.clear)
			}
			keep = append(keep, ref)
		}
		if len(keep) > 0 {
			if nl, err := value.ListOf(value.KindRef, keep...); err == nil {
				r.Fields[s.clear] = nl
				return r
			}
		}
	}
	return clearAll(r, s.clear)
}

// clearAll removes field f from r (r.Fields already cloned).
func clearAll(r row.Row, f string) row.Row {
	delete(r.Fields, f)
	return r
}

// applyStep stamps one delete step. s.row already has cleared fields
// removed (mergeClears); its HLC is still the read one (the Expect).
func (e *Engine) applyStep(s step, actor ids.ID[ids.Actor]) (row.Row, Action) {
	h := e.clock.Now(s.row.HLC)
	if s.clear == "" {
		return row.Row{Table: s.row.Table, ID: s.row.ID, HLC: h, Deleted: true, UpdatedAt: h.Wall, UpdatedBy: actor}, ActionDelete
	}
	r := s.row
	r.HLC, r.UpdatedAt, r.UpdatedBy = h, h.Wall, actor
	return r, ActionUpdate
}

// Get returns one row, tombstones included (a tombstone answers "what was
// this"). The source store is returned with it. It is a read: the text is
// masked as every read masks it (devco:R-14), unless ctx is WithRawRead.
func (e *Engine) Get(ctx context.Context, ref Ref) (store.Source, row.Row, error) {
	src, r, err := e.locate(ctx, ref)
	if err != nil {
		return src, r, err
	}
	return src, e.maskRead(ctx, src, r), nil
}

// locate finds ref's row and the store holding it. A purged id whose live
// file came back reads as a tombstone (hidePurged). The row is the stored
// one, never read-masked: locate is the write paths' read (update, move,
// delete, restore, revert), and a masked row there was scanned without its
// secret and written back with "[redacted …]" in place of the stored text
// (devco:D-717: a bulk move after `secrets allow rm` moved two keyed notes
// unscreened). Get masks for the readers.
func (e *Engine) locate(ctx context.Context, ref Ref) (store.Source, row.Row, error) {
	src, r, _, err := e.locateRaw(ctx, ref)
	return src, r, err
}

// locateRaw is locate that also reports whether the row found is a purged
// id's resurrected file shown as a tombstone (Purge repairs it).
func (e *Engine) locateRaw(ctx context.Context, ref Ref) (store.Source, row.Row, bool, error) {
	table := ref.Table
	if table == "" {
		def, ok := e.reg.ByPrefix(ref.ID.Prefix())
		if !ok {
			return "", row.Row{}, false, errs.New(errs.NotFound, "no table holds ids like "+ref.ID.String())
		}
		table = def.Name
	}
	names := e.lookupStores(table) // P3-LOCAL-1: a machine-local table is looked up in the machine store only
	if ref.Store != "" && !e.IsMachineLocal(table) {
		at, err := e.attached(ref.Store)
		if err != nil {
			return "", row.Row{}, false, err
		}
		// the attached name, not ref.Store: `repo` resolves to the store
		// answering for it (WithRepoAlias), which e.stores holds by its own
		// name (a store-only open outside a repo, devco D-422)
		names = []store.Source{at.Name}
	} else if n := narrowOf(ctx); n != nil && !e.IsMachineLocal(table) {
		// D-617: under --store the named stores are searched first, so a
		// row with a copy there (the caller's actor is in every store) is
		// that copy; only a row they lack is looked for elsewhere, which
		// the narrowing then refuses naming where it is (narrow.go); a
		// tombstone there (a moved row) is no copy either
		if named := slices.DeleteFunc(slices.Clone(names), func(s store.Source) bool { return !slices.Contains(n.Sources, s) }); len(named) > 0 {
			src, r, hidden, err := e.locateIn(ctx, named, table, ref.ID)
			if err == nil && !r.Deleted {
				return src, r, hidden, nil
			}
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return "", row.Row{}, false, err
			}
		}
	}
	return e.locateIn(ctx, names, table, ref.ID)
}

// locateIn is locateRaw's search of the stores names, in order.
func (e *Engine) locateIn(ctx context.Context, names []store.Source, table row.Table, id ids.AnyID) (store.Source, row.Row, bool, error) {
	ref := Ref{Table: table, ID: id}
	var found []copyHit
	seen := map[string]bool{} // Locations already looked in: one place counts once
	for _, name := range names {
		if loc := e.stores[name].Location; loc != "" {
			if seen[loc] {
				continue
			}
			seen[loc] = true
		}
		sr, res, err := e.getRow(ctx, name, table, ref.ID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return "", row.Row{}, false, err
		}
		got, err := sr.Decode()
		if err != nil {
			return "", row.Row{}, false, err
		}
		found = append(found, copyHit{src: name, row: e.readRow(WithRawRead(ctx), name, got), hidden: res}) // stored text: see locate
	}
	if len(found) == 0 {
		return "", row.Row{}, false, errs.Wrap(errs.NotFound, "no row "+ref.ID.String(), store.ErrNotFound)
	}
	h, err := e.pickCopy(ref.ID, found)
	if err != nil {
		return "", row.Row{}, false, err
	}
	return h.src, h.row, h.hidden, nil
}

// copyHit is one store's copy of an id that locate found.
type copyHit struct {
	src    store.Source
	row    row.Row
	hidden bool // a purged id's resurrected file, shown as a tombstone
}

// pickCopy chooses the copy an unqualified ref means (found is in
// precedence order, never empty). A live copy wins over tombstones: a
// move leaves a tombstone where the row was (spec 11 rule 3), so the
// moved row stays addressable by its bare id. One live copy is the
// answer; two or more are E_AMBIGUOUS_ID naming the stores. With no live
// copy the nearest tombstone answers (`show` says deleted, a purged id
// says E_PURGED on a write). An actor id is the exception: its copies are
// one person and the newest answers (newestCopy).
//
// A copy a move left behind (its tombstone has not arrived) yields to the
// moved copy (moved_leftover.go, devco:D-749).
func (e *Engine) pickCopy(id ids.AnyID, found []copyHit) (copyHit, error) {
	var live []copyHit
	for _, h := range found {
		if !h.row.Deleted {
			live = append(live, h)
		}
	}
	if len(live) > 1 && id.Prefix() != ids.PrefixActor {
		live = e.dropMoveLeftovers(live)
	}
	switch len(live) {
	case 0:
		return found[0], nil
	case 1:
		return live[0], nil
	}
	if id.Prefix() == ids.PrefixActor {
		return newestCopy(live), nil
	}
	parts := make([]string, len(live))
	for i, h := range live {
		parts[i] = string(h.src)
	}
	if e.repoFormatOld && slices.Contains(parts, string(store.SourceRepo)) {
		return copyHit{}, ambiguousOldFormatErr(id.String(), parts)
	}
	// devco:D-934: the hint keeps the newest copy (the one every list
	// read shows, staleCopyOf's rule), never just the last place named;
	// copies at one version (a fresh lore store adopt) lose nothing either
	// way, so the hint offers each place
	return copyHit{}, AmbiguousIDErr(id.String(), parts, newestPlace(live))
}

// newestPlace is the place of the one newest copy of live (highest HLC),
// "" when two or more copies share that HLC (one version: any can stay).
func newestPlace(live []copyHit) string {
	best := newestCopy(live)
	for _, h := range live {
		if h.src != best.src && h.row.HLC.Compare(best.row.HLC) == 0 {
			return ""
		}
	}
	return string(best.src)
}

// AmbiguousIDErr is the E_AMBIGUOUS_ID refusal of an id held live in two
// or more places (in precedence order, at least two): every place by name,
// a `lore show --id … --store <place>` read for each, and the row move
// that settles copies of one row. One wording for every lookup by id: the
// engine's (pickCopy) and the outside-a-repo folder scan (wire), which
// before devco D-689 answered the first folder holding the id.
//
// keep is the place of the newest copy (highest HLC, the copy list reads
// show), "" when no one copy is newest (copies at one version) or the
// caller cannot tell (wire's folder scan reads no HLC). Why (devco:D-934, bug hunt H-195): the hint used to say `lore row
// move --id X --to <last place>` keeps the copy in <last place>, which
// kept the stale copy and tombstoned the edited one when the edit was in
// the other place, and in a repo attaching both places that move was
// itself refused E_AMBIGUOUS_ID. The hint now names the bulk move of the
// one row (the copied_id lint fix, verified to keep the --to copy) from
// every other place into keep; with keep unknown it names both
// directions so the person picks after reading each copy.
func AmbiguousIDErr(id string, places []string, keep string) error {
	// devco D-689: an id that repeats across folders (a natural id an older
	// lore derived without the folder) is two rows, not two copies; the
	// hint first says how to read each one, by its place
	reads := make([]string, len(places))
	for i, p := range places {
		reads[i] = "`lore show --id " + id + " --store " + p + "`"
	}
	return errs.New(errs.AmbiguousID, id+" is in "+strings.Join(places, " and ")+": two live rows with one id").
		WithHint("read each with " + strings.Join(reads, " or ") + "; " + keepCopyHint(id, places, keep) + "; in a repo upgraded from lore 0.1.17, `lore fix` settles a row a newer lore moved")
}

// keepCopyHint is the part of AmbiguousIDErr's hint that settles copies of
// one row: the move that keeps the copy in keep (the newest) and leaves a
// tombstone in every other place; with keep "" (unknown) or not among
// places, the move keeping each place's copy, for the person to choose
// (a move that would keep an older copy over a newer one is refused with
// the right one: refuseOlderTarget).
func keepCopyHint(id string, places []string, keep string) string {
	if keep == "" || !slices.Contains(places, keep) {
		var picks []string
		for _, k := range places {
			picks = append(picks, "to keep the copy in "+k+": "+keepMoves(id, places, k))
		}
		return "if they are copies of one row, " + strings.Join(picks, "; ") + " (each leaves a tombstone in the other places)"
	}
	return "if they are copies of one row, " + keepMoves(id, places, keep) + " keeps the newest copy, in " + keep + " (the one list, search and ask show), and leaves a tombstone in the other places"
}

// keepMoves is the bulk move of row id from every place but keep into
// keep, one command per place, joined with "then".
func keepMoves(id string, places []string, keep string) string {
	var cmds []string
	for _, p := range places {
		if p != keep {
			cmds = append(cmds, "`lore row move --from "+p+" --where id="+id+" --to "+keep+" --yes`")
		}
	}
	return strings.Join(cmds, " then ")
}

// ambiguousOldFormatErr is AmbiguousIDErr in a repo still on the lore
// 0.1.17 format (devco:D-749): row move and lore fix are refused there
// (E_FORMAT_OLD), so the hint names what runs: reading each copy by its
// store, and lore migrate run, whose moved-rows step merges the repo's
// copy into the moved one.
func ambiguousOldFormatErr(id string, places []string) error {
	reads := make([]string, len(places))
	for i, p := range places {
		reads[i] = "`lore show --id " + id + " --store " + p + "`"
	}
	return errs.New(errs.AmbiguousID, id+" is in "+strings.Join(places, " and ")+": two live rows with one id").
		WithHint("read each with " + strings.Join(reads, " or ") + "; this repo is still on the lore 0.1.17 format: `git pull` brings a teammate's migration, else `lore migrate run` upgrades it and settles a row a newer lore moved")
}

// newestCopy is the copy an unqualified actor ref means when several
// stores hold the actor. An actor id is global (derived from the person's
// identity), so copies in the repo and in the personal store are one
// person, never E_AMBIGUOUS_ID: the newest copy (highest HLC) answers, a
// tie going to the nearest store (live is in precedence order). Commands
// that care which store's copy is the source (wire's actor source) ask
// each store by name.
func newestCopy(live []copyHit) copyHit {
	best := live[0]
	for _, h := range live[1:] {
		if h.row.HLC.Compare(best.row.HLC) > 0 {
			best = h
		}
	}
	return best
}

// put writes one row with expect and returns it as stored, in both forms:
// the typed model row for the caller (its bytes are exactly doc's) and the
// backend row for the cache.
//
// extra are new rows written in the SAME backend batch (all or none): the
// secret_allows entries a confirmed write records (SQ2). They expect no
// row (fresh ids).
func (e *Engine) put(ctx context.Context, st Attached, r row.Row, expect hlc.HLC, extra ...row.Row) (stored, error) {
	if err := refusePurged(ctx, st, r.Table, r.ID, r.Deleted); err != nil {
		return stored{}, err // every live write (create, update, merge, move) passes here
	}
	if err := e.gate(ctx, st, append([]row.Row{r}, extra...)...); err != nil {
		return stored{}, err // FORMAT_EVOLUTION rule 2: read-only for a format this lore cannot write
	}
	if err := e.refuseNeverClient(st, r.Table); err != nil {
		return stored{}, err // TS-3: every live write (create, update, merge, move)
	}
	r = e.forStore(st, r)
	r, err := e.stampWrite(st, r)
	if err != nil {
		return stored{}, err
	}
	sr, err := store.FromRow(r)
	if err != nil {
		return stored{}, err
	}
	changes := []store.Change{{Row: sr, Expect: expect, Upkeep: store.SupportingRefreshFrom(ctx)}}
	out := stored{row: r, doc: sr}
	for _, x := range extra {
		if err := e.refuseNeverClient(st, x.Table); err != nil {
			return stored{}, err // TS-3
		}
		x = e.forStore(st, x)
		xr, xerr := store.FromRow(x)
		if xerr != nil {
			return stored{}, xerr
		}
		changes = append(changes, store.Change{Row: xr})
		out.extra = append(out.extra, x)
		out.extraDocs = append(out.extraDocs, xr)
	}
	// CLEANUP Qs: the audit record rides in the row's own batch.
	evs := make([]Event, 0, 1+len(out.extra))
	evs = append(evs, Event{Op: e.callOf(ctx).op, Action: putAction(expect, r), Store: st.Name, Table: r.Table, ID: r.ID, HLC: r.HLC, Actor: r.UpdatedBy})
	evs = append(evs, out.allowEvents(e.callOf(ctx).op, st.Name)...)
	if s := stageOf(ctx); s != nil { // FB-RES-1: held until Commit
		// The backend checks Expect only at Commit; a write that would be
		// stale there is stale now, so the callers' ErrStale paths (the
		// natural-id re-create, the field merge) run as for a direct write.
		if err := staleNow(ctx, st, sr, expect); err != nil {
			return stored{}, err
		}
		// devco:D-1038: a check-only stage is discarded, never committed,
		// so the role check its Commit would make runs here: a dry run is
		// refused exactly where the write would be (the guard's verdict
		// of a set of rows is the verdict of each row)
		// (unstaged: the guard reads the store as Commit's would, before
		// the stage's rows)
		if CheckOnly(ctx) {
			if err := e.guardWrites(unstaged(ctx), st, changes); err != nil {
				return stored{}, err
			}
		}
		kept, err := s.addWrite(e, st, changes, evs, CheckOnly(ctx) || stagedReadsAsked(ctx))
		if err != nil {
			return stored{}, err
		}
		if !kept { // a second create of a row the stage already creates
			out.extra, out.extraDocs = nil, nil
		}
		return out, nil
	}
	if err := e.writeChanges(ctx, st, changes, evs); err != nil {
		return stored{}, err
	}
	return out, nil
}

// staleNow is the backend's Expect check of one change made before a
// staged write: a create (zero expect) over any stored row, live or
// tombstone, or an edit whose row is gone or carries another HLC, is
// store.ErrStale. A row the same stage already writes is checked at
// Commit as before (addWrite).
func staleNow(ctx context.Context, st Attached, sr store.Row, expect hlc.HLC) error {
	cur, err := st.Backend.Get(ctx, sr.Table, sr.ID)
	if staged, ok := stagedView(ctx, st.Name, sr.Table, sr.ID); ok {
		cur, err = staged, nil // D-932: a dry run's own earlier write
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		if expect.IsZero() {
			return nil
		}
		return store.ErrStale
	case err != nil:
		return err
	case expect.IsZero() || cur.HLC.Compare(expect) != 0:
		return store.ErrStale
	}
	return nil
}

// putAction is the action a put records in the backend's audit journal
// (the caller's full event replaces it once the sink takes it).
func putAction(expect hlc.HLC, r row.Row) Action {
	switch {
	case r.Deleted:
		return ActionDelete
	case expect.IsZero():
		return ActionCreate
	default:
		return ActionUpdate
	}
}

// stored is one row as the backend accepted it, with the extra rows of
// the same batch.
type stored struct {
	row       row.Row
	doc       store.Row
	extra     []row.Row
	extraDocs []store.Row
}

// docs is every backend row of the batch, the main row first.
func (s stored) docs() []store.Row { return append([]store.Row{s.doc}, s.extraDocs...) }

// allowEvents audits each extra row as a create.
func (s stored) allowEvents(opName string, target store.Source) []Event {
	evs := make([]Event, 0, len(s.extra))
	for _, x := range s.extra {
		evs = append(evs, Event{Op: opName, Action: ActionCreate, Store: target, Table: x.Table, ID: x.ID, HLC: x.HLC, Actor: x.CreatedBy})
	}
	return evs
}

// finish refreshes the cache with the stored rows and records the audit
// events (finishW without the warnings: a deferred audit record stays in
// the backend's journal and is replayed, so it is not an error here).
// Only for a write with no output to carry a warning (RelabelMeta, a
// label-only rewrite); every write that returns Written or TrashResult
// uses finishW so W_AUDIT_DEFERRED reaches the person (later 542).
func (e *Engine) finish(ctx context.Context, source store.Source, rows []store.Row, evs ...Event) error {
	_, err := e.finishW(ctx, source, rows, evs...)
	return err
}

// finishW refreshes the cache with the stored rows and records the audit
// events. The cache cursor is left where it was (the rows are re-read by
// the next Refresh, an idempotent upsert), so a write never moves a cursor
// past changes it has not seen.
//
//	cache.Apply → per event: sink.Record
//	  ok     → ack the backend's journal record of that row (CLEANUP Qs)
//	  failed → journaled: W_AUDIT_DEFERRED (kept, replayed by a later write)
//	           not journaled: the error, naming its cause (cl-wire)
//	→ replay older pending records of this store (best effort)
func (e *Engine) finishW(ctx context.Context, source store.Source, rows []store.Row, evs ...Event) ([]Warning, error) {
	if s := stageOf(ctx); s != nil { // FB-RES-1: the cache and audit follow the write at Commit
		s.addFinish(e, source, rows, evs)
		return nil, nil
	}
	if CheckOnly(ctx) { // D-928: nothing was written, so nothing to cache or audit
		return nil, nil
	}
	e.openMu.Lock()
	e.settingsMemo = nil // a write reached a store: a settings row may have changed
	e.openMu.Unlock()
	cur, err := e.cache.Cursor(ctx, source)
	if err != nil {
		return nil, cacheFailed(rows, err)
	}
	if err := e.cache.Apply(ctx, source, rows, cur); err != nil {
		return nil, cacheFailed(rows, err)
	}
	j, _ := e.stores[source].Backend.(store.AuditJournal)
	mine := make(map[store.Key]hlc.HLC, len(rows))
	for _, r := range rows {
		mine[r.Key()] = r.HLC
	}
	var acks []store.AuditRecord
	var warns []Warning
	var pending map[store.Key]bool // lazily read on the first failure
	// owner item C2: several events flush each audit file once, after the
	// last line and before the journal ack (auditsync.go)
	var group *AuditSync
	if len(evs) > 1 {
		ctx, group = withAuditSync(ctx)
		defer func() { _ = group.flush() }() // an early return still flushes what was written
	}
	for _, ev := range evs {
		ev = e.auditView(ctx, source, ev)
		key := store.Key{Table: ev.Table, ID: ev.ID}
		// the journal record of ev carries ev.HLC (journalRecord); a row doc
		// of this write names it too. A purge of a trashed row has no doc
		// (later 542), so the event's own HLC is the record's.
		h, ours := mine[key]
		if !ours && !ev.HLC.IsZero() {
			h, ours = ev.HLC, true
		}
		rerr := e.audit.Record(ctx, ev)
		if rerr == nil {
			if j != nil && ours {
				acks = append(acks, store.AuditRecord{Key: key, HLC: h})
			}
			continue
		}
		if j != nil && ours && pending == nil {
			pending = map[store.Key]bool{}
			if recs, perr := j.PendingAudit(ctx); perr == nil {
				for _, rc := range recs {
					if rc.Key == key && rc.HLC.Compare(h) == 0 || mine[rc.Key].Compare(rc.HLC) == 0 {
						pending[rc.Key] = true
					}
				}
			}
		}
		if pending[key] && errs.Has(rerr, errs.FormatOld) {
			continue // the project is on an older format (D13): the record waits, as designed, for lore migrate run
		}
		if pending[key] {
			warns = append(warns, Warning{Code: WarnAuditDeferred, Message: "the audit record of " + ev.ID.String() +
				" is kept with the row and will be added to the audit log by a later write: " + rerr.Error()})
			continue
		}
		return warns, auditFailed(ev.ID, rerr)
	}
	if group != nil {
		if ferr := group.flush(); ferr != nil {
			if j == nil || len(acks) == 0 {
				return warns, auditFailed(evs[0].ID, ferr)
			}
			// the lines are written but not known durable: the journal keeps
			// the records (no ack), and a later write replays them
			warns = append(warns, Warning{Code: WarnAuditDeferred, Message: "the audit records of this write are kept with the rows and will be added to the audit log by a later write: " + ferr.Error()})
			acks = nil
		}
	}
	if j != nil {
		if aerr := j.AckAudit(ctx, acks); aerr != nil {
			warns = append(warns, Warning{Code: WarnAuditDeferred, Message: "the audit journal could not be cleared (a later write may record these events again): " + aerr.Error()})
		}
		e.replayJournal(ctx, source, j, mine)
	}
	return warns, nil
}

// auditView is ev as the sink sees it: the store's actor mapping (ActorAs)
// and the running bulk action's batch (XQ1). put uses it too, so the
// journal holds the same event the sink would have got.
func (e *Engine) auditView(ctx context.Context, source store.Source, ev Event) Event {
	if as := e.stores[source].ActorAs; as != nil {
		if !ev.Actor.IsZero() {
			ev.Actor = as(ev.Actor)
		}
		if !ev.HLC.Actor.IsZero() {
			ev.HLC.Actor = as(ev.HLC.Actor)
		}
	}
	if b, ok := BatchOf(ctx); ok {
		ev.Batch = b // XQ1: every row of a bulk action carries its one batch id
	}
	return ev
}

// auditFailed is the error of a row stored without its audit record: the
// message names the row and the cause, and the code is the cause's own
// (cl-wire: the cause was hidden, also under --json).
func auditFailed(id ids.AnyID, cause error) error {
	code := errs.CodeOf(cause)
	e := errs.Wrap(code, "the row "+id.String()+" is stored but its audit record failed: "+cause.Error(), cause).
		WithHint("do not rerun the write (it would store the row again); fix the cause, then check `lore audit verify`")
	e.Written = true // devco:U-7: a recoding hook keeps this text
	return e
}

// cacheFailed is the error of rows stored whose cache update failed (a
// full disk under the cache, devco:U-7): the row files and their audit
// journal are written, so the message says so and the hint says not to
// rerun; the next command reads the rows from their files into the cache
// (the cursor is behind them). Before, the bare cache error became
// E_DISK_FULL "nothing was changed" and the retry it asked for stored a
// duplicate row.
func cacheFailed(rows []store.Row, cause error) error {
	what := "the rows of this write are"
	if len(rows) == 1 {
		what = "the row " + rows[0].ID.String() + " is"
	}
	reason := cause.Error()
	var le *errs.Error
	if errors.As(cause, &le) && le.Message != "" {
		reason = le.Message // the reason without its "[E_…]" prefix
	}
	code := errs.CodeOf(cause) // the reason is in the message above, not hidden
	e := errs.Wrap(code, what+" written, but the cache could not be updated ("+reason+")", cause).
		WithHint("do not rerun the command (it would store the row again); fix the cause (a full disk: free some space, df -h, df -i) and the next lore command catches the cache up")
	e.Written = true
	return e
}

// writePurge is WritePurge plus, when the backend can
// (store.PurgeAuditJournal), the audit records of evs in the SAME batch as
// the tombstones and the purged ids (later 542): all land or none does.
// Other backends get WritePurge and finishW records the audit after it.
func (e *Engine) writePurge(ctx context.Context, st Attached, p Purger, changes []store.Change, purged []ids.AnyID, evs []Event) error {
	if err := e.refuseAllWrites(ctx); err != nil {
		return err // a read-only open (WithWritesRefused)
	}
	if err := e.guardWrites(ctx, st, changes); err != nil {
		return err // D-694: the role check of every write (writeguard.go)
	}
	if err := refuseNarrowedWrite(ctx, st, changes); err != nil {
		return err // D-617: the run's first write lands where --store names (narrow.go)
	}
	if CheckOnly(ctx) { // D-928: a dry run checked everything; nothing is written
		return checkChanges(ctx, st, changes)
	}
	dropSnapshot(ctx, st)
	defer dropSnapshot(ctx, st) // readsnap.go: the next read sees this write
	pj, ok := st.Backend.(store.PurgeAuditJournal)
	if !ok || len(evs) == 0 {
		return p.WritePurge(ctx, changes, purged)
	}
	recs, err := e.journalRecords(ctx, st, evs)
	if err != nil {
		return err
	}
	return pj.WritePurgeAudited(ctx, changes, purged, recs)
}

// journalRecords are the journal records of evs as written to st.
func (e *Engine) journalRecords(ctx context.Context, st Attached, evs []Event) ([]store.AuditRecord, error) {
	recs := make([]store.AuditRecord, 0, len(evs))
	machine := e.thisMachine()
	for _, ev := range evs {
		rec, err := journalRecord(e.auditView(ctx, st.Name, ev), machine)
		if err != nil {
			return nil, err
		}
		recs = append(recs, rec)
	}
	return recs, nil
}

// writeChanges writes changes and, when the backend can (store.AuditJournal),
// the audit records of evs in the SAME batch: both land or neither does
// (CLEANUP Qs). Other backends get a plain Write and finish records the
// audit after it, as before.
func (e *Engine) writeChanges(ctx context.Context, st Attached, changes []store.Change, evs []Event) error {
	if err := e.refuseAllWrites(ctx); err != nil {
		return err // a read-only open (WithWritesRefused), on every path that reaches a backend
	}
	if err := e.guardWrites(ctx, st, changes); err != nil {
		return err // D-694: the role check of every write (writeguard.go)
	}
	if err := refuseNarrowedWrite(ctx, st, changes); err != nil {
		return err // D-617: the run's first write lands where --store names (narrow.go)
	}
	if CheckOnly(ctx) { // D-928: a dry run checked everything; nothing is written
		return checkChanges(ctx, st, changes)
	}
	ctx = withBatchTrailer(ctx) // XQ1: the commit names its bulk action
	dropSnapshot(ctx, st)
	defer dropSnapshot(ctx, st) // readsnap.go: the next read sees this write
	j, ok := st.Backend.(store.AuditJournal)
	if !ok || len(evs) == 0 {
		return st.Backend.Write(ctx, changes)
	}
	recs, err := e.journalRecords(ctx, st, evs)
	if err != nil {
		return err
	}
	return j.WriteAudited(ctx, changes, recs)
}

// journalReplayAge is how old a pending record must be before another
// write replays it: younger ones may belong to a write still on its way
// to its own finish (another process), which records and acks them itself.
const journalReplayAge = time.Minute

// replayJournal records this store's older pending audit records (left by
// a write whose sink failed, or a crash) and acks each one recorded. Best
// effort: a record that fails again stays pending for the next write.
// Only this machine's records are replayed (G-DECIDE-1): a folder store
// on a shared folder may hold another machine's journal, whose records
// belong to that machine's trail; they stay pending, never acked here.
func (e *Engine) replayJournal(ctx context.Context, source store.Source, j store.AuditJournal, mine map[store.Key]hlc.HLC) {
	recs, err := j.PendingAudit(ctx)
	if err != nil || len(recs) == 0 {
		return
	}
	now := e.wall()
	machine := e.thisMachine()
	var done []store.AuditRecord
	for _, rc := range recs {
		if _, ours := mine[rc.Key]; ours || now.Sub(rc.HLC.Wall) < journalReplayAge {
			continue
		}
		ev, by, derr := eventOfRecord(rc)
		if derr != nil {
			done = append(done, rc) // unreadable: never recordable, drop it
			continue
		}
		if by != machine {
			continue // another machine's record: its own writes replay it
		}
		ev.Store = source
		if e.audit.Record(ctx, ev) == nil {
			done = append(done, rc)
		}
	}
	if len(done) > 0 {
		_ = j.AckAudit(ctx, done) // best effort: a failed ack replays them again
	}
}

// dropNulls removes cleared fields: a null field is stored as absent.
func dropNulls(m map[string]value.Value) {
	for k, v := range m {
		if v.Kind() == value.KindNull {
			delete(m, k)
		}
	}
}

// refuseMarkers refuses text that still holds merge conflict markers
// (spec 11 rule 2): marker text is never stored as knowledge.
func refuseMarkers(fields map[string]value.Value, names []string) error {
	for _, n := range names {
		if t, ok := fields[n].(value.Text); ok && merge.HasMarkers(t.String()) {
			return errs.New(errs.InvalidInput, "field "+n+" still holds merge conflict markers").
				WithHint("keep one side, delete the marker lines, then save again")
		}
	}
	return nil
}

// actorDeactivateHint is the way out a refused actor delete names.
const actorDeactivateHint = "deactivate the person instead: lore actor deactivate --handle <@handle> (the row stays, marked inactive)"

// refuseActorDelete refuses a delete or purge of an actor row.
//
// BATCH2 #8: actors are never deleted (DELETION 4.1): every *_by field of
// every row, deleted_by included, points at an actor, so a tombstoned actor
// would leave attribution dangling. The refusal is E_REFUSED naming the
// actor and `lore actor deactivate`, here in the engine so every surface
// (a generic delete, REST, a future actor op) gets it, not only the CLI.
func refuseActorDelete(r row.Row) error {
	if r.Table != schema.TableActors {
		return nil
	}
	return errs.New(errs.Refused, "actor "+r.ID.String()+" cannot be deleted: actors are never deleted, every *_by field points at them").
		WithHint(actorDeactivateHint)
}

// creatorField is the v0.1.17 column naming a row's creator (INTEG-AUDIT-1:
// never caller-set; ops/internal/creator fills it when it can).
const creatorField = "created_by_actor_id"

// creatorColumnKey marks a ctx whose create keeps created_by_actor_id.
type creatorColumnKey struct{}

// WithCreatorColumn is ctx of an add op that keeps created_by_actor_id
// (ops/internal/creator.Want): its creates fill the column (fillCreator).
// Other writes leave it as v0.1.17 did; readers fall back to the
// envelope's created_by.
func WithCreatorColumn(ctx context.Context) context.Context {
	return context.WithValue(ctx, creatorColumnKey{}, true)
}

// creatorWanted reports WithCreatorColumn.
func creatorWanted(ctx context.Context) bool {
	v, _ := ctx.Value(creatorColumnKey{}).(bool)
	return v
}

// fillCreator sets created_by_actor_id to the writing actor, the same id
// the envelope's created_by gets, on a create of an op that keeps the
// column (WithCreatorColumn) and left it unset. devco D-439: the ops fill it only when the
// actor row is already in this process's cache, so a first write into a
// store or folder (its actor row staged in the same batch) or one racing
// another process left it null (rule rows of a store built by an agent).
// The ref is checked like any written ref: when no attached store holds
// the actor's row (no identity, a store that keeps no actors) the column
// stays unset rather than dangling.
func (e *Engine) fillCreator(ctx context.Context, target store.Source, def schema.TableDef, typed map[string]value.Value, actor ids.ID[ids.Actor]) {
	if actor.IsZero() || !creatorWanted(ctx) {
		return
	}
	if _, set := typed[creatorField]; set {
		return
	}
	if _, has := def.Field(creatorField); !has {
		return
	}
	v, err := value.RefOf(actor.Any())
	if err != nil {
		return
	}
	typed[creatorField] = v
	if e.checkRefs(ctx, target, def, typed, []string{creatorField}) != nil {
		delete(typed, creatorField)
	}
}
