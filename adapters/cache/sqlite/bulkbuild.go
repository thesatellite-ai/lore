package sqlite

import (
	"context"
	"database/sql"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/store"
)

// A cache file filled from nothing (or from a few rows: bulkStart) inside
// a store.BuildSession (the engine's RefreshAll: the first read after the
// cache is gone, lore search rebuild of every store) is filled the way a
// database is loaded in bulk (bug hunt H-294, devco:D-1119):
//
//   - the indexes no step of an Apply reads (every typed table's index on
//     _source and on its ref and declared fields, `_rows` by table) are
//     dropped while the file is still (nearly) empty and built once at the end:
//     keeping five to nine indexes current row by row cost about as much as
//     writing the rows, and building them over the filled table a fraction;
//   - `_rows`' id index goes too: whether another source holds an id is
//     answered from the hashes of the ids the file held when the fill
//     began and the ids it stored since (fillIDs);
//   - the task closure (_task_tree) is computed once at the end from
//     `_task_nodes` (refreshTaskTree), not after each store folder;
//   - `_rows`' triggers are off: the copy of each live row's metadata
//     (_row_meta_src, read only by the row_meta view) is filled once at
//     the end by the statement every open of the file runs (rowMetaSrcDDL),
//     and the change generation (_rows_gen) moves by the number of rows
//     written. The trigger parsed each row's document in SQLite, a fifth
//     of the writer's time.
//
// The indexes an Apply does read stay: a typed table's id index (the
// cited text of ${row:<id>}), `_task_nodes` and row_refs. Everything left for the end is written to tblDeferred in the
// same transaction that dropped it, so a build that never finishes (a
// crash, a cancel) is completed by the next open of the file (initRead
// sees the rows and the write path runs finishDeferred). Until the end a
// reader of the file gets the same answers, only slower; nothing reads
// the closure while the build runs.

// tblDeferred holds the work a bulk fill left for its end: one row per
// index to build (its CREATE statement) and one row named deferredTree
// when the task closure must be computed.
const tblDeferred = "_deferred_build"

// deferredTree names the closure row of tblDeferred, deferredTriggers the
// row of `_rows`' triggers.
const (
	deferredTree     = "task_tree"
	deferredTriggers = "rows_triggers"
)

// rowsTriggers are the triggers on `_rows` a bulk fill drops
// (rowMetaSrcDDL and rowsGenTriggers create them again).
var rowsTriggers = []string{"_row_meta_src_ins", "_row_meta_src_upd", "_row_meta_src_del", "_rows_gen_ins", "_rows_gen_upd", "_rows_gen_del"}

// deferredDDL creates tblDeferred.
const deferredDDL = `CREATE TABLE IF NOT EXISTS "` + tblDeferred + `" (name TEXT PRIMARY KEY NOT NULL, sql TEXT NOT NULL)`

func init() { internalDDL = append(internalDDL, deferredDDL) }

// qDeferredAny reports whether a bulk fill left work in the file.
const qDeferredAny = `SELECT EXISTS (SELECT 1 FROM "` + tblDeferred + `")`

// rowsTblIndex is `_rows`' index by table: nothing in an Apply reads it.
const rowsTblIndex = `CREATE INDEX IF NOT EXISTS "ix__rows_tbl" ON "` + tblRows + `" (tbl)`

// rowsIDIndex is `_rows`' index by id: idHeld reads it, answered during
// a fill by the fill's ids (fillIDs).
const rowsIDIndex = `CREATE INDEX IF NOT EXISTS "ix__rows_id" ON "` + tblRows + `" (id)`

