package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"hash/maphash"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	// The pure-Go SQLite driver (no CGO); FTS5 and JSON1 are built in.
	_ "modernc.org/sqlite"

	"github.com/thesatellite-ai/lore/logic/fileuri"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// driverName is the database/sql name modernc.org/sqlite registers.
const driverName = "sqlite"

// layoutVersion is PRAGMA user_version of a cache file this code writes.
// Bump it when the internal tables change shape: a file with another
// version is emptied and rebuilt (it is a cache), never migrated.
// 2: typed tables keyed by (_source, id); join tables filled from
// list-of-ref fields (O10, O11). 3: _task_nodes, the parent/rank copy the
// task_tree closure is built from per write (P3-PERF-1); a layout-2 file
// has no nodes and an older binary would not keep them. 4: an FTS row
// carries its typed row's rowid (found by key, not by a scan), and the
// typed rows are upserted so that rowid stays; a layout-3 file's FTS rows
// have other rowids and could never be removed. 5: FTS text holds the
// Turkish dotless ı as i (textnorm.SearchFold, I-9); a layout-4 index
// would never match a folded query on ı.
const layoutVersion = 5

// busyTimeoutMS is how long a writer waits for another process's lock
// before failing with SQLITE_BUSY.
const busyTimeoutMS = 5000

// Internal tables. `_rows` is the raw copy every typed table is projected
// from; row_refs and row_expanded are spec 4.5 and keep their spec names.
const (
	tblRows     = "_rows"
	tblCursors  = "_cursors"
	tblTables   = "_tables"
	tblRefs     = "row_refs"
	tblExpanded = "row_expanded"
	// tblRefsStamp holds the refs stamp the file's row_refs and
	// row_expanded were last expanded at (RefreshRefs, devco D-793).
	tblRefsStamp = "_refs_stamp"
)

// internalDDL creates the internal tables (idempotent).
var internalDDL = []string{
	`CREATE TABLE IF NOT EXISTS "` + tblRows + `" (source TEXT NOT NULL, tbl TEXT NOT NULL, id TEXT NOT NULL, hlc TEXT NOT NULL, deleted INTEGER NOT NULL, doc BLOB NOT NULL, PRIMARY KEY (source, tbl, id))`,
	`CREATE INDEX IF NOT EXISTS "ix__rows_id" ON "` + tblRows + `" (id)`,
	`CREATE INDEX IF NOT EXISTS "ix__rows_tbl" ON "` + tblRows + `" (tbl)`,
	`CREATE TABLE IF NOT EXISTS "` + tblCursors + `" (source TEXT PRIMARY KEY NOT NULL, cursor TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS "` + tblTables + `" (name TEXT PRIMARY KEY NOT NULL, fingerprint TEXT NOT NULL, objects TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS "` + tblRefs + `" (entity_table TEXT NOT NULL, entity_id TEXT NOT NULL, field TEXT NOT NULL, ref_id TEXT NOT NULL, PRIMARY KEY (entity_table, entity_id, field, ref_id))`,
	`CREATE INDEX IF NOT EXISTS "ix_row_refs_ref" ON "` + tblRefs + `" (ref_id)`,
	`CREATE TABLE IF NOT EXISTS "` + tblExpanded + `" (entity_table TEXT NOT NULL, entity_id TEXT NOT NULL, field TEXT NOT NULL, text TEXT NOT NULL, PRIMARY KEY (entity_table, entity_id, field))`,
	`CREATE TABLE IF NOT EXISTS "` + tblRefsStamp + `" (stamp TEXT NOT NULL)`,
	mirrorDDL,
	mirrorTableIndexDDL,
}

