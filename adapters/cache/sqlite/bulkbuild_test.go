package sqlite

import (
	"context"
	"fmt"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/internal/testtime"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// bulkbuild_test.go — devco:D-1119 (bug hunt H-294): a cache file filled
// from nothing inside a store.BuildSession drops the indexes no Apply
// reads, the task closure and `_rows`' triggers until the session ends.
// What it holds at the end must be exactly what the row-by-row build of
// the same batches holds: every table row for row (the task closure, the
// metadata copy and the change generation included), the same schema
// (every index and trigger back, with the same definition), FTS contents
// and matches, and nothing left in tblDeferred.

// openBulk is f.open of a handle whose Applies of any size start a bulk
// fill (the tests' batches are smaller than bulkMinRows).
func (f *fixture) openBulk(name string) *Cache {
	c := f.open(name)
	c.bulkAny = true
	return c
}

// schemaOf lists c's schema objects as "type|name|sql", sorted.
func schemaOf(t *testing.T, c *Cache) []string {
	t.Helper()
	return strings1(t, c, `SELECT type || '|' || name || '|' || coalesce(sql, '') FROM sqlite_master WHERE name NOT LIKE ? ORDER BY 1`, "sqlite_%")
}

// sameCache fails when got differs from want in any table, in its schema,
// or in what a few searches find.
func sameCache(t *testing.T, f *fixture, got, want *Cache) {
	t.Helper()
	if d := firstDiff(dumpCache(t, got), dumpCache(t, want)); d != "" {
		t.Fatalf("the bulk fill holds other rows than the row-by-row build:\n%s", d)
	}
	if d := firstDiff(schemaOf(t, got), schemaOf(t, want)); d != "" {
		t.Fatalf("the bulk fill left another schema than the row-by-row build:\n%s", d)
	}
	for _, fts := range ftsTables(t, got) {
		if _, err := got.db.ExecContext(context.Background(), `INSERT INTO "`+fts+`" ("`+fts+`") VALUES ('integrity-check')`); err != nil {
			t.Fatalf("%s integrity: %v", fts, err)
		}
	}
	for _, q := range []string{"gateway", "urgent", "ıstanbul", "東京", "queue", "hub", "edition"} {
		g := must(got.Search(f.ctx, schema.TableMemories, q, 50))
		w := must(want.Search(f.ctx, schema.TableMemories, q, 50))
		if !slices.Equal(g, w) {
			t.Fatalf("search %q: bulk fill %v, row-by-row %v", q, g, w)
		}
	}
	if n := count(t, got, `SELECT COUNT(*) FROM "`+tblDeferred+`"`); n != 0 {
		t.Fatalf("%d steps of the fill are still left in %s", n, tblDeferred)
	}
}

// pending is what a fill has left for its end in c's file.
func pending(t *testing.T, c *Cache) int {
	t.Helper()
	return count(t, c, `SELECT COUNT(*) FROM "`+tblDeferred+`"`)
}

func TestBulkFillMatchesRowByRowBuild(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	batches := freshWorld(f)
	// one more source whose tasks hang under each other, so the closure the
	// fill computes at its end has depth, and a copy of a row source a holds with a reference (copied ids: an
	// id the fill stored must take the replace path in another source)
	top, mid := newTsk(), newTsk()
	cited, copied := batches[0].rows[1].ID, batches[2].rows[4].ID
	batches = append(batches, freshBatch{"d", "1", []store.Row{
		f.taskRow(newTsk(), mid.String(), "a", false),
		f.taskRow(mid, top.String(), "b", false),
		f.taskRow(top, "", "c", false),
		f.memory(copied, newPrj(), "the copy in d citing ${ref:"+cited.String()+"}"),
	}})
	bulk, rows := f.openBulk("bulk.db"), f.open("rows.db")
	ctx, session := store.WithBuildSession(f.ctx)
	for i, b := range batches {
		if err := bulk.Apply(ctx, b.source, b.rows, store.Cursor(b.cursor)); err != nil {
			t.Fatal(err)
		}
		f.apply(rows, b.source, b.cursor, b.rows...)
		if i == 0 {
			// the fill runs without the write-only indexes and triggers
			if n := pending(t, bulk); n == 0 {
				t.Fatal("the first Apply of a session into an empty file left nothing for the end: no bulk fill")
			}
			for _, name := range []string{"ix__rows_id", "ix__rows_tbl", "ix_memories__2", "_row_meta_src_ins", "_rows_gen_ins"} { // __2: (project_id, repo_id); __0 (_source) is never built (devco:D-1147)
				if n := count(t, bulk, `SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, name); n != 0 {
					t.Fatalf("%s is still there during the fill", name)
				}
			}
			if n := count(t, bulk, `SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, "ix_memories__1"); n != 1 {
				t.Fatal("the fill dropped the typed table's id index, which the cited text of ${row:<id>} reads")
			}
		}
	}
	if err := session.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	sameCache(t, f, bulk, rows)
	// the world reaches the deferred work: tasks with a parent, metadata
	for q, least := range map[string]int{
		`SELECT COUNT(*) FROM "` + tblTaskTree + `" WHERE depth > 0`: 1,
		`SELECT COUNT(*) FROM "` + tblRowMetaSrc + `"`:               1,
		`SELECT n FROM "` + tblRowsGen + `"`:                         10,
	} {
		if n := count(t, bulk, q); n < least {
			t.Errorf("%s = %d, want at least %d (the world must reach this path)", q, n, least)
		}
	}
	// a write after the fill goes the usual way (indexes, closure, triggers)
	more := []store.Row{f.taskRow(newTsk(), "", "z", false), f.memory(newMem(), newPrj(), "after the fill")}
	if err := bulk.Apply(ctx, "c", more, "1"); err != nil {
		t.Fatal(err)
	}
	f.apply(rows, "c", "1", more...)
	sameCache(t, f, bulk, rows)
}

// TestBulkFillNotForAFewRows: an Apply of fewer than bulkMinRows rows into
// an empty file in a session (a store folder with no rows, or a few, that
// every command refreshes) fills row by row: a bulk fill would drop and
// rebuild every index, trigger and the task closure on each command (the
// recall bench's cold calls went from about 165 to 260 ms that way).
func TestBulkFillNotForAFewRows(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	c := f.open("c.db")
	ctx, session := store.WithBuildSession(f.ctx)
	before := schemaOf(t, c)
	for i, rows := range [][]store.Row{nil, {f.memory(newMem(), newPrj(), "one note")}} {
		if err := c.Apply(ctx, store.Source(fmt.Sprintf("folder%d", i)), rows, "1"); err != nil {
			t.Fatal(err)
		}
		if n := pending(t, c); n != 0 || c.deferring {
			t.Fatalf("an Apply of %d rows into an empty file began a bulk fill (%d steps left)", len(rows), n)
		}
		if got := schemaOf(t, c); !slices.Equal(got, before) {
			t.Fatalf("an Apply of %d rows into an empty file changed the schema", len(rows))
		}
	}
	if err := session.Finish(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestBulkFillOnlyFromNothing: a session over a file that holds more rows
// than the Apply brings, or an Apply outside a session, fills row by row
// as before.
func TestBulkFillOnlyFromNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	batches := freshWorld(f)
	c := f.openBulk("c.db")
	f.apply(c, batches[0].source, batches[0].cursor, batches[0].rows...) // no session
	if n := pending(t, c); n != 0 {
		t.Fatalf("an Apply outside a session left %d steps for later", n)
	}
	ctx, session := store.WithBuildSession(f.ctx)
	if err := c.Apply(ctx, batches[1].source, batches[1].rows, store.Cursor(batches[1].cursor)); err != nil {
		t.Fatal(err)
	}
	if n := pending(t, c); n != 0 || c.deferring {
		t.Fatalf("a session over a file holding rows began a bulk fill (%d steps left)", n)
	}
	if err := session.Finish(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestBulkFillOverAFewRowsMatchesRowByRowBuild: a cold build's first
// sources are often small and fill the file before the big ones; a fill
// still starts over them (the file holds no more rows than the Apply
// brings), seeded with their ids, and ends with exactly what the
// row-by-row build holds, a row held by both a small source and a filled
// one included.
func TestBulkFillOverAFewRowsMatchesRowByRowBuild(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	batches := freshWorld(f)
	small := []store.Row{f.memory(newMem(), newPrj(), "a small folder's note"), batches[0].rows[0]} // the second (citing a row): an id the fill brings too
	bulk, rows := f.openBulk("bulk.db"), f.open("rows.db")
	for _, c := range []*Cache{bulk, rows} {
		f.apply(c, "small", "1", small...) // no session: before the build
	}
	ctx, session := store.WithBuildSession(f.ctx)
	for i, b := range batches {
		if err := bulk.Apply(ctx, b.source, b.rows, store.Cursor(b.cursor)); err != nil {
			t.Fatal(err)
		}
		if i == 0 && !bulk.deferring {
			t.Fatal("no bulk fill began over a file holding 2 rows")
		}
		f.apply(rows, b.source, b.cursor, b.rows...)
	}
	if err := session.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	sameCache(t, f, bulk, rows)
}

// TestBulkFillLeftUnfinishedIsCompletedOnOpen: a fill whose session never
// ends (the process died) writes no stamp, so the next open of the file
// reads it fully and completes the work the fill left.
func TestBulkFillLeftUnfinishedIsCompletedOnOpen(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	batches := freshWorld(f)
	bulk, rows := f.openBulk("bulk.db"), f.open("rows.db")
	ctx, _ := store.WithBuildSession(f.ctx) // never finished
	for _, b := range batches {
		if err := bulk.Apply(ctx, b.source, b.rows, store.Cursor(b.cursor)); err != nil {
			t.Fatal(err)
		}
		f.apply(rows, b.source, b.cursor, b.rows...)
	}
	if _, err := os.Stat(stampPath(bulk.writes.path)); !os.IsNotExist(err) {
		t.Fatalf("a pending fill left a stamp beside the file (%v): the next open would trust it", err)
	}
	// the process dies: nothing more runs on this handle
	bulk.deferring, bulk.fill = false, nil
	if err := bulk.Close(); err != nil {
		t.Fatal(err)
	}
	again := f.open("bulk.db")
	if err := again.ensureInit(f.ctx); err != nil {
		t.Fatal(err)
	}
	sameCache(t, f, again, rows)
}

// TestBulkFillStopsWhenAnotherConnectionWrites: another connection's
// commit during the fill (another lore process) ends the bulk mode: the
// fill's ids no longer tell what the file holds, so the next Apply
// completes the left work and goes on row by row.
func TestBulkFillStopsWhenAnotherConnectionWrites(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	batches := freshWorld(f)
	bulk, rows := f.openBulk("bulk.db"), f.open("rows.db")
	ctx, session := store.WithBuildSession(f.ctx)
	if err := bulk.Apply(ctx, batches[0].source, batches[0].rows, store.Cursor(batches[0].cursor)); err != nil {
		t.Fatal(err)
	}
	f.apply(rows, batches[0].source, batches[0].cursor, batches[0].rows...)
	// another process writes a source the fill never saw, sharing an id
	other := f.open("bulk.db")
	shared := batches[1].rows[0] // the id source a holds too
	f.apply(other, "z", "1", shared)
	f.apply(rows, "z", "1", shared)
	for _, b := range batches[1:] {
		if err := bulk.Apply(ctx, b.source, b.rows, store.Cursor(b.cursor)); err != nil {
			t.Fatal(err)
		}
		f.apply(rows, b.source, b.cursor, b.rows...)
	}
	if bulk.deferring {
		t.Fatal("the fill went on in bulk after another connection wrote the file")
	}
	if err := session.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	sameCache(t, f, bulk, rows)
}

// TestBulkFillLooksUpNoHeldIDs: a fill answers "does another source hold
// this id" from the ids it stored, so a build of several fresh sources
// runs no lookup and keeps no `_rows` id index; outside a session every
// row of the second and later sources is looked up. Not parallel: it
// reads the package's lookup counter.
func TestBulkFillLooksUpNoHeldIDs(t *testing.T) {
	f := newFixture(t)
	prj := newPrj()
	shared := newMem()
	var sources [][]store.Row
	for s := range 3 {
		var rows []store.Row
		for i := range 50 {
			rows = append(rows, f.memory(newMem(), prj, fmt.Sprintf("note %d of source %d", i, s)))
		}
		if s > 0 {
			rows = append(rows, f.memory(shared, prj, fmt.Sprintf("shared, as source %d has it", s)))
		}
		sources = append(sources, rows)
	}
	build := func(c *Cache, ctx context.Context) int64 {
		before := heldLookups.Load()
		for s, rows := range sources {
			if err := c.Apply(ctx, store.Source(fmt.Sprintf("s%d", s)), rows, "1"); err != nil {
				t.Fatal(err)
			}
		}
		return heldLookups.Load() - before
	}
	ctx, session := store.WithBuildSession(f.ctx)
	bulk, rows := f.openBulk("bulk.db"), f.open("rows.db")
	if n := build(bulk, ctx); n != 0 {
		t.Fatalf("a bulk fill of 3 fresh sources ran %d held-id lookups, want 0", n)
	}
	if n := build(rows, f.ctx); n < 100 {
		t.Fatalf("the row-by-row build ran %d held-id lookups, want at least 100 (the test must tell the two apart)", n)
	}
	if err := session.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	sameCache(t, f, bulk, rows)
}

// buildBudget126k is the gate's bar for filling a cache file from nothing
// with 126,000 rows (21 sources of 5,000 memories and 1,000 tasks, every
// memory with its own words) through Apply in one build session, the
// session's Finish included: under twice what it takes on the gate machine
// under load (10.7 s; 10.0 s with the full-text index built on a side
// file, devco:D-1134; the row-by-row build of the same rows 16.3 s; the
// end's closure and metadata read beside its index builds, devco:D-1138:
// 8.8-9.1 -> 7.9-8.3 s on the dev box), and
// testtime.SpeedBar stretches it on a slower machine. A build that grew
// faster than the rows (a per-row lookup or rebuild that scans what the
// file already holds) is over it at once.
const buildBudget126k = 16 * time.Second

// TestBulkFill126kRowsWithinBudget: the writer's half of a cold first
// build of a 1.26M-row store, at a tenth of the size (bug hunt H-294,
// devco:D-1119), its full-text index built on a side file and copied in
// at the end (bug hunt H-396, devco:D-1134).
func TestBulkFill126kRowsWithinBudget(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a 126k-row cache")
	}
	if raceDetector {
		t.Skip("a speed bar measures the race detector's instrumentation, not the build")
	}
	f := newFixture(t)
	prj := newPrj()
	var sources [][]store.Row
	n := 0
	for s := range 21 {
		var rows []store.Row
		var parent ids.AnyID
		for i := range 5000 {
			n++
			rows = append(rows, f.memory(newMem(), prj, fmt.Sprintf("note %d of folder %d: the gateway word%d retries twice, then pages the person on call about deploy %d", i, s, n%997, n%31)))
			if i%5 == 0 {
				tsk := newTsk()
				p := ""
				if i%25 != 0 {
					p = parent.String()
				} else {
					parent = tsk
				}
				rows = append(rows, f.taskRow(tsk, p, "", false))
			}
		}
		sources = append(sources, rows)
	}
	c := f.open("big.db")
	ctx, session := store.WithBuildSession(f.ctx)
	start := time.Now()
	for s, rows := range sources {
		if err := c.Apply(ctx, store.Source(fmt.Sprintf("folder%02d", s)), rows, "1"); err != nil {
			t.Fatal(err)
		}
	}
	if err := session.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	if c.sideCopies != 1 {
		t.Fatalf("the fill took %d side indexes, want 1: its FTS rows were written by the cache writer", c.sideCopies)
	}
	if got := count(t, c, `SELECT COUNT(*) FROM _rows`); got != 126000 {
		t.Fatalf("the cache holds %d rows, want 126000", got)
	}
	if bar := testtime.SpeedBar(buildBudget126k); took > bar {
		t.Fatalf("filling the cache with 126,000 rows took %v, over the bar of %v (devco:D-1119)", took, bar)
	}
	t.Logf("126,000 rows in %v", took)
}
