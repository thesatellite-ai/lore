package sqlite

// ftsside.go — a bulk fill's full-text index built beside the cache file,
// on its own connection, while the one cache writer applies the rows (bug
// hunt H-396, devco:D-1134).
//
// Why: a cache file has one writer. Filling it from nothing (the first
// lore doctor after the cache was emptied) applied ~1.26M rows of a big
// store on that one writer for ~100 s, ~3 of 8 cores busy, and about two
// fifths of its work was SQLite tokenizing the rows into the FTS5 tables.
// FTS5 keeps a table's index in plain shadow tables (<fts>_data, _idx,
// _content, _docsize, _config): an index built in another file and copied
// row for row into an empty table of the same definition answers the same
// as one built in place. So while a fill runs, every write to an FTS table
// that was empty when the fill began goes to a side file instead:
//
//	cache writer (one connection)        side builder (its own file, goroutine)
//	─────────────────────────────        ──────────────────────────────────────
//	typed row upserted
//	FTS row: its typed rowid read  ───▶  INSERT INTO <fts> (rowid, …)
//	FTS delete: its rowid read     ───▶  DELETE FROM <fts> WHERE rowid = …
//	Apply commits / rolls back     ───▶  COMMIT / ROLLBACK (one side
//	                                     transaction per Apply)
//	FinishBuild: side closed, ATTACHed, every routed table's shadow
//	tables replaced by the side's, in the transaction that ends the fill
//
// The writer sends the same FTS statements it would have run, in the same
// order, with each typed rowid read at the moment the statement would have
// read it: the side table ends exactly as the cache's own would have.
// Nothing else reads or writes a routed FTS table during the fill: a table
// the fill drops (syncTables) stops being routed and is refilled in place.
//
// The fill records the routed tables in tblDeferred (deferredFTSSide).
// Whoever completes a fill without this handle's side (a crash, another
// process that wrote the file in between) cannot trust the cache's FTS
// tables: their typed tables are marked changed (empty fingerprint) and
// refilled from `_rows` by the next syncTables, as a changed definition
// is. A side that failed is handled the same way.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/thesatellite-ai/lore/logic/fileuri"
	"github.com/thesatellite-ai/lore/model/errs"
)

// deferredFTSSide names the tblDeferred row of a fill whose FTS tables are
// built on a side file; its sql is the JSON list of their typed tables.
const deferredFTSSide = "fts_side"

// ftsSideSuffix is the side file's name after the cache file's.
const ftsSideSuffix = ".fts-side"

// ftsSideAlias is the side file's schema name while FinishBuild copies it.
const ftsSideAlias = "lore_fts_side"

// ftsShadows are the shadow tables of an FTS5 table (default options).
var ftsShadows = []string{"_data", "_idx", "_content", "_docsize", "_config"}

// ftsSideDepth is how many statements the writer may be ahead of the side
// builder: each holds up to ftsBatch rows' text. With four the writer
// waited ~5 s for the builder during a 1.26M-row fill, whose work comes
// in bursts (a store's batches at the end of its Apply).
const ftsSideDepth = 16

// ftsSide is one fill's side file and its builder.
type ftsSide struct {
	path string
	db   *sql.DB
	conn *sql.Conn
	// routed are the FTS tables whose writes go to the side, by FTS table
	// name, to their typed table's name; creates their CREATE statements
	routed  map[string]string
	creates map[string]string
	ops     chan sideOp
	done    chan struct{}
	mu      sync.Mutex
	err     error // the builder's first failure
	// open: the current Apply opened a side transaction
	open bool
}

// sideOp is one statement for the side builder with its one argument, a
// JSON text ("": none).
type sideOp struct {
	q, arg string
}

