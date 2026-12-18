package sqlite

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
)

// Internal column names of every typed table. They start with an
// underscore or are envelope keys, so no FieldDef can take them
// (row.ValidName / row.ReservedName).
const (
	colID     = row.KeyID
	colSource = "_source"
	colHLC    = row.KeyHLC
)

// auditColumns are the envelope audit keys copied into every typed table.
var auditColumns = []string{row.KeyCreatedAt, row.KeyCreatedBy, row.KeyUpdatedAt, row.KeyUpdatedBy}

// Derived object names.
const (
	ftsPrefix    = "_fts_"
	ftsColPrefix = "f_"
	indexPrefix  = "ix_"
	// indexSep joins a table name and the index's position: the part after
	// the last separator is all digits, so "ix_<table>__<n>" can never
	// collide between two tables, whatever underscores their names hold.
	indexSep = "__"
)

// Join table columns (many-to-many).
const (
	joinFrom = "from_id"
	joinTo   = "to_id"
)

// SQLite declared types (see the affinity table in the package doc).
const (
	sqlText    = "TEXT"
	sqlNumeric = "NUMERIC"
	sqlInteger = "INTEGER"
)

// objType is the closed set of schema objects a plan creates besides its
// table's indexes (which go with the table).
type objType string

const (
	objTable objType = "table"
	objView  objType = "view"
	objJoin  objType = "join" // a join table: a table, listed apart for the lens
	objFTS   objType = "fts"  // an FTS5 virtual table: dropped like a table
)

// dbObject is one created object, recorded in `_tables.objects` so a later
// open can drop exactly what an older definition created.
type dbObject struct {
	Type objType `json:"type"`
	Name string  `json:"name"`
}

// plan is everything one TableDef becomes in the cache.
//
// Invariant: create holds only statements built from validated, quoted
// identifiers; fingerprint changes whenever any of them changes, which is
// what triggers a drop and refill.
type plan struct {
	def         schema.TableDef
	columns     []column // typed table columns in order, internal first
	fts         string   // FTS table name, "" when the def has no FTS fields
	view        string   // stable kind view name, "" for built-ins
	joins       []joinPlan
	create      []string
	sql         tableSQL
	objects     []dbObject
	fingerprint string
	// coveredFingerprint is the fingerprint the same table had while it
	// also built the indexes in covered, and covered their quoted names
	// (bug hunt H-404, devco:D-1147): a file recorded with it holds the
	// same rows and columns, so syncTables drops those indexes and records
	// fingerprint instead of refilling the table. Both empty when nothing
	// is covered.
	coveredFingerprint string
	covered            []string
}

// tableSQL is every statement the cache runs against one typed table,
// built once in planFor from validated, quoted identifiers, so no SQL text
// is ever assembled at a call site or from row data.
type tableSQL struct {
	// insert replaces one typed row: two parameters per column, its value
	// or a number's literal (bindList). ftsInsert adds one FTS row: a
	// single bound parameter, a JSON array with one cell per FTS column
	// (id, _source, then the FTS fields), read back with json_extract.
	insert    string
	ftsInsert string
	// ftsInsertMany adds the FTS rows of a JSON array of ftsInsert's
	// arrays in one statement (the fresh rows of an Apply, freshrow.go).
	ftsInsertMany string
	// deleteID / ftsDeleteID take (source, row id).
	deleteID    string
	ftsDeleteID string
	// clearSource / ftsClearSource take the source; refsClearSource and
	// expandedClearSource take (table name, source).
	clearSource         string
	ftsClearSource      string
	refsClearSource     string
	expandedClearSource string
	// selectText maps a text field to "SELECT field WHERE id = ?" (the
	// first source's copy when two sources hold the id; references are
	// tracked per id, see deleteTyped).
	selectText map[string]string
	// search takes (match, limit) and returns (id, rank, snippet or NULL
	// for a row over snippetMaxChars, FTS rowid).
	search string
	// searchBare is search without the snippet column (devco:D-808): a
	// word's own search only counts which rows hold the word.
	searchBare string
	// big-row snippets (I-6, bigRowSnippet): bigText[i] takes an FTS rowid
	// and returns the row's FTS field i; snipCreate makes the
	// connection's temp FTS table (same columns and tokenizer), snipClear
	// empties it, snipInsert[i] takes (rowid, text) for FTS field i, and
	// snipSearch takes (match) and returns the first chunk's snippet.
	snipCreate, snipClear, snipSearch string
	bigText, snipInsert               []string
	// a bulk fill's side file (ftsside.go): ftsCreate makes the FTS
	// table; typedRowid takes (source, id), typedRowidsOf the source and
	// typedRowidsMany a JSON array of [id, source] pairs (each pair's
	// position and its row's rowid); sideInsertMany takes a JSON array of
	// [rowid, ftsInsert's cells…] and sideDeleteMany a JSON array of
	// rowids.
	ftsCreate, typedRowid, typedRowidsOf, typedRowidsMany string
	sideInsertMany, sideDeleteMany                        string
}

