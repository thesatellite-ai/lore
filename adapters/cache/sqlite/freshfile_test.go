package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/thesatellite-ai/lore/logic/fileuri"
	"github.com/thesatellite-ai/lore/logic/tasktree"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/store"
)

// quickChecksSince runs QuickCheckKept on p with keep and returns how many
// quick_check reads it ran and whether it answered ok.
func quickChecksSince(t *testing.T, p, keep string) (ran int64, ok bool) {
	t.Helper()
	quickCheckKeep.Lock()
	before := quickChecksRun
	quickCheckKeep.Unlock()
	res, err := QuickCheckKept(context.Background(), p, keep)
	quickCheckKeep.Lock()
	ran = quickChecksRun - before
	quickCheckKeep.Unlock()
	return ran, err == nil && res == QuickCheckOK
}

// TestFreshCacheFileIsNotReadAgain: lore doctor's quick_check of a cache
// file this process created and alone wrote, still as it wrote it, reads
// nothing (bug hunt H-394, devco:D-1132: the first doctor after the cache
// folder was gone read every page of the files it had just built, ~12 s of
// CPU at 1.26M rows) and keeps the answer; a file another connection wrote,
// before or after, is read in full. Not parallel: it counts the reads of
// the whole package.
func TestFreshCacheFileIsNotReadAgain(t *testing.T) {
	f := newFixture(t)
	keep := filepath.Join(f.dir, "home", QuickCheckKeptFile)
	c := f.open("fresh.db")
	p := filepath.Join(f.dir, "fresh.db")
	f.apply(c, "a", "1", f.memory(newMem(), newPrj(), "a row the build wrote"))
	if ran, ok := quickChecksSince(t, p, keep); ran != 0 || !ok {
		t.Fatalf("a file this process made and alone wrote: %d quick_check reads (ok %v), want none", ran, ok)
	}
	abs, _ := filepath.Abs(p)
	if _, kept := readQuickChecks(keep)[abs]; !kept {
		t.Fatal("the fresh file's ok answer was not kept for the next doctor")
	}
	// the close folds this process's WAL into the file: still its own writing
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if ran, ok := quickChecksSince(t, p, keep); ran != 0 || !ok {
		t.Fatalf("after the close that folded its WAL: %d quick_check reads (ok %v), want none", ran, ok)
	}

	// another handle writes the file it did not create: read in full
	other := f.open("fresh.db")
	f.apply(other, "b", "1", f.memory(newMem(), newPrj(), "a row of a second handle"))
	if ran, ok := quickChecksSince(t, p, keep); ran != 1 || !ok {
		t.Fatalf("a file another handle wrote: %d quick_check reads (ok %v), want 1", ran, ok)
	}

	// the creating handle sees another connection's commit, then writes
	// again: from then on the file is checked like any other
	c2 := f.open("shared.db")
	p2 := filepath.Join(f.dir, "shared.db")
	f.apply(c2, "a", "1", f.memory(newMem(), newPrj(), "first"))
	db, err := sql.Open(driverName, fileuri.URL(p2, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO "` + tblRefsStamp + `" (stamp) VALUES ('another writer')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	f.apply(c2, "a", "2", f.memory(newMem(), newPrj(), "second"))
	if ran, ok := quickChecksSince(t, p2, keep); ran != 1 || !ok {
		t.Fatalf("a created file another connection also wrote: %d quick_check reads (ok %v), want 1", ran, ok)
	}

	// another connection commits after the creating handle's last stamp,
	// then the handle closes: the close's new stamp is not taken as ours
	c3 := f.open("closed.db")
	p3 := filepath.Join(f.dir, "closed.db")
	f.apply(c3, "a", "1", f.memory(newMem(), newPrj(), "first"))
	db3, err := sql.Open(driverName, fileuri.URL(p3, ""))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db3.Exec(`INSERT INTO "` + tblRefsStamp + `" (stamp) VALUES ('another writer')`); err != nil {
		t.Fatal(err)
	}
	if err := db3.Close(); err != nil {
		t.Fatal(err)
	}
	if err := c3.Close(); err != nil {
		t.Fatal(err)
	}
	if ran, ok := quickChecksSince(t, p3, keep); ran != 1 || !ok {
		t.Fatalf("a created file another connection wrote before its close: %d quick_check reads (ok %v), want 1", ran, ok)
	}
}

// TestBulkFillRefillsMetadataInParallel: the end of a bulk fill reads the
// metadata refill through parallel read-only connections (bug hunt H-394,
// devco:D-1132) and leaves the file exactly as the row-by-row build does,
// `_row_meta_src` included. Not parallel: it lowers refillParallelMin so
// the small world takes the parallel path.
func TestBulkFillRefillsMetadataInParallel(t *testing.T) {
	old := refillParallelMin
	refillParallelMin = 1
	t.Cleanup(func() { refillParallelMin = old })
	f := newFixture(t)
	batches := freshWorld(f)
	// rows with metadata all along `_rows`, so every reader's range holds some
	key := must(ids.New[ids.MetaKey]())
	var spread []store.Row
	for i := range 64 {
		if i%3 == 0 {
			spread = append(spread, f.metaMemory(newMem(), fmt.Sprintf("spread row %d", i), map[ids.ID[ids.MetaKey]]string{
				key: fmt.Sprintf(`{"name":"step","scope":"repo","v":"s%d"}`, i),
			}))
			continue
		}
		spread = append(spread, f.memory(newMem(), newPrj(), fmt.Sprintf("plain spread row %d", i)))
	}
	batches = append(batches, freshBatch{"c", "1", spread})
	bulk, rows := f.openBulk("bulk.db"), f.open("rows.db")
	ctx, session := store.WithBuildSession(f.ctx)
	for _, b := range batches {
		if err := bulk.Apply(ctx, b.source, b.rows, store.Cursor(b.cursor)); err != nil {
			t.Fatal(err)
		}
		f.apply(rows, b.source, b.cursor, b.rows...)
	}
	refillsMu.Lock()
	before := refillsParallel
	refillsMu.Unlock()
	if err := session.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	refillsMu.Lock()
	ran := refillsParallel - before
	refillsMu.Unlock()
	if ran != 1 {
		t.Fatalf("the fill's end refilled the metadata in parallel %d times, want 1", ran)
	}
	if n := count(t, bulk, `SELECT COUNT(*) FROM "`+tblRowMetaSrc+`"`); n < 22 {
		t.Fatalf("the world holds %d rows with metadata, want at least 22", n)
	}
	sameCache(t, f, bulk, rows)
}

// TestBulkFillReadsItsEndAhead: the end of a bulk fill reads the task
// closure and the metadata refill on read-only connections while the
// writer builds the deferred indexes (bug hunt H-400, devco:D-1138), and
// leaves the file exactly as the row-by-row build does: the closure of a
// chain, a cycle and a task held by two sources included. Not parallel:
// it lowers refillParallelMin so the small world reads ahead.
func TestBulkFillReadsItsEndAhead(t *testing.T) {
	old := refillParallelMin
	refillParallelMin = 1
	t.Cleanup(func() { refillParallelMin = old })
	f := newFixture(t)
	batches := freshWorld(f)
	chain := []ids.AnyID{newTsk(), newTsk(), newTsk(), newTsk()}
	loopA, loopB := newTsk(), newTsk()
	var tasks []store.Row
	for i, id := range chain {
		parent := ""
		if i > 0 {
			parent = chain[i-1].String()
		}
		tasks = append(tasks, f.taskRow(id, parent, "", false))
	}
	tasks = append(tasks, f.taskRow(loopA, loopB.String(), "", false), f.taskRow(loopB, loopA.String(), "", false))
	for i := range 40 {
		tasks = append(tasks, f.memory(newMem(), newPrj(), fmt.Sprintf("plain ahead row %d", i)))
	}
	batches = append(batches, freshBatch{"c", "1", tasks}, freshBatch{"d", "1", []store.Row{f.taskRow(chain[2], "", "", false)}})
	bulk, rows := f.openBulk("bulk.db"), f.open("rows.db")
	ctx, session := store.WithBuildSession(f.ctx)
	for _, b := range batches {
		if err := bulk.Apply(ctx, b.source, b.rows, store.Cursor(b.cursor)); err != nil {
			t.Fatal(err)
		}
		f.apply(rows, b.source, b.cursor, b.rows...)
	}
	aheadReads.Lock()
	tree, meta := aheadReads.tree, aheadReads.meta
	aheadReads.Unlock()
	if err := session.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	aheadReads.Lock()
	tree, meta = aheadReads.tree-tree, aheadReads.meta-meta
	aheadReads.Unlock()
	if tree != 1 || meta != 1 {
		t.Fatalf("the fill's end used %d closure and %d metadata reads made beside its index builds, want 1 and 1", tree, meta)
	}
	if n := count(t, bulk, `SELECT COUNT(*) FROM "`+tblTaskTree+`" WHERE depth = 3`); n < 1 {
		t.Fatalf("the closure holds no depth-3 row: the chain was not walked")
	}
	sameCache(t, f, bulk, rows)
}

// TestClosureOfMatchesRefresh: the closure computed beside the writer
// holds exactly the rows refreshTaskTree inserts for the same nodes, one
// per (ancestor, descendant), sorted by task_tree's key.
func TestClosureOfMatchesRefresh(t *testing.T) {
	nodes := []tasktree.Node{{ID: "a"}, {ID: "b", Parent: "a"}, {ID: "c", Parent: "b"}, {ID: "x", Parent: "y"}, {ID: "y", Parent: "x"}, {ID: "z", Parent: "gone"}}
	tr := tasktree.Build(nodes)
	var want []string
	for _, n := range nodes {
		want = append(want, n.ID+">"+n.ID+"@0")
		for d, a := range tr.Ancestors(n.ID) {
			want = append(want, a+">"+n.ID+"@"+strconv.Itoa(d+1))
		}
	}
	slices.Sort(want)
	var got []string
	for _, r := range closureOf(tr, nodes) {
		got = append(got, r.ancestor+">"+r.descendant+"@"+strconv.Itoa(r.depth))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("closure beside the writer:\n%v\nrefreshTaskTree's rows:\n%v", got, want)
	}
}

// TestBulkFillPageCacheStaysSmall: the writer's page cache during a bulk
// fill is at most 16 MB (bug hunt H-400, devco:D-1138): it lives outside
// Go's heap, beside the build's soft limit, and 64 MB put ~90 MB on a
// 126k-row store's first doctor for no time gained; the fill's end puts
// SQLite's own back.
func TestBulkFillPageCacheStaysSmall(t *testing.T) {
	f := newFixture(t)
	bulk := f.openBulk("bulk.db")
	ctx, session := store.WithBuildSession(f.ctx)
	b := freshWorld(f)[0]
	if err := bulk.Apply(ctx, b.source, b.rows, store.Cursor(b.cursor)); err != nil {
		t.Fatal(err)
	}
	if !bulk.deferring {
		t.Fatal("the Apply started no bulk fill")
	}
	var kib int64
	if err := bulk.db.QueryRowContext(f.ctx, `PRAGMA cache_size`).Scan(&kib); err != nil {
		t.Fatal(err)
	}
	if kib >= 0 || -kib > 16<<10 {
		t.Fatalf("the writer's page cache during a fill is cache_size %d, want at most 16 MB (-16384)", kib)
	}
	if err := session.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	if err := bulk.db.QueryRowContext(f.ctx, `PRAGMA cache_size`).Scan(&kib); err != nil {
		t.Fatal(err)
	}
	if strconv.FormatInt(kib, 10) != defaultCacheSize {
		t.Fatalf("after the fill the page cache is cache_size %d, want SQLite's own %s", kib, defaultCacheSize)
	}
}