// newFTSSide starts a side file beside the cache file path for the FTS
// tables of plans that hold no row yet (in tx, the fill's first Apply).
// nil when no table qualifies, or when the side cannot be made (the fill
// then indexes in place, as before).
func newFTSSide(ctx context.Context, tx *sql.Tx, path string, plans []plan) *ftsSide {
	if path == "" {
		return nil
	}
	routed, made := map[string]string{}, map[string]string{}
	var creates []string
	for _, p := range plans {
		if p.fts == "" || p.sql.ftsCreate == "" {
			continue
		}
		fq, err := ident(p.fts)
		if err != nil {
			continue
		}
		var one int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM `+fq+` LIMIT 1`).Scan(&one)
		if !errors.Is(err, sql.ErrNoRows) {
			continue // holds rows, or unreadable: indexed in place
		}
		routed[p.fts] = p.def.Name.String()
		made[p.fts] = p.sql.ftsCreate
		creates = append(creates, p.sql.ftsCreate)
	}
	if len(routed) == 0 {
		return nil
	}
	side := &ftsSide{path: path + ftsSideSuffix, routed: routed, creates: made, ops: make(chan sideOp, ftsSideDepth), done: make(chan struct{})}
	removeSideFiles(side.path) // a crashed fill's
	if err := side.start(ctx, creates); err != nil {
		removeSideFiles(side.path)
		return nil
	}
	return side
}

// start opens the side file, creates the routed tables and starts the
// builder.
func (s *ftsSide) start(ctx context.Context, creates []string) error {
	abs, err := filepath.Abs(s.path)
	if err != nil {
		return err
	}
	q := "_pragma=journal_mode(MEMORY)&_pragma=synchronous(OFF)&_pragma=cache_size(" + sideCacheSize + ")"
	if !tempUsable() {
		q += "&_pragma=temp_store(MEMORY)"
	}
	db, err := sql.Open(driverName, fileuri.URL(abs, q))
	if err != nil {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		return err
	}
	for _, c := range creates {
		if _, err := conn.ExecContext(ctx, c); err != nil {
			_ = conn.Close()
			_ = db.Close()
			return err
		}
	}
	s.db, s.conn = db, conn
	go s.build()
	return nil
}

// build runs the side's statements in order until ops closes. After a
// failure it runs none: the fill's FTS tables are then refilled in place
// (see the file comment).
func (s *ftsSide) build() {
	defer close(s.done)
	ctx := context.Background() // the writer's own context ends the writer's transaction, not the side's order
	for op := range s.ops {
		if s.failed() != nil {
			continue
		}
		var err error
		if op.arg == "" {
			_, err = s.conn.ExecContext(ctx, op.q)
		} else {
			_, err = s.conn.ExecContext(ctx, op.q, op.arg)
		}
		if err != nil {
			s.mu.Lock()
			s.err = dbErr("fts side", err)
			s.mu.Unlock()
		}
	}
}

// failed is the builder's first failure.
func (s *ftsSide) failed() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// send queues one statement for the builder (blocks while it is
// ftsSideDepth statements behind).
func (s *ftsSide) send(q, arg string) {
	s.ops <- sideOp{q: q, arg: arg}
}

// routes reports whether the writes of FTS table fts go to the side.
func (s *ftsSide) routes(fts string) bool {
	if s == nil {
		return false
	}
	_, ok := s.routed[fts]
	return ok
}

// unroute stops sending fts's writes to the side: the fill drops the table
// (syncTables) and fills it again in place.
func (s *ftsSide) unroute(fts string) {
	if s != nil {
		delete(s.routed, fts)
	}
}

// begin opens the side transaction of the cache transaction that sends
// it a statement.
func (s *ftsSide) begin() {
	if !s.open {
		s.send("BEGIN", "")
		s.open = true
	}
}

// end commits (ok) or rolls back the side transaction, as the cache
// transaction it belongs to did (inTx).
func (s *ftsSide) end(ok bool) {
	if s == nil || !s.open {
		return
	}
	s.open = false
	if ok {
		s.send("COMMIT", "")
		return
	}
	s.send("ROLLBACK", "")
}

// close waits for the builder and closes the side file; its error is the
// builder's first failure.
func (s *ftsSide) close() error {
	if s.open {
		s.end(false)
	}
	close(s.ops)
	<-s.done
	err := s.failed()
	if s.conn != nil {
		err = errors.Join(err, s.conn.Close())
	}
	if s.db != nil {
		err = errors.Join(err, s.db.Close())
	}
	return err
}

// discard closes the side and removes its file.
func (s *ftsSide) discard() {
	_ = s.close()
	removeSideFiles(s.path)
}

// removeSideFiles removes a side file and its journal.
func removeSideFiles(p string) {
	for _, suf := range []string{"", "-journal", "-wal", "-shm"} {
		_ = os.Remove(p + suf) // absent is the usual case
	}
}

// setTxSide sends tx's writes of s's routed FTS tables to s (nil: in
// place).
func setTxSide(tx *sql.Tx, s *ftsSide) {
	if v, ok := openTxs.Load(tx); ok {
		v.(*txStmts).side = s
	}
}

// sideOf is the side tx's FTS writes go to (nil: in place).
func sideOf(tx *sql.Tx) *ftsSide {
	v, ok := openTxs.Load(tx)
	if !ok {
		return nil
	}
	return v.(*txStmts).side
}

// recordSide notes the routed tables in tblDeferred (in the fill's first
// transaction), so a fill completed without this side refills them.
func recordSide(ctx context.Context, tx *sql.Tx, s *ftsSide) error {
	tables := make([]string, 0, len(s.routed))
	for _, t := range s.routed {
		tables = append(tables, t)
	}
	slices.Sort(tables)
	raw, err := json.Marshal(tables)
	if err != nil {
		return errs.Wrap(errs.Internal, "sqlite cache: encode fts side", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO "`+tblDeferred+`" (name, sql) VALUES (?, ?)`, deferredFTSSide, string(raw)); err != nil {
		return dbErr("defer fts", err)
	}
	return nil
}

