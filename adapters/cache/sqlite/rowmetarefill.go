package sqlite

// rowmetarefill.go — the end of a bulk fill refills `_row_meta_src` with
// the reading spread over several connections (bug hunt H-394,
// devco:D-1132).
//
// The refill (qRowMetaSrcRefill) parses every `_rows` document in SQLite to
// find the few rows whose "meta" is an object: on a 1.26M-row store about
// half of the work a cold build leaves for its end, on the one writer
// connection, while the other cores waited. That reading needs no write
// lock: the end of the fill (FinishBuild's own transaction) has written no
// `_rows` row when it refills, and it holds the file's write lock, so the
// file's last commit is exactly what the transaction reads. Read-only
// connections each read one range of `_rows`' rowids with the refill's own
// expressions, and the writer inserts what they found in rowid order: the
// same rows, in the same order, as the one statement.

import (
	"context"
	"database/sql"
	"runtime"
	"strconv"
	"sync"

	"github.com/thesatellite-ai/lore/logic/fileuri"
)

// refillReadersMax bounds the read connections of one refill.
const refillReadersMax = 8

// refillParallelMin is the fewest `_rows` rowids a refill reads in
// parallel: below it opening the connections costs more than it saves
// (a variable: a test lowers it to read its small world in parallel).
var refillParallelMin int64 = 20000

// metaSrcRow is one row the refill copies into `_row_meta_src`.
type metaSrcRow struct{ source, tbl, id, meta string }

// refillsParallel counts the refills that read in parallel (tests).
var refillsParallel int64

// refillRowMetaSrc is qRowMetaSrcRefill in tx, with its reading done by
// read-only connections to the file at path when `_rows` is big enough.
// The caller guarantees tx wrote no `_rows` row and holds the write lock;
// a reader that fails (or sees other rowids than tx) leaves the refill to
// the one statement.
func refillRowMetaSrc(ctx context.Context, tx *sql.Tx, path string) error {
	lo, hi, readers, parallel, err := refillPlan(ctx, tx, path)
	if err != nil {
		return err
	}
	if !parallel {
		return refillInTx(ctx, tx)
	}
	parts, ok := readMetaSrc(ctx, path, lo, hi, readers)
	if !ok {
		return refillInTx(ctx, tx)
	}
	return writeMetaSrc(ctx, tx, parts)
}

// refillPlan reads in tx the bounds of `_rows`' rowids and says whether
// the refill reads them in parallel (parallel), with how many readers.
func refillPlan(ctx context.Context, tx *sql.Tx, path string) (lo, hi int64, readers int, parallel bool, err error) {
	var a, b sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT min(rowid), max(rowid) FROM "`+tblRows+`"`).Scan(&a, &b); err != nil {
		return 0, 0, 0, false, dbErr("refill row metadata", err)
	}
	readers = min(runtime.GOMAXPROCS(0), refillReadersMax)
	if path == "" || !a.Valid || b.Int64-a.Int64+1 < refillParallelMin || readers < 2 {
		return 0, 0, 0, false, nil
	}
	return a.Int64, b.Int64, readers, true, nil
}

// writeMetaSrc inserts in tx the rows readers found, in rowid order.
func writeMetaSrc(ctx context.Context, tx *sql.Tx, parts [][]metaSrcRow) error {
	for _, part := range parts {
		for _, r := range part {
			if _, err := txExec(ctx, tx, `INSERT INTO "`+tblRowMetaSrc+`" (source, tbl, id, meta) VALUES (?, ?, ?, ?)`, r.source, r.tbl, r.id, r.meta); err != nil {
				return dbErr("refill row metadata", err)
			}
		}
	}
	refillsMu.Lock()
	refillsParallel++
	refillsMu.Unlock()
	return nil
}

// refillsMu guards refillsParallel.
var refillsMu sync.Mutex

// refillInTx is the refill as one statement in tx.
func refillInTx(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, qRowMetaSrcRefill); err != nil {
		return dbErr("restore row triggers", err)
	}
	return nil
}

// readMetaSrc reads the refill's rows of `_rows` rowids lo..hi from the
// file at path, split into readers ranges read at once, each range's rows
// in rowid order; ok is false when any reader failed or found the first
// or last rowid elsewhere than lo and hi.
func readMetaSrc(ctx context.Context, path string, lo, hi int64, readers int) (parts [][]metaSrcRow, ok bool) {
	parts = make([][]metaSrcRow, readers)
	fails := make([]bool, readers)
	step := (hi - lo + 1 + int64(readers) - 1) / int64(readers)
	var wg sync.WaitGroup
	for i := range readers {
		from := lo + int64(i)*step
		to := min(hi, from+step-1)
		if from > to {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows, err := readMetaSrcRange(ctx, path, from, to, i == 0, i == readers-1, lo, hi)
			parts[i], fails[i] = rows, err != nil
		}()
	}
	wg.Wait()
	for _, f := range fails {
		if f {
			return nil, false
		}
	}
	return parts, true
}

// readMetaSrcRange reads one range on a read-only connection of its own.
// first and last ask it to check that the file's smallest (largest) rowid
// is lo (hi), as the writer's transaction saw them.
func readMetaSrcRange(ctx context.Context, path string, from, to int64, first, last bool, lo, hi int64) ([]metaSrcRow, error) {
	db, err := sql.Open(driverName, fileuri.URL(path, "mode=ro&_pragma=busy_timeout("+strconv.Itoa(busyTimeoutMS)+")"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }() // read-only handle: nothing to lose on close
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close() }() // read-only connection
	// one read transaction: the bounds and the rows come from one snapshot
	rtx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = rtx.Rollback() }() // read-only: nothing to keep
	if first || last {
		var a, b sql.NullInt64
		if err := rtx.QueryRowContext(ctx, `SELECT min(rowid), max(rowid) FROM "`+tblRows+`"`).Scan(&a, &b); err != nil {
			return nil, err
		}
		if a.Int64 != lo || b.Int64 != hi {
			return nil, errRefillMoved
		}
	}
	rs, err := rtx.QueryContext(ctx, qRowMetaSrcCopy, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rs.Close() }() // read-only rows
	var out []metaSrcRow
	for rs.Next() {
		var r metaSrcRow
		if err := rs.Scan(&r.source, &r.tbl, &r.id, &r.meta); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

// errRefillMoved: a reader saw `_rows` with other bounds than the writer.
var errRefillMoved = dbErr("refill row metadata", sql.ErrNoRows)