// Cache is one SQLite cache file. It is safe for concurrent use; writes are
// serialized (one connection), which is what a single-file SQLite cache
// does anyway.
//
// Invariant: st describes exactly the typed tables committed in the file;
// it is replaced only after the transaction that changed them commits.
type Cache struct {
	mu     sync.Mutex
	db     *sql.DB
	writes fileWrites // the cache file: a failed write is explained (explainWrite)
	base   *schema.Registry
	exp    Expander
	st     state
	closed bool
	// unfoldReads counts the per-row reads unfoldSnippet made (devco:D-808:
	// a search must not read every hit's row to restore a ı; tests read it).
	unfoldReads int
	// lazy is the current stamp a handle was opened from without
	// connecting (stamp.go, devco:D-826): Cursor and RefreshRefs answer
	// from it; anything that needs st runs init first (ensureInit), which
	// clears it. nil once init ran.
	lazy *fileStamp
	// committed is true once this handle committed a write: only then does
	// Close stamp the file again (devco:D-839: a read writes no stamp).
	committed bool
	// stamped is what the files looked like when this handle last wrote
	// its stamp (stamp.go stampHolds: Close then needs no restamp).
	stamped stampedFiles
	// adoptStamp is true when the file's stamp was stale only because
	// another lore binary wrote it (stampOtherBinary): a full open that
	// finds the file current writes the stamp for this binary
	// (devco:D-865, stamp.go).
	adoptStamp bool
	// noFresh turns the fresh-row path off (freshrow.go), so a test can
	// build the same rows both ways and compare every table.
	noFresh bool
	// deferring: this handle began a bulk fill of the file whose deferred
	// indexes and task closure are not built yet (bulkbuild.go); fill is
	// the ids it stored and fillVersion the file's PRAGMA data_version
	// when it last wrote (another connection's commit changes it)
	deferring   bool
	fill        *fillIDs
	fillVersion int64
	// side builds the FTS tables of this handle's bulk fill on a side file
	// (ftsside.go, devco:D-1134); nil when the fill indexes in place
	side *ftsSide
	// noSide keeps every fill's FTS in place (a test's setting: the same
	// rows built both ways); sideCopies counts the fills that took their
	// FTS tables from a side, for the tests
	noSide     bool
	sideCopies int
	// bulkAny lets an Apply of any size start a bulk fill (a test's
	// setting: its batches are smaller than bulkMinRows)
	bulkAny bool
	// createdHere: this handle's open created the file, and no other
	// connection has written it since (freshfile.go); createdVersion is
	// the connection's PRAGMA data_version when the open made the file
	createdHere    bool
	createdVersion int64
}

var _ store.Cache = (*Cache)(nil)

// Open opens (creating if needed) the cache file at path. reg holds the
// built-in tables; kinds found in the file's rows are added to it. exp
// fills row_expanded and is required: a nil expander would leave row_refs
// silently empty, which a reader could not tell from "no references".
//
// On open every typed table whose definition changed since the file was
// written is dropped and refilled from `_rows`.
//
// A file SQLite cannot open on a disk with less than lowSpaceBytes free is
// E_DISK_FULL (explainOpen, E-FATES-3), answered before anything is written.
func Open(ctx context.Context, path string, reg *schema.Registry, exp Expander) (*Cache, error) {
	return openCache(ctx, path, reg, exp, FreeBytes)
}

// openCache is Open with the free-space probe as a parameter (a test says
// "the disk is full" without filling one).
func openCache(ctx context.Context, path string, reg *schema.Registry, exp Expander, free freeBytesFunc) (*Cache, error) {
	if reg == nil || exp == nil {
		return nil, errs.New(errs.InvalidInput, "sqlite cache: Open needs a registry and an expander")
	}
	if _, err := fileDSN(path); err != nil {
		return nil, err // a bad path or a symlink is refused before any template copy
	}
	if c := takeHandle(ctx, path, reg, exp, free); c != nil {
		return c, nil // handlepool.go: the read server kept this file's handle (devco:D-890)
	}
	_, statErr := os.Lstat(path)
	created := errors.Is(statErr, fs.ErrNotExist)
	dropOrphanWAL(path)
	seedFromTemplate(ctx, path, reg, exp)
	c, err := openFile(ctx, path, reg, exp, free)
	if err != nil || !created {
		return c, err
	}
	// freshfile.go: a file this open made is sound as this process writes
	// it, until another connection writes it too
	if v, verr := connDataVersion(ctx, c); verr == nil {
		c.createdHere, c.createdVersion = true, v
		c.noteFresh(ctx, c.stamped) // the open's own commit (init) stamped it
	}
	return c, nil
}

// walSuffixes are the files SQLite keeps beside a cache file in WAL mode.
// The open stamp (stamp.go) goes with them: it describes the gone file.
var walSuffixes = []string{"-wal", "-shm", stampSuffix}