// joinPlan is the cache-only join table of one many-to-many relation
// (decision O11): (from_id, to_id, _source), filled from the owning row's
// list-of-ref field on every upsert. Primary key (_source, from_id, to_id),
// so a list naming one id twice yields one pair and two sources keep their
// own pairs; both id columns are indexed.
type joinPlan struct {
	rel schema.Relation
	// insert takes (source, from id, to id) and ignores a duplicate pair.
	insert string
	// deleteFrom takes (source, from id); clearSource takes the source.
	deleteFrom  string
	clearSource string
}

// column is one typed-table column.
type column struct {
	name  string
	field schema.FieldDef // zero for internal columns
	typ   string
}

// affinity maps a field kind to its declared SQLite type.
func affinity(k value.Kind) (string, error) {
	switch k {
	case value.KindText, value.KindDate, value.KindDateTime, value.KindDuration,
		value.KindIP, value.KindCIDR, value.KindDNS, value.KindURL, value.KindEmail,
		value.KindRef, value.KindSecretRef, value.KindJSON, value.KindList:
		return sqlText, nil
	case value.KindNumber:
		return sqlNumeric, nil
	case value.KindBool:
		return sqlInteger, nil
	case value.KindNull:
		return "", errs.New(errs.InvalidInput, "sqlite cache: a field cannot be of kind null")
	}
	return "", errs.New(errs.InvalidInput, "sqlite cache: unknown field kind "+quoteText(string(k)))
}

// planFor builds the DDL of def. view is the stable view name of a kind
// table ("" for built-ins).
// kindFillVersion is part of every res_<kind> table's fingerprint: bump it
// when the rows a kind table is filled with change, so a cache filled by
// older code refills its kind tables on the next open (cheaper than a
// layoutVersion bump, which rebuilds the whole file). 1: a refill keeps
// only the resources of the table's own kind (devco:D-794: before, a
// refill after a field add, a migrate or an adopt copied every resource of
// the store into every kind table).
const kindFillVersion = 1

