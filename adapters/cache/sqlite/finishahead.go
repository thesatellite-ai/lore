package sqlite

// finishahead.go — the end of a bulk fill reads what it can on read-only
// connections while the writer builds the deferred indexes (bug hunt
// H-400, devco:D-1138).
//
// FinishBuild's transaction builds every deferred index first (about 15 s
// of a 1.26M-row cold build, on the one writer connection), then computes
// the task closure (reading `_task_nodes` and building the tree in Go)
// and refills the metadata copy (reading every `_rows` document). Those
// two reads need no write lock and see exactly what the transaction sees:
// it took the write lock up front (BEGIN IMMEDIATE), it writes no
// `_task_nodes`, task_tree or `_rows` row before them, so the file's last
// commit is what a reader opened after it began reads. They now start on
// their own connections when the transaction begins and run while the
// indexes build; the writer only inserts what they found:
//
//	writer:   indexes ─────────────────── FTS copy ── tree insert ── meta insert
//	reader 1: _task_nodes ► tasktree.Build ► closure rows (sorted by key)
//	reader n: `_rows` ranges ► metadata rows (rowmetarefill.go)
//
// A reader that fails leaves its step to the writer, as before. The
// closure goes into the emptied task_tree in key order with its
// descendant index built after it (one sort instead of an index kept up
// row by row): the same rows as refreshTaskTree.

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strconv"
	"sync"

	"github.com/thesatellite-ai/lore/logic/fileuri"
	"github.com/thesatellite-ai/lore/logic/tasktree"
)

// closureRow is one task_tree row.
type closureRow struct {
	ancestor, descendant string
	depth                int
}

// treeAhead is the closure a reader computed (err: it could not).
type treeAhead struct {
	rows []closureRow
	err  error
}

// metaAhead is the metadata copy readers found (ok false: they could not).
type metaAhead struct {
	parts [][]metaSrcRow
	ok    bool
}

// finishAhead holds the reads started beside a FinishBuild transaction.
// A nil channel means the step was not started ahead: the writer does it.
type finishAhead struct {
	tree   chan treeAhead
	meta   chan metaAhead
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// aheadReads counts the FinishBuild steps whose reading ran beside the
// index builds and was used (tests).
var aheadReads struct {
	sync.Mutex
	tree, meta int64
}

// startFinishAhead starts, beside tx (FinishBuild's own transaction on the
// file at path, holding the write lock), the reads of the closure (tree)
// and of the metadata refill (meta) that tx will need. Why it reads the
// refill's bounds in tx: the readers check they see the same `_rows`.
// The caller runs stop when it is done, whatever happened.
func startFinishAhead(ctx context.Context, tx *sql.Tx, path string, tree, meta bool) *finishAhead {
	a := &finishAhead{}
	actx, cancel := context.WithCancel(ctx)
	a.cancel = cancel
	if path == "" {
		return a
	}
	if tree {
		a.tree = make(chan treeAhead, 1)
		a.wg.Add(1)
		go func() {
			defer a.wg.Done()
			rows, err := readClosure(actx, path)
			a.tree <- treeAhead{rows: rows, err: err}
		}()
	}
	if meta {
		lo, hi, readers, parallel, err := refillPlan(ctx, tx, path)
		if err == nil && parallel {
			a.meta = make(chan metaAhead, 1)
			a.wg.Add(1)
			go func() {
				defer a.wg.Done()
				parts, ok := readMetaSrc(actx, path, lo, hi, readers)
				a.meta <- metaAhead{parts: parts, ok: ok}
			}()
		}
	}
	return a
}

// stop cancels the reads still running and waits for their connections
// to close, so none outlives the transaction.
func (a *finishAhead) stop() {
	a.cancel()
	a.wg.Wait()
}

// taskTree writes the closure into tx: the rows read ahead when the reader
// managed, else refreshTaskTree's own reading in tx.
func (a *finishAhead) taskTree(ctx context.Context, tx *sql.Tx) error {
	if a.tree == nil {
		return refreshTaskTree(ctx, tx)
	}
	r := <-a.tree
	a.tree = nil
	if r.err != nil {
		return refreshTaskTree(ctx, tx)
	}
	if err := writeClosure(ctx, tx, r.rows); err != nil {
		return err
	}
	aheadReads.Lock()
	aheadReads.tree++
	aheadReads.Unlock()
	return nil
}

// refill refills `_row_meta_src` in tx: from the rows read ahead when the
// readers managed, else as refillRowMetaSrc does.
func (a *finishAhead) refill(ctx context.Context, tx *sql.Tx, path string) error {
	if a.meta == nil {
		return refillRowMetaSrc(ctx, tx, path)
	}
	r := <-a.meta
	a.meta = nil
	if !r.ok {
		return refillInTx(ctx, tx)
	}
	if err := writeMetaSrc(ctx, tx, r.parts); err != nil {
		return err
	}
	aheadReads.Lock()
	aheadReads.meta++
	aheadReads.Unlock()
	return nil
}

// readClosure reads every task node of the file at path on a read-only
// connection and returns the closure refreshTaskTree would write, sorted
// by task_tree's key.
func readClosure(ctx context.Context, path string) ([]closureRow, error) {
	db, err := sql.Open(driverName, fileuri.URL(path, "mode=ro&_pragma=busy_timeout("+strconv.Itoa(busyTimeoutMS)+")"))
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }() // read-only handle: nothing to lose on close
	db.SetMaxOpenConns(1)
	rtx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = rtx.Rollback() }() // read-only: nothing to keep
	nodes, err := treeNodes(ctx, rtx)
	if err != nil {
		return nil, err
	}
	return closureOf(tasktree.Build(nodes), nodes), nil
}