// dropOrphanWAL removes the -wal and -shm files of a cache file that is
// gone. A cache is derived (deleting it loses nothing), but deleting it
// while another lore process has it open (`lore api`, a TUI) leaves that
// process's -wal and -shm behind; SQLite replays that WAL into the new,
// empty file and every open failed with SQLITE_IOERR_SHORT_READ (522),
// E_INTERNAL "sqlite cache: open", until the other process exited. The
// files belong to the deleted file only (the other process keeps its own
// open handles to it), so removing them is safe; a failed remove leaves
// the open to report its own error.
func dropOrphanWAL(path string) {
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return
	}
	for _, suf := range walSuffixes {
		_ = os.Remove(path + suf) // absent is the usual case; any other failure shows in the open
	}
}

// openFile is openCache without the template step (UseEmptyTemplates): it
// opens or creates the file itself. The template builder calls it directly.
func openFile(ctx context.Context, path string, reg *schema.Registry, exp Expander, free freeBytesFunc) (*Cache, error) {
	dsn, err := fileDSN(path)
	if err != nil {
		return nil, err
	}
	db, err := sql.Open(driverName, dsn)
	if err != nil {
		return nil, openErr("cache", path, err)
	}
	db.SetMaxOpenConns(1)
	st, fit := readStamp(path, reg)
	if fit == stampCurrent {
		// devco:D-826: a current stamp: no connection, no schema parse
		// until something needs more than the cursors (ensureInit)
		return &Cache{db: db, base: reg, exp: exp, writes: fileWrites{path: path, free: free}, lazy: &st}, nil
	}
	if err := connectBusy(ctx, db); err != nil {
		return nil, errors.Join(explainOpen(path, openErr("cache", path, err), free), db.Close())
	}
	c := &Cache{db: db, base: reg, exp: exp, writes: fileWrites{path: path, free: free}, adoptStamp: fit == stampOtherBinary}
	if err := c.init(ctx); err != nil {
		return nil, errors.Join(explainOpen(path, err, free), db.Close())
	}
	return c, nil
}

// fileDSN builds the modernc DSN of a cache file (WAL, busy timeout,
// immediate transactions). The
// path is made absolute and URI-escaped, so a '?' or '#' in a folder name
// cannot be read as DSN options.
func fileDSN(path string) (string, error) { return fileDSNMode(path, false) }

// fileDSNExisting is fileDSN for a file that must already exist: the open
// fails (SQLITE_CANTOPEN) instead of creating an empty database at path.
// Why (devco:D-990, public issue #178): restamp opens a cache again after
// its handle closed, and the daily cache sweep may have removed the file
// in between (the read server holds a deleted repo copy's cache until it
// exits); the plain DSN re-created an empty 4 KB file at the swept path,
// which then waited a day for the next sweep.
func fileDSNExisting(path string) (string, error) { return fileDSNMode(path, true) }

// fileDSNMode builds fileDSN's DSN; existing adds mode=rw (read-write,
// never create).
func fileDSNMode(path string, existing bool) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", errs.Wrap(errs.BadPath, "sqlite cache: bad path", err)
	}
	if err := refuseSymlinks(abs); err != nil {
		return "", err
	}
	u := url.URL{Scheme: fileuri.Scheme, Path: fileuri.URLPath(abs)} // file:///C:/... on Windows, never C: as a host
	q := url.Values{}
	if existing {
		q.Add("mode", "rw")
	}
	// busy_timeout first: the pragmas run in order on every new
	// connection, and switching a fresh file to WAL needs a lock another
	// process may hold; set after it, the switch failed at once with
	// SQLITE_BUSY when several lore processes opened a new file together.
	q.Add("_pragma", "busy_timeout("+strconv.Itoa(busyTimeoutMS)+")")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	if !tempUsable() {
		// SQLite's own temp files (statement journals, the fts5 build) go
		// to the temp folder; on Windows it does not fall back when TMP
		// names a folder that is gone, and creating the fts tables failed
		// with "unable to open database file". Kept in memory instead.
		q.Add("_pragma", "temp_store(MEMORY)")
	}
	// Every transaction here writes. A deferred one that reads first and
	// then writes fails at once with SQLITE_BUSY_SNAPSHOT (517) when another
	// process committed in between, and busy_timeout does not apply to
	// that; BEGIN IMMEDIATE takes the write lock up front, so concurrent
	// lore processes wait their turn instead (found by the old binary's
	// concurrent-writers end-to-end test).
	q.Add("_txlock", "immediate")
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// tempUsable reports whether the system temp folder exists as a folder.
func tempUsable() bool {
	fi, err := os.Stat(os.TempDir())
	return err == nil && fi.IsDir()
}

