package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/logic/fileuri"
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