// deferBuild starts a bulk fill of the file in tx: it drops the indexes no
// Apply reads and records them, with the task closure, in tblDeferred.
// The caller has checked that the file holds no row, or only a few.
func deferBuild(ctx context.Context, tx *sql.Tx, st state) error {
	work := map[string]string{`"ix__rows_tbl"`: rowsTblIndex, `"ix__rows_id"`: rowsIDIndex}
	idCol, err := ident(colID)
	if err != nil {
		return err
	}
	for _, name := range st.names() {
		stmts, err := indexStatements(st.plans[name].def)
		if err != nil {
			return err
		}
		for _, s := range stmts {
			if strings.HasSuffix(s, "("+idCol+")") {
				continue // read by the cited text of ${row:<id>} (selectText)
			}
			ix, ok := strings.CutPrefix(s, "CREATE INDEX ")
			if !ok {
				continue
			}
			nq, _, ok := strings.Cut(ix, " ON ")
			if !ok {
				continue
			}
			work[nq] = "CREATE INDEX IF NOT EXISTS " + ix
		}
	}
	for nq, create := range work {
		if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS `+nq); err != nil {
			return dbErr("defer index", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO "`+tblDeferred+`" (name, sql) VALUES (?, ?)`, nq, create); err != nil {
			return dbErr("defer index", err)
		}
	}
	for _, name := range []string{deferredTree, deferredTriggers} {
		if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO "`+tblDeferred+`" (name, sql) VALUES (?, '')`, name); err != nil {
			return dbErr("defer build step", err)
		}
	}
	for _, t := range rowsTriggers {
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS "`+t+`"`); err != nil {
			return dbErr("defer trigger", err)
		}
	}
	// a fill writes a dozen tables' pages at once: SQLite's default 2 MB
	// page cache sent most writes back to the file before the commit
	// (fillCacheSize)
	if _, err := tx.ExecContext(ctx, `PRAGMA cache_size = `+fillCacheSize); err != nil {
		return dbErr("fill page cache", err)
	}
	return nil
}

// fillCacheSize is the page cache of the connection while it fills a file
// (16 MB, in SQLite's negative-KiB form), sideCacheSize the FTS side's
// (ftsside.go, 64 MB); defaultCacheSize SQLite's own. Why 16 MB, not the
// side's 64 (bug hunt H-400, devco:D-1138): the page cache lives outside
// Go's heap, beside the build's soft limit, and 64 MB on the writer put
// ~90 MB on a 126k-row store's first doctor (~650 -> ~550 MB) with no time
// gained there or at 1.26M rows.
const (
	fillCacheSize    = "-16384"
	sideCacheSize    = "-65536"
	defaultCacheSize = "-2000"
)

// recordFillWrites keeps in the file how many `_rows` inserts the fill
// made so far (the triggers row's sql), so whoever completes the fill
// moves the generation by exactly that much.
func recordFillWrites(ctx context.Context, tx *sql.Tx, writes int64) error {
	if _, err := tx.ExecContext(ctx, `UPDATE "`+tblDeferred+`" SET sql = ? WHERE name = ?`, strconv.FormatInt(writes, 10), deferredTriggers); err != nil {
		return dbErr("record fill writes", err)
	}
	return nil
}

// finishDeferred does in tx what a bulk fill left for its end: it builds
// each recorded index (a table dropped since, a kind gone, is skipped),
// computes the task closure, puts `_rows`' triggers back with the
// metadata copy refilled and the generation moved by the fill's recorded
// writes (at least one), then clears tblDeferred.
func finishDeferred(ctx context.Context, tx *sql.Tx) (refill bool, err error) {
	return finishDeferredFrom(ctx, tx, "", nil)
}