// init resets a file of another layout, creates the internal tables and
// brings every typed table in line with the definitions.
func (c *Cache) init(ctx context.Context) error {
	var ver int
	if err := c.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&ver); err != nil {
		return dbErr("read layout version", err)
	}
	if ver != 0 && ver != layoutVersion {
		if err := resetFile(ctx, c.db); err != nil {
			return err
		}
	}
	if ver == layoutVersion {
		st, ok, err := c.initRead(ctx) // openread.go: a current file needs no write lock (devco:D-159)
		if err != nil {
			return err
		}
		if ok {
			// devco:D-839: a read never writes the stamp of a file that
			// changed since it (a dry run writes nothing under the lore
			// home); the process that committed to the file stamps it again
			// after its close (Close, restamp). devco:D-865: a stamp stale
			// only because another lore binary wrote it is written again
			// for this one, or no read after an upgrade is ever warm.
			c.st = st
			if c.adoptStamp {
				c.adoptStamp = false
				c.writeStamp(ctx)
			}
			return nil
		}
	}
	var st state
	err := c.inTx(ctx, func(tx *sql.Tx) error {
		ddl, err := withoutCurrentViews(ctx, tx, append(slices.Clone(internalDDL), taskTreeDDL...))
		if err != nil {
			return err
		}
		for _, s := range ddl {
			if _, err := tx.ExecContext(ctx, s); err != nil {
				return dbErr("create internal tables", err)
			}
		}
		if err := backfillTaskTree(ctx, tx); err != nil {
			return err
		}
		if _, err := finishDeferred(ctx, tx); err != nil { // a bulk fill that never finished (bulkbuild.go); syncTables below refills what it marks
			return err
		}
		if ver != layoutVersion {
			// stamped once: setting it again on every open rewrote the file's
			// header page, so a read changed the cache file each command (B1-16)
			if _, err := tx.ExecContext(ctx, "PRAGMA user_version = "+strconv.Itoa(layoutVersion)); err != nil {
				return dbErr("stamp layout version", err)
			}
		}
		var app int64
		if err := tx.QueryRowContext(ctx, "PRAGMA application_id").Scan(&app); err != nil {
			return dbErr("read layout stamp", err)
		}
		if int32(app) != ddlStamp() { // stamped once per DDL change, like user_version (B1-16)
			if _, err := tx.ExecContext(ctx, qStampDDL()); err != nil {
				return dbErr("stamp layout", err)
			}
		}
		if st, err = c.loadState(ctx, tx); err != nil {
			return err
		}
		return c.syncTables(ctx, tx, st)
	})
	if err != nil {
		return err
	}
	c.st = st
	c.writeStamp(ctx)
	return nil
}

// ensureInit runs init on a handle opened from a stamp (lazy), once: the
// table state and the checks of a full open, before anything needs them.
func (c *Cache) ensureInit(ctx context.Context) error {
	if c.lazy == nil {
		return nil
	}
	c.lazy = nil
	return c.init(ctx)
}

// Prefixes of a view the internal DDL drops and creates again on every open
// (rowmeta.go), so a changed definition reaches an old cache.
const (
	dropViewPrefix   = `DROP VIEW IF EXISTS `
	createViewPrefix = `CREATE VIEW IF NOT EXISTS `
	storedViewPrefix = `CREATE VIEW `
)