// ftsDelete removes source's id from p's FTS table: in place, or (a routed
// table) its typed rowid read now and the delete sent to the side.
func ftsDelete(ctx context.Context, tx *sql.Tx, p plan, source, id string) error {
	s := sideOf(tx)
	if !s.routes(p.fts) {
		if _, err := txExec(ctx, tx, p.sql.ftsDeleteID, source, id); err != nil {
			return dbErr("fts delete", err)
		}
		return nil
	}
	var rowid int64
	err := txQueryRow(ctx, tx, p.sql.typedRowid, source, id).Scan(&rowid)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil // no typed row: the delete would find no entry
	case err != nil:
		return dbErr("fts delete", err)
	}
	s.begin()
	s.send(p.sql.sideDeleteMany, "["+strconv.FormatInt(rowid, 10)+"]")
	return nil
}

// ftsClear removes every FTS entry of source's rows of p (clearSource).
func ftsClear(ctx context.Context, tx *sql.Tx, p plan, source string) error {
	s := sideOf(tx)
	if !s.routes(p.fts) {
		if _, err := txExec(ctx, tx, p.sql.ftsClearSource, source); err != nil {
			return dbErr("clear fts", err)
		}
		return nil
	}
	rs, err := txQuery(ctx, tx, p.sql.typedRowidsOf, source)
	if err != nil {
		return dbErr("clear fts", err)
	}
	var b strings.Builder
	b.WriteByte('[')
	n := 0
	for rs.Next() {
		var rowid int64
		if err := rs.Scan(&rowid); err != nil {
			return errors.Join(dbErr("clear fts", err), rs.Close())
		}
		if n > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(rowid, 10))
		n++
	}
	if err := errors.Join(rs.Err(), rs.Close()); err != nil {
		return dbErr("clear fts", err)
	}
	if n > 0 {
		b.WriteByte(']')
		s.begin()
		s.send(p.sql.sideDeleteMany, b.String())
	}
	return nil
}

// ftsRow is one FTS row to add: its source and id, and ftsInsert's cells
// (id, _source, then the fields) as a JSON array.
type ftsRow struct {
	source, id string
	cells      []byte
}