func planFor(def schema.TableDef, view string) (plan, error) {
	if def.Name == schema.TableResources && len(def.FTS) == 0 {
		def = resourceFTSDef(def)
	}
	def = metaFTSDef(def)
	p := plan{def: def, view: view}
	tq, err := ident(def.Name.String())
	if err != nil {
		return plan{}, err
	}
	p.columns = []column{{name: colID, typ: sqlText}, {name: colSource, typ: sqlText}, {name: colHLC, typ: sqlText}}
	for _, a := range auditColumns {
		p.columns = append(p.columns, column{name: a, typ: sqlText})
	}
	for _, f := range def.Fields {
		typ, kindErr := affinity(f.Kind)
		if kindErr != nil {
			return plan{}, kindErr
		}
		p.columns = append(p.columns, column{name: f.Name, field: f, typ: typ})
	}
	defs := make([]string, 0, len(p.columns))
	quoted := make([]string, 0, len(p.columns))
	for _, c := range p.columns {
		cq, colErr := ident(c.name)
		if colErr != nil {
			return plan{}, colErr
		}
		quoted = append(quoted, cq)
		d := cq + " " + c.typ
		switch c.name {
		case colID, colSource, colHLC:
			d += " NOT NULL"
		}
		defs = append(defs, d)
	}
	// The key is (_source, id), not id: one file may hold several sources
	// (the combined cache of CFG3), and an id held by two of them must stay
	// two rows so a reader can report E_AMBIGUOUS_ID instead of silently
	// showing whichever source applied last.
	defs = append(defs, `PRIMARY KEY ("`+colSource+`", "`+colID+`")`)
	p.create = append(p.create, "CREATE TABLE "+tq+" ("+strings.Join(defs, ", ")+")")
	// An upsert, not INSERT OR REPLACE: REPLACE deletes the old row and
	// gives the new one another rowid, and the FTS row of a typed row is
	// keyed by that rowid (addFTS), so the rowid of (_source, id) must stay
	// the same for as long as the row is in the cache.
	sets := make([]string, 0, len(quoted))
	for i, c := range p.columns {
		if c.name != colID && c.name != colSource {
			sets = append(sets, quoted[i]+" = excluded."+quoted[i])
		}
	}
	p.sql.insert = "INSERT INTO " + tq + " (" + strings.Join(quoted, ", ") + ") VALUES (" + bindList(len(quoted)) + `) ON CONFLICT ("` + colSource + `", "` + colID + `") DO UPDATE SET ` + strings.Join(sets, ", ")
	p.sql.deleteID = "DELETE FROM " + tq + ` WHERE "` + colSource + `" = ? AND "` + colID + `" = ?`
	p.sql.clearSource = "DELETE FROM " + tq + ` WHERE "` + colSource + `" = ?`
	bySource := ` WHERE entity_table = ? AND entity_id IN (SELECT "` + colID + `" FROM ` + tq + ` WHERE "` + colSource + `" = ?)`
	p.sql.refsClearSource = `DELETE FROM "` + tblRefs + `"` + bySource
	p.sql.expandedClearSource = `DELETE FROM "` + tblExpanded + `"` + bySource
	p.sql.selectText = map[string]string{}
	for i, c := range p.columns {
		if c.field.Kind == value.KindText {
			p.sql.selectText[c.name] = "SELECT " + quoted[i] + " FROM " + tq + ` WHERE "` + colID + `" = ? ORDER BY "` + colSource + `" LIMIT 1`
		}
	}
	p.objects = append(p.objects, dbObject{Type: objTable, Name: def.Name.String()})

	idx, err := indexPlan(def)
	if err != nil {
		return plan{}, err
	}
	// withCovered is p.create as code before H-404 built it: the covered
	// indexes in their places (coveredFingerprint below).
	withCovered := slices.Clone(p.create)
	for _, ix := range idx {
		withCovered = append(withCovered, ix.create)
		if ix.covered {
			p.covered = append(p.covered, ix.name)
			continue
		}
		p.create = append(p.create, ix.create)
	}
	tail := len(p.create)

	if err := p.addFTS(); err != nil {
		return plan{}, err
	}
	if err := p.addJoins(); err != nil {
		return plan{}, err
	}
	if view != "" {
		vq, err := ident(view)
		if err != nil {
			return plan{}, err
		}
		p.create = append(p.create, "CREATE VIEW "+vq+" AS SELECT * FROM "+tq)
		p.objects = append(p.objects, dbObject{Type: objView, Name: view})
	}
	// A kind field turning sensitive must refill the kind table, because
	// that refill (upsertKind → indexResource) is what drops its values
	// from the resources full-text index (RES 3.12: sensitive values are
	// never indexed); the DDL alone does not change.
	var sensitive []string
	for _, f := range def.Fields {
		if f.Sensitive {
			sensitive = append(sensitive, f.Name)
		}
	}
	p.fingerprint = planFingerprint(def, p.create, sensitive)
	if len(p.covered) > 0 {
		p.coveredFingerprint = planFingerprint(def, append(withCovered, p.create[tail:]...), sensitive)
	}
	return p, nil
}

// planFingerprint hashes a typed table's DDL with what else decides its
// rows (the layout, its sensitive fields, a kind table's fill version).
func planFingerprint(def schema.TableDef, create, sensitive []string) string {
	stamp := "layout " + strconv.Itoa(layoutVersion) + "\n" + strings.Join(create, ";\n") + "\nsensitive " + strings.Join(sensitive, ",")
	if !def.Kind.IsZero() {
		stamp += "\nkindfill " + strconv.Itoa(kindFillVersion)
	}
	sum := sha256.Sum256([]byte(stamp))
	return hex.EncodeToString(sum[:])
}