// withoutCurrentViews returns ddl without each drop-and-create pair of a
// view whose stored definition is already the one it would create (B1-16:
// the drop and create changed the file's schema on every open, so every
// command, a read included, rewrote the cache file and invalidated every
// other connection's parsed schema). SQLite stores the CREATE text with
// "IF NOT EXISTS" left out.
func withoutCurrentViews(ctx context.Context, tx *sql.Tx, ddl []string) ([]string, error) {
	out := make([]string, 0, len(ddl))
	for i := 0; i < len(ddl); i++ {
		name, isDrop := strings.CutPrefix(ddl[i], dropViewPrefix)
		if isDrop && i+1 < len(ddl) && strings.HasPrefix(ddl[i+1], createViewPrefix+name+" ") {
			want := storedViewPrefix + strings.TrimPrefix(ddl[i+1], createViewPrefix)
			var have string
			err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type = 'view' AND name = ?`, unquoteName(name)).Scan(&have)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, dbErr("read view "+name, err)
			}
			if err == nil && have == want {
				i++ // current: neither dropped nor created
				continue
			}
		}
		out = append(out, ddl[i])
	}
	return out, nil
}

// unquoteName is a double-quoted SQL name without its quotes.
func unquoteName(q string) string {
	if len(q) >= 2 && q[0] == '"' && q[len(q)-1] == '"' {
		return strings.ReplaceAll(q[1:len(q)-1], `""`, `"`)
	}
	return q
}

// resetFile drops every object of a file written with another layout. Views
// go first and FTS shadow tables go with their virtual table.
func resetFile(ctx context.Context, db *sql.DB) error {
	for _, typ := range []string{"view", "table"} {
		for {
			var name string
			err := db.QueryRowContext(ctx,
				`SELECT name FROM sqlite_master WHERE type = ? AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY (sql LIKE 'CREATE VIRTUAL%') DESC LIMIT 1`, typ).Scan(&name)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return dbErr("list objects", err)
			}
			if _, err := db.ExecContext(ctx, "DROP "+typ+` IF EXISTS "`+escapeQuoted(name)+`"`); err != nil {
				return dbErr("drop "+typ, err)
			}
		}
	}
	return nil
}

// escapeQuoted doubles double quotes for a name read back from
// sqlite_master (any name a foreign layout made, so not ident-validated).
func escapeQuoted(s string) string {
	out := make([]byte, 0, len(s))
	for i := range len(s) {
		if s[i] == '"' {
			out = append(out, '"')
		}
		out = append(out, s[i])
	}
	return string(out)
}

// inTx runs fn in one transaction, rolling back on error. The write lock is
// asked for again while busy (beginWrite): SQLite's busy handler is not
// fair, so with several lore processes opening and writing one cache at
// once (`lore fix --all` children over a shared store cache) a writer
// could lose every turn past busy_timeout and fail "database is locked".
func (c *Cache) inTx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	if err := c.ensureInit(ctx); err != nil {
		return err
	}
	tx, err := beginWrite(ctx, c.db)
	if err != nil {
		return dbErr("begin", err)
	}
	defer trackTx(tx)() // stmtcache.go: each statement prepared once
	setTxSide(tx, c.side)
	if err := fn(tx); err != nil {
		err = c.writes.explain(errors.Join(err, ignoreDone(tx.Rollback())))
		c.side.end(false) // the side's statements of this transaction go too (ftsside.go)
		return err
	}
	if err := tx.Commit(); err != nil {
		c.side.end(false)
		return c.writes.explain(dbErr("commit", err))
	}
	c.side.end(true)
	c.committed = true
	if c.deferring {
		// a bulk fill is pending: no open may skip init (and the work it
		// left) on this file until its end (bulkbuild.go)
		c.dropStamp()
		return nil
	}
	c.writeStamp(ctx) // stamp.go: the next read opens without connecting
	return nil
}

// ignoreDone drops the "already rolled back" error a cancelled context
// causes, so only the real failure is reported.
func ignoreDone(err error) error {
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	return err
}

// usable fails after Close.
func (c *Cache) usable() error {
	if c.closed {
		return errs.Wrap(errs.Internal, "sqlite cache: closed", store.ErrClosed)
	}
	return nil
}

