package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/thesatellite-ai/lore/logic/resquar"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
)

// state is the set of typed tables the cache maintains: one plan per
// built-in definition plus one per usable kind.
type state struct {
	plans map[row.Table]plan
	// kinds maps a kind id to the projection of its resources.
	kinds map[ids.ID[ids.Kind]]kindInfo
}

// kindInfo is what projecting a resource of one kind needs.
type kindInfo struct {
	table row.Table
	// fields maps a kind_fields row id (the key of a resource's `fields`
	// object, stable across renames) to the field's definition.
	fields map[string]schema.FieldDef
	// quar is each field's quarantine rule (RES 3.15: type and allowed
	// values; FieldDef has no values for kind fields).
	quar map[string]resquar.Field
}

// names returns the plan names sorted, for deterministic statement order.
func (s state) names() []row.Table {
	out := make([]row.Table, 0, len(s.plans))
	for n := range s.plans {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// loadState builds the wanted state: the registry's tables plus the kinds
// whose rows `_rows` holds now.
//
// A kind that cannot be built (a broken definition, a newer field type, a
// name taken by another table) is left out rather than failing: its rows
// are still in `_rows` and in the `resources` table, and lint reports the
// definition; one bad settings row must not stop the whole cache.
// Duplicates of one kind id across sources take the first by source name.
func (c *Cache) loadState(ctx context.Context, tx *sql.Tx) (state, error) {
	base, err := basePlansFor(c.base)
	if err != nil {
		return state{}, err
	}
	st := state{plans: maps.Clone(base), kinds: map[ids.ID[ids.Kind]]kindInfo{}}
	kinds, err := liveRows(ctx, tx, schema.TableKinds)
	if err != nil {
		return state{}, err
	}
	fieldRows, err := liveRows(ctx, tx, schema.TableKindFields)
	if err != nil {
		return state{}, err
	}
	byKind := map[string][]row.Row{}
	// devco D-757: a store's cache file is one per place and holds each
	// row once per name that filled it (a repo's stores.yaml name, `--store
	// me/<folder>`, the clone's own name), so one field came back once per
	// name, the kind got the field twice and was skipped (no res_<kind>).
	// One field row per id, as kinds below keep one row per kind id.
	seenField := map[string]bool{}
	for _, fr := range fieldRows {
		if seenField[fr.ID.String()] {
			continue
		}
		seenField[fr.ID.String()] = true
		if v, ok := fr.Fields[fieldKindID]; ok {
			byKind[v.String()] = append(byKind[v.String()], fr)
		}
	}
	for _, k := range kinds {
		kindID, err := ids.As[ids.Kind](k.ID)
		if err != nil {
			continue
		}
		if _, dup := st.kinds[kindID]; dup {
			continue
		}
		def, err := schema.KindDefFromRows(k, byKind[k.ID.String()])
		if err != nil {
			continue
		}
		if _, err = c.base.With(def); err != nil {
			continue
		}
		view := schema.KindTablePrefix + kindID.String()
		if _, taken := st.plans[def.Name]; taken || viewTaken(st, view, def.Name) {
			continue
		}
		p, err := planFor(def, view)
		if err != nil {
			continue
		}
		info := kindInfo{table: def.Name, fields: map[string]schema.FieldDef{}, quar: map[string]resquar.Field{}}
		for _, fr := range byKind[k.ID.String()] {
			name, ok := fr.Fields[fieldName]
			if !ok {
				continue
			}
			if f, ok := def.Field(name.String()); ok {
				info.fields[fr.ID.String()] = f
				info.quar[fr.ID.String()] = quarField(fr)
			}
		}
		// 3.14/3.15: a change of allowed values changes no column but does
		// change which rows are quarantined, so it refills the kind table.
		p.fingerprint = quarFingerprint(p.fingerprint, info.quar)
		if p.coveredFingerprint != "" {
			p.coveredFingerprint = quarFingerprint(p.coveredFingerprint, info.quar)
		}
		st.plans[def.Name] = p
		st.kinds[kindID] = info
	}
	return st, nil
}

// basePlans is the plans of the built-in tables of the last registry a
// cache was opened with. devco D-825: one read opens the cache of every
// folder (five on a usual machine) with the same registry, and each open
// built the same ~60 plans again (~17 ms of a warm lore ask). A plan is
// never changed after planFor builds it and a Registry never changes
// (With returns a new one), so the map is shared read-only; loadState
// clones it before adding the kind plans. One entry, not a map per
// registry, so a long-running process holds at most one set.
var basePlans struct {
	sync.Mutex
	reg   *schema.Registry
	plans map[row.Table]plan
}

// basePlansFor returns the plans of reg's built-in tables, building them
// on the first call for reg. The caller must not change the map or a plan.
func basePlansFor(reg *schema.Registry) (map[row.Table]plan, error) {
	basePlans.Lock()
	defer basePlans.Unlock()
	if basePlans.reg == reg && basePlans.plans != nil {
		return basePlans.plans, nil
	}
	plans := map[row.Table]plan{}
	for _, def := range reg.Tables() {
		p, err := planFor(def, "")
		if err != nil {
			return nil, err
		}
		plans[def.Name] = p
	}
	basePlans.reg, basePlans.plans = reg, plans
	return plans, nil
}

// viewTaken reports whether view collides with a table or another view of
// st, or with the table it would be a view of.
func viewTaken(st state, view string, table row.Table) bool {
	if view == table.String() {
		return true
	}
	for _, p := range st.plans {
		if p.view == view || p.def.Name.String() == view {
			return true
		}
	}
	return false
}

// liveRows decodes every live `_rows` envelope of table, ordered by id then
// source (so "first" is deterministic). A document this binary cannot
// decode (a newer _v) is skipped: it stays in `_rows` for a newer lore.
func liveRows(ctx context.Context, tx *sql.Tx, table row.Table) ([]row.Row, error) {
	rs, err := tx.QueryContext(ctx,
		`SELECT doc FROM "`+tblRows+`" WHERE tbl = ? AND deleted = 0 ORDER BY id, source`, table.String())
	if err != nil {
		return nil, dbErr("read rows", err)
	}
	defer func() { _ = rs.Close() }()
	var out []row.Row
	for rs.Next() {
		var doc []byte
		if err := rs.Scan(&doc); err != nil {
			return nil, dbErr("read rows", err)
		}
		r, err := row.Decode(doc)
		if err != nil {
			continue
		}
		out = append(out, r)
	}
	if err := rs.Err(); err != nil {
		return nil, dbErr("read rows", err)
	}
	return out, nil
}

// recorded is one `_tables` row.
type recorded struct {
	fingerprint string
	objects     []dbObject
}

// syncTables makes the file match st: a table whose fingerprint differs
// (or that is new) is dropped and refilled from `_rows`; a recorded table
// st no longer wants is dropped with its references.
func (c *Cache) syncTables(ctx context.Context, tx *sql.Tx, st state) error {
	have, err := readRecorded(ctx, tx)
	if err != nil {
		return err
	}
	for name, rec := range have {
		if _, want := st.plans[row.Table(name)]; want {
			continue
		}
		c.side.unroute(ftsPrefix + name) // a fill's FTS side no longer builds it (ftsside.go)
		if err := dropObjects(ctx, tx, name, rec.objects); err != nil {
			return err
		}
	}
	refilled := false
	for _, name := range st.names() {
		p := st.plans[name]
		rec, ok := have[name.String()]
		if ok && rec.fingerprint == p.fingerprint {
			continue
		}
		if ok && p.coveredFingerprint != "" && rec.fingerprint == p.coveredFingerprint {
			// the same table with indexes it no longer builds (H-404,
			// devco:D-1147): drop them, keep its rows
			if err := dropCovered(ctx, tx, p); err != nil {
				return err
			}
			continue
		}
		if ok {
			c.side.unroute(ftsPrefix + name.String()) // refilled in place below (ftsside.go)
			if err := dropObjects(ctx, tx, name.String(), rec.objects); err != nil {
				return err
			}
		}
		if err := c.createAndFill(ctx, tx, st, p); err != nil {
			return err
		}
		refilled = refilled || p.fts != "" || name == schema.TableMetaKeys
	}
	if !refilled {
		return nil
	}
	// A refill indexes rows in table order, some before meta_keys is
	// filled: re-index the rows of every sensitive key now (METADATA 3.20).
	return c.reindexSensitiveKeys(ctx, tx, st)
}

// dropCovered brings a typed table built while p's covered indexes were
// still built (planFor's coveredFingerprint) to p: it drops those indexes
// and records p's fingerprint. The rows, columns and every other object
// are the same, so the table is not refilled: the upgrade that stopped
// building them costs each cache file a few DROP INDEX, not a rebuild. (A
// bulk fill older code left unfinished is completed by init before this,
// covered indexes and all; they are dropped here like any other.)
func dropCovered(ctx context.Context, tx *sql.Tx, p plan) error {
	for _, nq := range p.covered {
		if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+nq); err != nil {
			return dbErr("drop covered index", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE "`+tblTables+`" SET fingerprint = ? WHERE name = ?`, p.fingerprint, p.def.Name.String()); err != nil {
		return dbErr("record table", err)
	}
	return nil
}

// readRecorded reads `_tables`.
func readRecorded(ctx context.Context, tx *sql.Tx) (map[string]recorded, error) {
	rs, err := tx.QueryContext(ctx, `SELECT name, fingerprint, objects FROM "`+tblTables+`"`)
	if err != nil {
		return nil, dbErr("read table records", err)
	}
	defer func() { _ = rs.Close() }()
	out := map[string]recorded{}
	for rs.Next() {
		var name, fp, objs string
		if err := rs.Scan(&name, &fp, &objs); err != nil {
			return nil, dbErr("read table records", err)
		}
		objects, err := decodeObjects(objs)
		if err != nil {
			return nil, err
		}
		out[name] = recorded{fingerprint: fp, objects: objects}
	}
	if err := rs.Err(); err != nil {
		return nil, dbErr("read table records", err)
	}
	return out, nil
}

// decodeObjects parses a `_tables.objects` value.
func decodeObjects(s string) ([]dbObject, error) {
	var out []dbObject
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, errs.Wrap(errs.DBCorrupt, "sqlite cache: bad table record", err)
	}
	return out, nil
}

// dropObjects drops a recorded table's objects (views first), its record
// and the references of its rows.
func dropObjects(ctx context.Context, tx *sql.Tx, name string, objs []dbObject) error {
	ordered := slices.Clone(objs)
	slices.SortStableFunc(ordered, func(a, b dbObject) int {
		return boolRank(b.Type == objView) - boolRank(a.Type == objView)
	})
	for _, o := range ordered {
		q, err := dropStatement(o)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return dbErr("drop "+o.Name, err)
		}
	}
	for _, q := range []string{
		`DELETE FROM "` + tblTables + `" WHERE name = ?`,
		`DELETE FROM "` + tblRefs + `" WHERE entity_table = ?`,
		`DELETE FROM "` + tblExpanded + `" WHERE entity_table = ?`,
	} {
		if _, err := tx.ExecContext(ctx, q, name); err != nil {
			return dbErr("drop "+name, err)
		}
	}
	return nil
}

// boolRank is 1 for true.
func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

// createAndFill creates p's objects, records them and refills the table
// from `_rows`.
func (c *Cache) createAndFill(ctx context.Context, tx *sql.Tx, st state, p plan) error {
	for _, s := range p.create {
		if _, err := tx.ExecContext(ctx, s); err != nil {
			return dbErr("create "+p.def.Name.String(), err)
		}
	}
	objs, err := json.Marshal(p.objects)
	if err != nil {
		return errs.Wrap(errs.Internal, "sqlite cache: encode table record", err)
	}
	if _, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO "`+tblTables+`" (name, fingerprint, objects) VALUES (?, ?, ?)`,
		p.def.Name.String(), p.fingerprint, string(objs)); err != nil {
		return dbErr("record table", err)
	}
	for _, q := range []string{
		`DELETE FROM "` + tblRefs + `" WHERE entity_table = ?`,
		`DELETE FROM "` + tblExpanded + `" WHERE entity_table = ?`,
	} {
		if _, err = tx.ExecContext(ctx, q, p.def.Name.String()); err != nil {
			return dbErr("clear references", err)
		}
	}
	src := p.def.Name
	if !p.def.Kind.IsZero() {
		src = schema.TableResources
	}
	rs, err := tx.QueryContext(ctx, `SELECT source, doc FROM "`+tblRows+`" WHERE tbl = ? AND deleted = 0 ORDER BY id, source`, src.String())
	if err != nil {
		return dbErr("refill "+p.def.Name.String(), err)
	}
	type held struct {
		source string
		doc    []byte
	}
	var rows []held
	for rs.Next() {
		var h held
		if err := rs.Scan(&h.source, &h.doc); err != nil {
			return errors.Join(dbErr("refill", err), rs.Close())
		}
		rows = append(rows, h)
	}
	if err := errors.Join(rs.Err(), rs.Close()); err != nil {
		return dbErr("refill", err)
	}
	for _, h := range rows {
		r, err := row.Decode(h.doc)
		if err != nil {
			continue
		}
		if p.def.Kind.IsZero() {
			err = c.upsertTyped(ctx, tx, p, h.source, r, r.Fields, false)
		} else {
			err = c.upsertKind(ctx, tx, st, p.def.Kind, h.source, r)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// kindOf returns the kind id a resource row names, zero when absent.
func kindOf(r row.Row) ids.ID[ids.Kind] {
	v, ok := r.Fields[fieldResKind]
	if !ok || v.Kind() == value.KindNull {
		return ids.ID[ids.Kind]{}
	}
	k, err := ids.Parse[ids.Kind](v.String())
	if err != nil {
		return ids.ID[ids.Kind]{}
	}
	return k
}

// quarFingerprint folds a kind's quarantine rules into its table's
// fingerprint (fields sorted by id, so the same rules give the same value).
func quarFingerprint(base string, quar map[string]resquar.Field) string {
	h := sha256.New()
	h.Write([]byte(base))
	for _, id := range slices.Sorted(maps.Keys(quar)) {
		f := quar[id]
		h.Write([]byte("\x00" + id + "\x00" + f.Type + "\x00" + strings.Join(f.Values, "\x01")))
		for _, vid := range slices.Sorted(maps.Keys(f.ValueIDs)) { // OQ-AV: a value rename refills
			h.Write([]byte("\x02" + vid + "=" + f.ValueIDs[vid]))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// current is the state the file holds now, read inside tx, for a write
// that uses the typed tables (devco:D-667).
//
// Why: c.st is the table set this handle last built or checked, and
// another handle on the same file can change that set since: a second
// source opened at the same place in this process (a repo linked with
// `--project org` names the org folder twice), or another lore process
// (two agents at once). A kind row that came or went through that handle
// creates or drops a res_<kind> table this handle still names, and its
// next write failed E_INTERNAL "no such table". When the recorded tables
// differ from c.st, the state is built again from `_rows` and the file
// brought in line (the same work an open does); the caller stores the
// result in c.st once its transaction commits.
func (c *Cache) current(ctx context.Context, tx *sql.Tx) (state, error) {
	have, err := readRecorded(ctx, tx)
	if err != nil {
		return state{}, err
	}
	if sameTables(have, c.st) {
		return c.st, nil
	}
	st, err := c.loadState(ctx, tx)
	if err != nil {
		return state{}, err
	}
	if err := c.syncTables(ctx, tx, st); err != nil {
		return state{}, err
	}
	return st, nil
}

// sameTables reports whether the recorded tables are exactly st's plans,
// each with its fingerprint (initRead's check of a current file).
func sameTables(have map[string]recorded, st state) bool {
	if len(have) != len(st.plans) {
		return false
	}
	for name, p := range st.plans {
		if rec, ok := have[name.String()]; !ok || rec.fingerprint != p.fingerprint {
			return false
		}
	}
	return true
}