// indexStmt is one index of a typed table: its quoted name, its CREATE
// statement and whether a longer index makes it redundant (covered).
type indexStmt struct {
	name    string
	create  string
	covered bool
}

// indexStatements returns the CREATE INDEX statements a typed table of def
// gets (indexPlan's indexes that no other one covers).
func indexStatements(def schema.TableDef) ([]string, error) {
	idx, err := indexPlan(def)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(idx))
	for _, ix := range idx {
		if !ix.covered {
			out = append(out, ix.create)
		}
	}
	return out, nil
}

// indexPlan returns every index of def's typed table: its declared indexes
// (never UNIQUE, see the package doc), one per ref field, one per
// polymorphic (type, id) pair and one on _source (Rebuild deletes by it).
// Duplicate field lists are listed once. An index is named by its place
// in this list, so dropping a covered one renames no other.
//
// Covered (bug hunt H-404, devco:D-1147): an index whose fields are the
// leading fields of the primary key ("_source", "id") or of another, longer
// index answers no lookup, range or order the longer one does not, and
// costs its build (~0.2-0.7 s each at a million rows) and every write; so
// _source, project_id beside (project_id, repo_id), kind beside (kind,
// name) and the like are not built. The id index is always built: a bulk
// fill keeps it while it defers every other index (bulkbuild.go), so a
// longer index starting with id would be missing exactly when id is read.
func indexPlan(def schema.TableDef) ([]indexStmt, error) {
	var lists [][]string
	add := func(fields ...string) {
		for _, l := range lists {
			if slices.Equal(l, fields) {
				return
			}
		}
		lists = append(lists, fields)
	}
	add(colSource)
	add(colID)
	for _, ix := range def.Indexes {
		add(ix.Fields...)
	}
	for _, f := range def.Fields {
		if f.Kind == value.KindRef {
			add(f.Name)
		}
	}
	for _, rel := range def.Relations {
		switch rel.Kind {
		case schema.Polymorphic:
			add(rel.TypeField, rel.Field)
		case schema.BelongsTo, schema.Self:
			add(rel.Field)
		case schema.HasMany, schema.ManyToMany:
			// HasMany's field lives on the target (indexed there as a ref
			// field); ManyToMany is indexed in its join table.
		}
	}
	tq, err := ident(def.Name.String())
	if err != nil {
		return nil, err
	}
	out := make([]indexStmt, 0, len(lists))
	for n, l := range lists {
		cols := make([]string, len(l))
		for i, f := range l {
			if cols[i], err = ident(f); err != nil {
				return nil, err
			}
		}
		nq, err := ident(indexPrefix + def.Name.String() + indexSep + strconv.Itoa(n))
		if err != nil {
			return nil, err
		}
		out = append(out, indexStmt{
			name:    nq,
			create:  "CREATE INDEX " + nq + " ON " + tq + " (" + strings.Join(cols, ", ") + ")",
			covered: coveredIndex(l, lists),
		})
	}
	return out, nil
}

// primaryKey is the primary key of every typed table (planFor): SQLite
// keeps it as a unique index, so it serves lookups by its leading fields.
var primaryKey = []string{colSource, colID}

// coveredIndex reports whether an index on fields is redundant: its fields
// lead the primary key or a longer index of lists (indexPlan). Never the
// id index (see indexPlan).
func coveredIndex(fields []string, lists [][]string) bool {
	if slices.Equal(fields, []string{colID}) {
		return false
	}
	if len(fields) <= len(primaryKey) && slices.Equal(fields, primaryKey[:len(fields)]) {
		return true
	}
	for _, l := range lists {
		if len(l) > len(fields) && slices.Equal(fields, l[:len(fields)]) {
			return true
		}
	}
	return false
}