// finishDeferredFrom is finishDeferred whose metadata refill reads `_rows`
// through read-only connections to the file at path (rowmetarefill.go);
// "" reads it in tx. Only a transaction that wrote no `_rows` row before
// passes a path: FinishBuild's own. sc is this handle's FTS side, if the
// fill built one (ftsside.go); refill reports FTS tables marked to be
// filled again in place (the caller's next syncTables does it).
func finishDeferredFrom(ctx context.Context, tx *sql.Tx, path string, sc *sideCopy) (refill bool, err error) {
	rs, err := tx.QueryContext(ctx, `SELECT name, sql FROM "`+tblDeferred+`" ORDER BY name`)
	if err != nil {
		if isMissingTable(err) {
			return false, nil
		}
		return false, dbErr("read deferred build", err)
	}
	type item struct{ name, sql string }
	var todo []item
	for rs.Next() {
		var it item
		if err := rs.Scan(&it.name, &it.sql); err != nil {
			_ = rs.Close()
			return false, dbErr("read deferred build", err)
		}
		todo = append(todo, it)
	}
	if err := rs.Err(); err != nil {
		_ = rs.Close()
		return false, dbErr("read deferred build", err)
	}
	_ = rs.Close()
	tree, triggers := false, false
	for _, it := range todo {
		tree = tree || it.name == deferredTree
		triggers = triggers || it.name == deferredTriggers
	}
	// the closure and the metadata refill are read beside the index
	// builds below (finishahead.go, H-400)
	ahead := startFinishAhead(ctx, tx, path, tree, triggers)
	defer ahead.stop()
	var writes int64
	for _, it := range todo {
		switch it.name {
		case deferredTree:
			continue
		case deferredTriggers:
			writes, _ = strconv.ParseInt(it.sql, 10, 64) // "" before the first Apply recorded any
			continue
		case deferredFTSSide:
			if refill, err = finishSide(ctx, tx, it.sql, sc); err != nil {
				return false, err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, it.sql); err != nil && !isMissingTable(err) {
			return false, dbErr("build deferred index", err)
		}
	}
	if tree {
		if err := ahead.taskTree(ctx, tx); err != nil {
			return false, err
		}
	}
	if triggers {
		for _, q := range append(slices.Clone(rowMetaSrcDDL), rowsGenTriggers...) {
			if q == qRowMetaSrcRefill {
				if err := ahead.refill(ctx, tx, path); err != nil {
					return false, err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return false, dbErr("restore row triggers", err)
			}
		}
		if _, err := tx.ExecContext(ctx, qRowsGenAdd, max(writes, 1)); err != nil {
			return false, dbErr("move row generation", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM "`+tblDeferred+`"`); err != nil {
		return false, dbErr("clear deferred build", err)
	}
	if len(todo) > 0 {
		if _, err := tx.ExecContext(ctx, `PRAGMA cache_size = `+defaultCacheSize); err != nil {
			return false, dbErr("fill page cache", err)
		}
	}
	return refill, nil
}

var _ store.BuildFinisher = (*Cache)(nil)

// FinishBuild runs finishDeferred in its own transaction once the
// session's last source is applied (store.BuildSession.Finish).
func (c *Cache) FinishBuild(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.deferring {
		return nil
	}
	if err := c.usable(); err != nil {
		return err
	}
	return c.finishBuildLocked(ctx)
}

// qRowsGenAdd moves the generation by n (rowsGenBump n times).
const qRowsGenAdd = `INSERT INTO "` + tblRowsGen + `" (id, n) VALUES (1, ?) ON CONFLICT (id) DO UPDATE SET n = n + excluded.n`

// finishBuildLocked is FinishBuild with c.mu held.
func (c *Cache) finishBuildLocked(ctx context.Context) error {
	sc, detach := c.endSideAttached(ctx) // ftsside.go: the side's index copied in the transaction below
	defer detach()
	err := c.inTx(ctx, func(tx *sql.Tx) error {
		// its own transaction, which writes no `_rows` row before the
		// refill: the refill may read the file's last commit in parallel
		refill, err := finishDeferredFrom(ctx, tx, c.writes.path, sc)
		if err != nil {
			return err
		}
		if refill { // the side failed: its FTS tables are filled again in place
			st, err := c.current(ctx, tx)
			if err != nil {
				return err
			}
			c.st = st
		} else if sc != nil {
			c.sideCopies++
		}
		c.deferring = false // before the commit, which stamps the file again
		return nil
	})
	if err != nil {
		c.deferring = true // rolled back: the work is still left
		return err
	}
	c.fill = nil
	return nil
}

// dropStamp removes the stamp beside c's file, so the next open reads
// the file fully (a bulk fill is pending).
func (c *Cache) dropStamp() {
	if c.writes.path != "" {
		_ = os.Remove(stampPath(c.writes.path))
	}
	c.stamped = stampedFiles{}
}

// bulkMinRows is the fewest rows an Apply must bring to start a bulk
// fill. Why: dropping and rebuilding every index, the `_rows` triggers and
// the task closure has a fixed cost of tens of milliseconds, so a small
// Apply into an empty file (a store folder with no rows, refreshed by
// every command while it stays empty) paid it on every command and is
// cheaper row by row.
const bulkMinRows = 1000

// bulkStart reports whether this Apply of n rows fills the file inside a
// build session (or continues such a fill), starting the fill when source
// holds no row, the Apply brings at least bulkMinRows rows and the file
// holds at most n rows (seen: the Apply's rawSeen). held is, for a fill
// it starts, the ids the file already holds: they seed the fill's ids, so
// the fill knows every id of the file without a lookup. Why a fill may
// start over a few rows: a cold build's first sources are often small (a
// code repo's own rows, a folder of a few notes) and fill the file before
// the big folders come; the end of the fill rebuilds every index, the
// metadata copy and the closure over the whole file, those rows included.
func (c *Cache) bulkStart(ctx context.Context, tx *sql.Tx, st state, seen *rawSeen, n int) (bulk, started bool, held []string, err error) {
	s := store.BuildSessionOf(ctx)
	if s == nil {
		return false, false, nil, nil
	}
	v, err := dataVersion(ctx, tx)
	if err != nil {
		return false, false, nil, err
	}
	if c.deferring {
		if v == c.fillVersion {
			return true, false, nil, nil
		}
		// another connection wrote the file since the fill's last Apply:
		// the fill's ids no longer tell what the file holds; the Apply
		// completes the fill first and goes on as any other (Apply)
		return false, false, nil, nil
	}
	if seen == nil || !seen.srcEmpty || c.noFresh || (n < bulkMinRows && !c.bulkAny) {
		return false, false, nil, nil
	}
	if !seen.othersEmpty {
		var few bool
		if held, few, err = fileIDs(ctx, tx, n); err != nil || !few {
			return false, false, nil, err
		}
	}
	if err := deferBuild(ctx, tx, st); err != nil {
		return false, false, nil, err
	}
	c.fillVersion = v // kept only if the Apply commits (started)
	return true, true, held, nil
}

// fileIDs is every id the file's _rows holds, when it holds at most most
// rows (few); few is false when it holds more.
func fileIDs(ctx context.Context, tx *sql.Tx, most int) (ids []string, few bool, err error) {
	rs, err := tx.QueryContext(ctx, `SELECT id FROM "`+tblRows+`" LIMIT ?`, most+1)
	if err != nil {
		return nil, false, dbErr("read held ids", err)
	}
	defer func() { _ = rs.Close() }() // read-only rows
	for rs.Next() {
		var id string
		if err := rs.Scan(&id); err != nil {
			return nil, false, dbErr("read held ids", err)
		}
		ids = append(ids, id)
	}
	if err := rs.Err(); err != nil {
		return nil, false, dbErr("read held ids", err)
	}
	return ids, len(ids) <= most, nil
}

// dataVersion is the file's PRAGMA data_version as tx sees it: it changes
// when another connection commits to the file, never for this one's own
// commits (the cache writes through one connection).
func dataVersion(ctx context.Context, tx *sql.Tx) (int64, error) {
	var v int64
	if err := tx.QueryRowContext(ctx, "PRAGMA data_version").Scan(&v); err != nil {
		return 0, dbErr("read data version", err)
	}
	return v, nil
}