// closureOf is every closure row of t's nodes (each task at depth 0 and
// each ancestor at its distance), sorted by (ancestor, descendant) with
// one row per pair, as INSERT OR IGNORE in node order keeps them.
func closureOf(t *tasktree.Tree, nodes []tasktree.Node) []closureRow {
	var out []closureRow
	for _, n := range nodes {
		out = append(out, closureRow{ancestor: n.ID, descendant: n.ID})
		for d, anc := range t.Ancestors(n.ID) {
			out = append(out, closureRow{ancestor: anc, descendant: n.ID, depth: d + 1})
		}
	}
	slices.SortStableFunc(out, func(x, y closureRow) int {
		return cmp.Or(cmp.Compare(x.ancestor, y.ancestor), cmp.Compare(x.descendant, y.descendant))
	})
	return slices.CompactFunc(out, func(x, y closureRow) bool {
		return x.ancestor == y.ancestor && x.descendant == y.descendant
	})
}

// qTreeDescIndex is task_tree's descendant index (taskTreeDDL's own).
const qTreeDescIndex = `CREATE INDEX IF NOT EXISTS "ix_task_tree_desc" ON "` + tblTaskTree + `" (descendant_id)`

// writeClosure replaces task_tree's rows by rows (sorted by its key): the
// descendant index is dropped while they go in and built once after.
func writeClosure(ctx context.Context, tx *sql.Tx, rows []closureRow) error {
	if _, err := tx.ExecContext(ctx, qTreeClear); err != nil {
		return dbErr("task_tree: clear", err)
	}
	if _, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS "ix_task_tree_desc"`); err != nil {
		return dbErr("task_tree: fill", err)
	}
	for _, r := range rows {
		if _, err := txExec(ctx, tx, qTreeInsert, r.ancestor, r.descendant, int64(r.depth)); err != nil {
			return dbErr("task_tree: fill", err)
		}
	}
	if _, err := tx.ExecContext(ctx, qTreeDescIndex); err != nil {
		return dbErr("task_tree: fill", err)
	}
	return nil
}