// FTS settings, v0.1.17 parity (saas/pkg/aicoder/fts5): porter stemming
// over unicode61 with diacritics folded ("running" finds "run", "cafe"
// finds "café"), and the snippet v0.1.17 printed: matches in <b>…</b>,
// "..." where text is cut, about 32 tokens. The tokenizer also keeps
// symbols (category So: emoji) and the skin-tone modifiers as token
// characters, so an emoji is found (I-5; ftsseg.go makes each one, and
// each CJK character, a token of its own). Changing it changes every FTS
// table's DDL and so its fingerprint: an older cache is refilled.
const (
	ftsTokenizer    = "porter unicode61 remove_diacritics 2 categories ''L* N* Co So'' tokenchars ''\U0001F3FB\U0001F3FC\U0001F3FD\U0001F3FE\U0001F3FF''"
	snippetOpen     = "<b>"
	snippetClose    = "</b>"
	snippetEllipsis = "..."
	snippetTokens   = 32
	// snippetMaxChars is the largest row (characters over all its
	// full-text fields) whose snippet FTS5's snippet() makes over the whole
	// row; a larger row's snippet comes from snippetChunk-sized chunks
	// (I-6: snippet() over 1 MB took seconds, over 64K about 10 ms).
	snippetMaxChars = 64 << 10
	snippetChunk    = 4 << 10
	// snipPrefix names the per-connection temp FTS table of big-row
	// snippets (never in the cache file).
	snipPrefix = "_snip_"
)

// typedRowidCol names a typed table's rowid in the FTS statements (addFTS).
const typedRowidCol = "_rowid_"