// Apply implements store.Cache: rows and cursor commit together or not at
// all. A row older (by HLC) than the copy already held for the same source
// is skipped, so a replayed or reordered read can never bring back an
// older version or a deleted row.
func (c *Cache) Apply(ctx context.Context, source store.Source, rows []store.Row, next store.Cursor) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.usable(); err != nil {
		return err
	}
	if source == "" {
		return errs.New(errs.InvalidInput, "sqlite cache: empty source")
	}
	var st state
	var bulk, started, finished bool
	var fill *fillIDs
	err := c.inTx(ctx, func(tx *sql.Tx) error {
		// The statements run without ctx's cancel: the SQLite driver starts
		// a goroutine per statement to watch a context that can end, five
		// per applied row (H-294). A cancel still ends the Apply: the
		// transaction (begun with ctx) rolls back, and its next statement
		// fails.
		ctx := context.WithoutCancel(ctx)
		var err error
		if st, err = c.current(ctx, tx); err != nil { // another handle may have changed the tables (devco:D-667)
			return err
		}
		applied := make([]store.Row, 0, len(rows))
		fresh := make([]bool, 0, len(rows)) // per applied row: its id is new to the file (freshrow.go)
		kindsChanged := false
		var taskIDs []string // the applied tasks rows, for the closure (P3-PERF-1)
		seen, err := newRawSeen(ctx, tx, source)
		if err != nil {
			return err
		}
		var held []string
		if bulk, started, held, err = c.bulkStart(ctx, tx, st, seen, len(rows)); err != nil {
			return err
		}
		if bulk {
			fill = c.fill
			if started {
				// set before the commit: no stamp is written while the
				// fill is pending (inTx), so no open trusts the file
				// before its end (bulkbuild.go)
				fill = newFillIDs()
				for _, id := range held { // the rows the file held before the fill
					fill.ids[maphash.String(fill.seed, id)] = struct{}{}
				}
				c.deferring, c.fill = true, fill
				if err := c.startSide(ctx, tx, st); err != nil {
					return err
				}
			}
			if seen == nil { // the source holds rows: every held-copy lookup runs
				seen = &rawSeen{seed: maphash.MakeSeed(), ids: map[uint64]struct{}{}}
			}
			seen.fill = fill
		}
		if !bulk && c.deferring {
			// a bulk fill this handle began and whose session never
			// finished: complete it before writing on top (bulkbuild.go)
			refill, err := finishDeferredFrom(ctx, tx, "", c.endSideIn(tx))
			if err != nil {
				return err
			}
			if refill { // its FTS tables are filled again in place (ftsside.go)
				if st, err = c.current(ctx, tx); err != nil {
					return err
				}
			}
			c.deferring, finished = false, true
		}
		for _, r := range rows {
			newer, isNew, err := keepRaw(ctx, tx, source, r, seen)
			if err != nil {
				return err
			}
			if !newer {
				continue
			}
			applied = append(applied, r)
			fresh = append(fresh, isNew && !c.noFresh)
			if r.Table == schema.TableTasks {
				taskIDs = append(taskIDs, r.ID.String())
			}
			if r.Table == schema.TableKinds || r.Table == schema.TableKindFields {
				kindsChanged = true
			}
		}
		if kindsChanged {
			var err error
			if st, err = c.loadState(ctx, tx); err != nil {
				return err
			}
			if err := c.syncTables(ctx, tx, st); err != nil {
				return err
			}
		}
		metas := make([]map[ids.ID[ids.MetaKey]]value.JSON, len(applied)) // per applied row: its metadata, for the quarantine
		// each row decoded once for project and the quarantine (H-284), on
		// other cores a chunk ahead of the projection (decodeahead.go, H-294)
		ahead := decodeAhead(applied)
		for i, r := range applied {
			d := ahead.next()
			if err := c.projectDecoded(ctx, tx, st, source, r, d, fresh[i]); err != nil {
				return err
			}
			if d.err == nil {
				metas[i] = d.r.Meta
			}
		}
		if err := flushFTS(ctx, tx, ""); err != nil { // the fresh rows' FTS entries (freshrow.go)
			return err
		}
		// METADATA 3.13: quarantined metadata, counted and kept out of row_meta
		if err := refreshMetaQuarantine(ctx, tx, source, applied, fresh, metas); err != nil {
			return err
		}
		if kindsChanged {
			// RES 3.13 / OV35-LASTGOOD: the last good definition per kind
			if err := refreshKindsGood(ctx, tx, source, applied); err != nil {
				return err
			}
		}
		if len(taskIDs) > 0 {
			if seen != nil && seen.srcEmpty {
				// the source held no row: its task rows are the applied ones
				if err := syncSourceTaskNodes(ctx, tx, string(source)); err != nil {
					return err
				}
			} else if err := syncTaskNodes(ctx, tx, string(source), taskIDs); err != nil {
				return err
			}
			if !bulk { // a bulk fill computes the closure once at its end
				if err := updateTaskTree(ctx, tx, taskIDs); err != nil {
					return err
				}
			}
		}
		if bulk {
			if err := recordFillWrites(ctx, tx, fill.writes); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO "`+tblCursors+`" (source, cursor) VALUES (?, ?) ON CONFLICT (source) DO UPDATE SET cursor = excluded.cursor`,
			string(source), string(next)); err != nil {
			return dbErr("record cursor", err)
		}
		return nil
	})
	if err != nil {
		switch {
		case started: // rolled back: the file holds no fill
			c.deferring, c.fill = false, nil
			c.dropSide()
		case finished: // rolled back: the fill's work is still left
			c.deferring = true
		}
		return err
	}
	if finished {
		c.fill = nil
	}
	c.st = st
	if started {
		if s := store.BuildSessionOf(ctx); s != nil {
			s.OnFinish(c)
		}
	}
	return nil
}

// keepRaw stores r in `_rows` unless the held copy is newer; it reports
// whether r was stored and whether no copy of r's id (any source, any
// table) was held before (fresh, freshrow.go). seen (may be nil) skips
// the lookups that cannot find anything (rawSeen).
func keepRaw(ctx context.Context, tx *sql.Tx, source store.Source, r store.Row, seen *rawSeen) (stored, fresh bool, err error) {
	if !r.Table.Valid() || r.ID.IsZero() || r.HLC.IsZero() || len(r.Doc) == 0 {
		return false, false, errs.New(errs.InvalidInput, "sqlite cache: row without table, id, hlc or document")
	}
	var (
		held    string
		heldDel int
		heldDoc []byte
	)
	id := r.ID.String()
	err = sql.ErrNoRows
	if !seen.none(id) {
		heldLookups.Add(1)
		err = txQueryRow(ctx, tx, `SELECT hlc, deleted, doc FROM "`+tblRows+`" WHERE source = ? AND tbl = ? AND id = ?`,
			string(source), r.Table.String(), id).Scan(&held, &heldDel, &heldDoc)
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		known, other := seen.heldElsewhere(id)
		if !known {
			heldLookups.Add(1)
			var herr error
			if other, herr = idHeld(ctx, tx, id); herr != nil {
				return false, false, herr
			}
		}
		fresh = !other
	case err != nil:
		return false, false, dbErr("read held row", err)
	default:
		h, err := hlc.Parse(held)
		if err != nil {
			return false, false, errs.Wrap(errs.DBCorrupt, "sqlite cache: held row has a bad hlc", err)
		}
		switch c := r.HLC.Compare(h); {
		case c < 0:
			// An older copy than the held one: a refresh that read the row
			// before a newer write was applied, so it is not put back,
			// unless the backend holds exactly this copy now (the file went
			// back to it: store.CurrentCheck, devco D-920). Then the files
			// are the truth and the held copy, which no file has any more,
			// goes.
			if check := store.CurrentCheckOf(ctx); check == nil || !check(ctx, r) {
				return false, false, nil
			}
		case c == 0 && (heldDel == 1) == r.Deleted && bytes.Equal(heldDoc, r.Doc):
			// The same row again: a full re-read (the live ref moved, D-159)
			// hands every row back, and re-projecting identical rows was a
			// tenth of a second of every agent command under the live lock.
			return false, false, nil
		}
	}
	deleted := 0
	if r.Deleted {
		deleted = 1
	}
	if _, err := txExec(ctx, tx,
		`INSERT OR REPLACE INTO "`+tblRows+`" (source, tbl, id, hlc, deleted, doc) VALUES (?, ?, ?, ?, ?, ?)`,
		string(source), r.Table.String(), id, r.HLC.String(), deleted, r.Doc); err != nil {
		return false, false, dbErr("store row", err)
	}
	if seen != nil && seen.fill != nil {
		seen.fill.writes++
	}
	seen.add(id)
	return true, fresh, nil
}

// Cursor implements store.Cache.
func (c *Cache) Cursor(ctx context.Context, source store.Source) (store.Cursor, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.usable(); err != nil {
		return "", err
	}
	if c.lazy != nil {
		return store.Cursor(c.lazy.Cursors[string(source)]), nil // absent: never applied, as ErrNoRows below
	}
	var cur string
	err := c.db.QueryRowContext(ctx, `SELECT cursor FROM "`+tblCursors+`" WHERE source = ?`, string(source)).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", dbErr("read cursor", err)
	}
	return store.Cursor(cur), nil
}

// Rebuild implements store.Cache: every row of source (raw and typed), its
// references and its cursor go, in one transaction; kinds that came only
// from source disappear with their tables.
func (c *Cache) Rebuild(ctx context.Context, source store.Source) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.usable(); err != nil {
		return err
	}
	var st state
	err := c.inTx(ctx, func(tx *sql.Tx) error {
		now, err := c.current(ctx, tx) // another handle may have changed the tables (devco:D-667)
		if err != nil {
			return err
		}
		for _, name := range now.names() {
			p := now.plans[name]
			if err := clearSource(ctx, tx, p, source); err != nil {
				return err
			}
		}
		for _, q := range []string{
			`DELETE FROM "` + tblRows + `" WHERE source = ?`,
			`DELETE FROM "` + tblCursors + `" WHERE source = ?`,
			`DELETE FROM "` + tblMirror + `" WHERE source = ?`,
			`DELETE FROM "` + tblMetaQuarantine + `" WHERE source = ?`,
		} {
			if _, err := tx.ExecContext(ctx, q, string(source)); err != nil {
				return dbErr("rebuild", err)
			}
		}
		if err := dropTaskNodes(ctx, tx, string(source)); err != nil {
			return err
		}
		if err := refreshTaskTree(ctx, tx); err != nil {
			return err
		}
		if st, err = c.loadState(ctx, tx); err != nil {
			return err
		}
		return c.syncTables(ctx, tx, st)
	})
	if err != nil {
		return err
	}
	c.st = st
	return nil
}

// Close implements store.Cache; idempotent.
func (c *Cache) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	if c.deferring {
		// a bulk fill whose session never finished: build what it left now
		// (on failure the file keeps the work for its next open)
		_ = c.finishBuildLocked(context.Background())
	}
	c.dropSide() // left only by a failed finish: the next completion refills its tables (ftsside.go)
	if putHandle(context.Background(), c) {
		c.closed = true // handlepool.go: kept idle for the read server's next command (devco:D-890)
		return nil
	}
	c.closed = true
	// freshfile.go: a commit by another connection since the last stamp
	// ends the note before restamp could take that file's look as ours
	c.noteFresh(context.Background(), c.stamped)
	if err := c.db.Close(); err != nil {
		return dbErr("close", err)
	}
	// stamp.go: the close folded the WAL into the file only when it was the
	// file's last connection; otherwise the last commit's stamp holds (D-848)
	if c.committed && !c.deferring && !c.stampHolds() {
		c.restamp(context.Background())
	}
	return nil
}

// resolveRows is ResolveID's statement: every source holding a live row
// with the id.
const resolveRows = `SELECT source, tbl FROM "` + tblRows + `" WHERE id = ? AND deleted = 0 ORDER BY source, tbl`

// ResolveID finds the one source of this file holding a live row with id.
// In a combined cache (CFG3, several sources in one file) an id held by
// two sources is E_AMBIGUOUS_ID instead of whichever applied last; none is
// E_NOT_FOUND. LensHit.Source is the store.Source the row was applied as.
func (c *Cache) ResolveID(ctx context.Context, id ids.AnyID) (LensHit, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.usable(); err != nil {
		return LensHit{}, err
	}
	hits, err := resolveIn(c.db.QueryContext(ctx, resolveRows, id.String()))
	if err != nil {
		return LensHit{}, err
	}
	return oneHit(id, hits)
}

// Tables returns the typed tables the cache holds now (built-ins and
// kinds), sorted by name.
func (c *Cache) Tables() []row.Table {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.ensureInit(context.Background()) // a failed init leaves no tables, which is what it can tell
	return c.st.names()
}

// dbErr wraps a driver error. The cause stays in the chain, so a cancelled
// context is still errors.Is(err, context.Canceled).
func dbErr(op string, err error) error {
	return errs.Wrap(errs.Internal, "sqlite cache: "+op, err)
}