// ftsInsertOne adds one FTS row (ftsInsert).
func ftsInsertOne(ctx context.Context, tx *sql.Tx, p plan, source, id string, cells []byte) error {
	if !sideOf(tx).routes(p.fts) {
		if _, err := txExec(ctx, tx, p.sql.ftsInsert, string(cells)); err != nil {
			return dbErr("fts insert", err)
		}
		return nil
	}
	return ftsInsertRows(ctx, tx, p, []ftsRow{{source: source, id: id, cells: cells}})
}

// ftsInsertRows adds FTS rows: in place one statement (ftsInsertMany);
// routed, the typed rowids are read now (that statement's own join) and
// the rows sent to the side with them.
func ftsInsertRows(ctx context.Context, tx *sql.Tx, p plan, rows []ftsRow) error {
	s := sideOf(tx)
	if !s.routes(p.fts) {
		cells := make([][]byte, len(rows))
		for i, r := range rows {
			cells[i] = r.cells
		}
		if _, err := txExec(ctx, tx, p.sql.ftsInsertMany, string(joinCells(cells))); err != nil {
			return dbErr("fts insert", err)
		}
		return nil
	}
	pairs := make([][2]string, len(rows))
	for i, r := range rows {
		pairs[i] = [2]string{r.id, r.source}
	}
	raw, err := json.Marshal(pairs)
	if err != nil {
		return errs.Wrap(errs.Internal, "sqlite cache: encode fts keys", err)
	}
	rs, err := txQuery(ctx, tx, p.sql.typedRowidsMany, string(raw))
	if err != nil {
		return dbErr("fts insert", err)
	}
	var b strings.Builder
	b.WriteByte('[')
	n := 0
	for rs.Next() {
		var at, rowid int64
		if err := rs.Scan(&at, &rowid); err != nil {
			return errors.Join(dbErr("fts insert", err), rs.Close())
		}
		if at < 0 || int(at) >= len(rows) {
			continue
		}
		if n > 0 {
			b.WriteByte(',')
		}
		// [rowid, id, _source, fields…]: the row's own cells after it
		b.WriteByte('[')
		b.WriteString(strconv.FormatInt(rowid, 10))
		b.WriteByte(',')
		b.Write(rows[at].cells[1:])
		n++
	}
	if err := errors.Join(rs.Err(), rs.Close()); err != nil {
		return dbErr("fts insert", err)
	}
	if n > 0 {
		b.WriteByte(']')
		s.begin()
		s.send(p.sql.sideInsertMany, b.String())
	}
	return nil
}

// joinCells is the JSON array of the cell arrays.
func joinCells(cells [][]byte) []byte {
	n := 2
	for _, c := range cells {
		n += len(c) + 1
	}
	out := make([]byte, 0, n)
	out = append(out, '[')
	for i, c := range cells {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, c...)
	}
	return append(out, ']')
}

// copySide makes every routed table of sc the side's: the table is
// dropped and created again in main, then its shadow tables take the
// attached side file's rows. Why created again: FTS5 keeps a table's index
// structure per connection and reloads it only when another connection
// wrote the file; a table this connection read before (the fill's own
// emptiness check, a search before the build) would go on with the empty
// structure over the copied rows. A new table starts with none.
func copySide(ctx context.Context, tx *sql.Tx, sc *sideCopy) error {
	for _, f := range sc.tables {
		fq, err := ident(f)
		if err != nil {
			return err
		}
		create, ok := strings.CutPrefix(sc.creates[f], "CREATE VIRTUAL TABLE ")
		if !ok {
			return errs.New(errs.Internal, "sqlite cache: fts side: no definition of "+f)
		}
		for _, q := range []string{`DROP TABLE main.` + fq, `CREATE VIRTUAL TABLE main.` + create} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return dbErr("fts side copy", err)
			}
		}
		for _, suf := range ftsShadows {
			q, err := ident(f + suf)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM main.`+q); err != nil {
				return dbErr("fts side copy", err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO main.`+q+` SELECT * FROM `+sc.alias+`.`+q); err != nil {
				return dbErr("fts side copy", err)
			}
		}
	}
	return nil
}