// addFTS adds the FTS5 table of p's FTS fields.
func (p *plan) addFTS() error {
	if len(p.def.FTS) == 0 {
		return nil
	}
	p.fts = ftsPrefix + p.def.Name.String()
	fq, err := ident(p.fts)
	if err != nil {
		return err
	}
	cols := []string{`"` + colID + `" UNINDEXED`, `"` + colSource + `" UNINDEXED`}
	names := []string{`"` + colID + `"`, `"` + colSource + `"`}
	// bm25 takes one weight per column, the UNINDEXED id and _source too
	// (they never match, so 0).
	weights := []string{"0", "0"}
	for _, f := range p.def.FTS {
		weights = append(weights, strconv.FormatFloat(p.def.FTSWeightOf(f), 'g', -1, 64))
		cq, err := ident(ftsColPrefix + f)
		if err != nil {
			return err
		}
		cols = append(cols, cq)
		names = append(names, cq)
	}
	p.sql.ftsCreate = "CREATE VIRTUAL TABLE " + fq + " USING fts5(" + strings.Join(cols, ", ") + ", tokenize='" + ftsTokenizer + "')"
	p.create = append(p.create, p.sql.ftsCreate)
	// The FTS row of a typed row has that row's rowid, so one row's FTS
	// entry is found through the typed table's primary key. A lookup by the
	// UNINDEXED id and _source columns scans (and reads) the whole FTS
	// table: once per applied row, a full refresh of 5,000 rows took
	// minutes. Each statement runs while the typed row is still there
	// (upsertFTS after the upsert, deleteTyped and clearSource before the
	// typed delete).
	tq, err := ident(p.def.Name.String())
	if err != nil {
		return err
	}
	// The typed table's rowid is read as _rowid_: a field may be named
	// rowid or oid (sqlWords in ddl_test), which shadows those spellings,
	// and no field name starts with "_" (row.ValidName). The FTS table's
	// own columns are id, _source and f_<field>, so its rowid is plain.
	typedRowid := `SELECT ` + typedRowidCol + ` FROM ` + tq + ` WHERE "` + colSource + `" = ? AND "` + colID + `" = ?`
	p.sql.ftsDeleteID = "DELETE FROM " + fq + " WHERE rowid = (" + typedRowid + ")"
	p.sql.ftsClearSource = "DELETE FROM " + fq + ` WHERE rowid IN (SELECT ` + typedRowidCol + ` FROM ` + tq + ` WHERE "` + colSource + `" = ?)`
	rank := "bm25(" + fq + ", " + strings.Join(weights, ", ") + ")"
	// devco:D-979 (bug hunt H-238): rows with one bm25 are ordered by id,
	// not by the order they went into the cache (an edit or a sync
	// re-inserts a row, a rebuilt cache writes them in file order), so a
	// search, and the ask that prints its rows, answer the same each run
	// and the LIMIT cuts the same rows
	// I-6: FTS5's snippet() and highlight() cost about (matches in the row)
	// x (tokens in the row), so a 1 MB body holding the word thousands of
	// times took seconds per search. A row whose full-text fields are longer
	// than snippetMaxChars gets no snippet() here; bigRowSnippet makes its
	// snippet from small chunks of the text in a temp FTS table.
	var lens, fcols []string
	for _, f := range p.def.FTS {
		lens = append(lens, `length(coalesce("`+ftsColPrefix+f+`", ''))`)
		fcols = append(fcols, `"`+ftsColPrefix+f+`"`)
	}
	snip := func(table string) string {
		return "snippet(" + table + ", -1, '" + snippetOpen + "', '" + snippetClose + "', '" + snippetEllipsis + "', " + strconv.Itoa(snippetTokens) + ")"
	}
	small := "(" + strings.Join(lens, " + ") + ") <= " + strconv.Itoa(snippetMaxChars)
	p.sql.search = `SELECT "` + colID + `", ` + rank + ", CASE WHEN " + small + " THEN " + snip(fq) + " END, rowid FROM " + fq +
		" WHERE " + fq + " MATCH ? ORDER BY " + rank + `, "` + colID + `" LIMIT ?`
	p.sql.searchBare = `SELECT "` + colID + `", ` + rank + ", NULL, rowid FROM " + fq +
		" WHERE " + fq + " MATCH ? ORDER BY " + rank + `, "` + colID + `" LIMIT ?`
	p.sql.bigText = make([]string, len(fcols))
	for i, fc := range fcols {
		p.sql.bigText[i] = "SELECT " + fc + " FROM " + fq + " WHERE rowid = ?"
	}
	sq, err := ident(snipPrefix + p.def.Name.String())
	if err != nil {
		return err
	}
	p.sql.snipCreate = "CREATE VIRTUAL TABLE IF NOT EXISTS temp." + sq + " USING fts5(" + strings.Join(cols, ", ") + ", tokenize='" + ftsTokenizer + "')"
	p.sql.snipClear = "DELETE FROM temp." + sq
	p.sql.snipInsert = make([]string, len(fcols))
	for i, fc := range fcols {
		p.sql.snipInsert[i] = "INSERT INTO temp." + sq + " (rowid, " + fc + ") VALUES (?, ?)"
	}
	p.sql.snipSearch = "SELECT " + snip(sq) + " FROM temp." + sq + " WHERE " + sq + " MATCH ? ORDER BY rowid LIMIT 1"
	p.sql.ftsInsert = "INSERT INTO " + fq + " (rowid, " + strings.Join(names, ", ") + ") SELECT t." + typedRowidCol + ", " + extractList(len(names)) +
		" FROM " + tq + ` AS t WHERE t."` + colSource + `" = json_extract(?1, '$[1]') AND t."` + colID + `" = json_extract(?1, '$[0]')`
	many := make([]string, len(names))
	for i := range names {
		many[i] = "json_extract(j.value, '$[" + strconv.Itoa(i) + "]')"
	}
	// jsonb_each (bug hunt H-394, devco:D-1132): each row's array stays in
	// SQLite's binary form for the json_extract calls on it; json_each gave
	// it back as text, parsed again per row (a third of the FTS batch's JSON
	// work); the cells read the same
	p.sql.ftsInsertMany = "INSERT INTO " + fq + " (rowid, " + strings.Join(names, ", ") + ") SELECT t." + typedRowidCol + ", " + strings.Join(many, ", ") +
		" FROM jsonb_each(?1) AS j JOIN " + tq + ` AS t ON t."` + colSource + `" = json_extract(j.value, '$[1]') AND t."` + colID + `" = json_extract(j.value, '$[0]')`
	// a bulk fill's side file (ftsside.go, devco:D-1134): the typed rowids
	// the statements above read, read on their own, and the FTS writes
	// with the rowid given
	p.sql.typedRowid = `SELECT ` + typedRowidCol + ` FROM ` + tq + ` WHERE "` + colSource + `" = ? AND "` + colID + `" = ?`
	p.sql.typedRowidsOf = `SELECT ` + typedRowidCol + ` FROM ` + tq + ` WHERE "` + colSource + `" = ?`
	p.sql.typedRowidsMany = `SELECT j.key, t.` + typedRowidCol + ` FROM json_each(?1) AS j JOIN ` + tq + ` AS t ON t."` + colSource + `" = json_extract(j.value, '$[1]') AND t."` + colID + `" = json_extract(j.value, '$[0]') ORDER BY j.key`
	side := make([]string, len(names))
	for i := range names {
		side[i] = "json_extract(j.value, '$[" + strconv.Itoa(i+1) + "]')"
	}
	p.sql.sideInsertMany = "INSERT INTO " + fq + " (rowid, " + strings.Join(names, ", ") + ") SELECT json_extract(j.value, '$[0]'), " + strings.Join(side, ", ") + " FROM jsonb_each(?1) AS j"
	p.sql.sideDeleteMany = "DELETE FROM " + fq + " WHERE rowid IN (SELECT value FROM json_each(?1))"
	p.objects = append(p.objects, dbObject{Type: objFTS, Name: p.fts})
	return nil
}

// addJoins adds the cache-only join table of every many-to-many relation
// (see joinPlan) with an index on each id column.
func (p *plan) addJoins() error {
	for _, rel := range p.def.Relations {
		if rel.Kind != schema.ManyToMany {
			continue
		}
		name := rel.JoinTable.String()
		jq, err := ident(name)
		if err != nil {
			return err
		}
		p.create = append(p.create,
			"CREATE TABLE "+jq+` ("`+joinFrom+`" TEXT NOT NULL, "`+joinTo+`" TEXT NOT NULL, "`+colSource+`" TEXT NOT NULL, PRIMARY KEY ("`+colSource+`", "`+joinFrom+`", "`+joinTo+`"))`)
		for n, c := range []string{joinFrom, joinTo} {
			nq, err := ident(indexPrefix + name + indexSep + strconv.Itoa(n))
			if err != nil {
				return err
			}
			p.create = append(p.create, "CREATE INDEX "+nq+" ON "+jq+` ("`+c+`")`)
		}
		p.joins = append(p.joins, joinPlan{
			rel:         rel,
			insert:      "INSERT OR IGNORE INTO " + jq + ` ("` + colSource + `", "` + joinFrom + `", "` + joinTo + `") VALUES (?, ?, ?)`,
			deleteFrom:  "DELETE FROM " + jq + ` WHERE "` + colSource + `" = ? AND "` + joinFrom + `" = ?`,
			clearSource: "DELETE FROM " + jq + ` WHERE "` + colSource + `" = ?`,
		})
		p.objects = append(p.objects, dbObject{Type: objJoin, Name: name})
	}
	return nil
}

// dropStatement returns the DROP of one recorded object (indexes go with
// their table).
func dropStatement(o dbObject) (string, error) {
	q, err := ident(o.Name)
	if err != nil {
		return "", err
	}
	switch o.Type {
	case objView:
		return "DROP VIEW IF EXISTS " + q, nil
	case objTable, objJoin, objFTS:
		return "DROP TABLE IF EXISTS " + q, nil
	}
	return "", errs.New(errs.DBCorrupt, "sqlite cache: unknown object type "+quoteText(string(o.Type)))
}

// Resource full text (RESOURCES 3.12, R8): the `resources` table gets an
// FTS table over its name plus two cache-only columns, the kind's name and
// the resource's non-sensitive field values (indexResource fills them).
// The schema declares no FTS for resources because the values live inside
// the `fields` object, which only the cache unpacks.
const (
	ftsResKind   = "kind_name"
	ftsResValues = "field_values"
	// ftsWeightResValues ranks a value hit between the name (4) and the
	// kind word (1), like the meta column's weight 2 (METADATA 3.17).
	ftsWeightResValues = 2
)

// resourceFTSDef is def (the resources table) with its full-text columns.
func resourceFTSDef(def schema.TableDef) schema.TableDef {
	def.FTS = []string{fieldName, ftsResKind, ftsResValues}
	def.FTSWeights = map[string]float64{ftsResValues: ftsWeightResValues}
	return def
}

// metaFTSDef is def with the meta column (METADATA 3.17 step 1) added to
// its full-text fields, weight 2; a def without full text is unchanged.
// The slices and map are copied: def is shared with the registry.
func metaFTSDef(def schema.TableDef) schema.TableDef {
	if len(def.FTS) == 0 || slices.Contains(def.FTS, ftsMeta) {
		return def
	}
	def.FTS = append(slices.Clone(def.FTS), ftsMeta)
	w := make(map[string]float64, len(def.FTSWeights)+1)
	for k, v := range def.FTSWeights {
		w[k] = v
	}
	w[ftsMeta] = ftsWeightMeta
	def.FTSWeights = w
	return def
}