// sideTables is the routed FTS tables of s, sorted.
func (s *ftsSide) sideTables() []string {
	out := make([]string, 0, len(s.routed))
	for f := range s.routed {
		out = append(out, f)
	}
	slices.Sort(out)
	return out
}

// finishSide is the deferredFTSSide step of finishDeferredFrom: with this
// handle's side (sc), the routed tables take the side's index; without it,
// or after the side failed, the recorded tables are marked changed so the
// next syncTables refills them from `_rows`. refill reports the latter.
func finishSide(ctx context.Context, tx *sql.Tx, recorded string, sc *sideCopy) (refill bool, err error) {
	if sc != nil && sc.err == nil {
		return false, copySide(ctx, tx, sc)
	}
	var tables []string
	if jerr := json.Unmarshal([]byte(recorded), &tables); jerr != nil {
		return false, errs.Wrap(errs.DBCorrupt, "sqlite cache: bad fts side record", jerr)
	}
	for _, t := range tables {
		if _, err := tx.ExecContext(ctx, `UPDATE "`+tblTables+`" SET fingerprint = '' WHERE name = ?`, t); err != nil {
			return false, dbErr("mark fts refill", err)
		}
	}
	return len(tables) > 0, nil
}

// sideCopy is what finishSide copies: the routed FTS tables with their
// CREATE statements, from the side file attached as alias. err is why
// nothing can be copied (the builder failed, the file would not attach,
// the fill ends inside another transaction): the tables are refilled.
type sideCopy struct {
	tables  []string
	creates map[string]string
	alias   string
	err     error
}

// startSide starts the side of a fill this transaction begins (bulkStart):
// the FTS tables of st that hold no row are built on it from now on.
func (c *Cache) startSide(ctx context.Context, tx *sql.Tx, st state) error {
	if c.noSide || c.side != nil {
		return nil
	}
	plans := make([]plan, 0, len(st.plans))
	for _, name := range st.names() {
		plans = append(plans, st.plans[name])
	}
	s := newFTSSide(ctx, tx, c.writes.path, plans)
	if s == nil {
		return nil
	}
	if err := recordSide(ctx, tx, s); err != nil {
		s.discard()
		return err
	}
	c.side = s
	setTxSide(tx, s)
	return nil
}

// dropSide discards the side (the Apply that began the fill rolled back:
// the file holds no fill).
func (c *Cache) dropSide() {
	if c.side != nil {
		c.side.discard()
		c.side = nil
	}
}

// endSideIn ends the side inside tx, which completes the fill (an Apply on
// a handle whose fill's session never finished): a transaction cannot
// attach a file, so the side is dropped and its tables are refilled in
// place (rare: every fill in a session ends in FinishBuild).
func (c *Cache) endSideIn(tx *sql.Tx) *sideCopy {
	s := c.side
	if s == nil {
		return nil
	}
	c.side = nil
	setTxSide(tx, nil)
	s.discard()
	return &sideCopy{err: errs.New(errs.Internal, "sqlite cache: fts side ended inside a transaction")}
}

// endSideAttached ends the side before FinishBuild's transaction: the
// builder is waited for, the side file closed and attached to the cache's
// connection (one connection: inTx runs on it) for finishSide's copy. done
// detaches and removes it.
func (c *Cache) endSideAttached(ctx context.Context) (sc *sideCopy, done func()) {
	s := c.side
	if s == nil {
		return nil, func() {}
	}
	c.side = nil
	sc = &sideCopy{tables: s.sideTables(), creates: s.creates, err: s.close()}
	if sc.err == nil {
		if _, err := c.db.ExecContext(ctx, `ATTACH DATABASE ? AS `+ftsSideAlias, s.path); err != nil {
			sc.err = dbErr("attach fts side", err)
		} else {
			sc.alias = ftsSideAlias
		}
	}
	return sc, func() {
		if sc.alias != "" {
			_, _ = c.db.ExecContext(context.WithoutCancel(ctx), `DETACH DATABASE `+ftsSideAlias) // a failure leaves it attached to a connection that closes with the handle
		}
		removeSideFiles(s.path)
	}
}
