package sqlite

import (
	"database/sql"
	"errors"
	"os"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// sideWorld is freshWorld with a fourth source big enough to queue more
// than one FTS batch, so the side gets several statements of one Apply.
func sideWorld(f *fixture) []freshBatch {
	batches := freshWorld(f)
	var big []store.Row
	prj := newPrj()
	for i := range ftsBatch + 50 {
		big = append(big, f.memory(newMem(), prj, "bulk note "+string(rune('a'+i%26))+" gateway queue edition"))
	}
	return append(batches, freshBatch{"d", "1", big})
}

// TestBulkFillBuildsFTSOnASideFile is devco:D-1134 (bug hunt H-396): a
// cache filled from nothing in a build session writes its FTS rows on a
// side file, on another connection, while the one cache writer applies
// the rows: the cache's own FTS tables stay empty during the fill and
// FinishBuild copies the side's index in. The cache then holds exactly
// what a row-by-row build holds (every table, the searches, SQLite's FTS
// integrity check) and the side file is gone. A search before the fill
// (this connection read the empty index) must not leave it stale.
func TestBulkFillBuildsFTSOnASideFile(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	batches := sideWorld(f)
	bulk, rows := f.openBulk("bulk.db"), f.open("rows.db")
	if _, err := bulk.Search(f.ctx, schema.TableMemories, "gateway", 5); err != nil {
		t.Fatal(err)
	}
	ctx, session := store.WithBuildSession(f.ctx)
	for i, b := range batches {
		if err := bulk.Apply(ctx, b.source, b.rows, store.Cursor(b.cursor)); err != nil {
			t.Fatal(err)
		}
		f.apply(rows, b.source, b.cursor, b.rows...)
		if bulk.side == nil {
			t.Fatalf("after batch %d: the fill has no FTS side", i+1)
		}
		if _, err := os.Stat(bulk.side.path); err != nil {
			t.Fatalf("after batch %d: side file: %v", i+1, err)
		}
		if n := count(t, bulk, `SELECT COUNT(*) FROM "_fts_memories_docsize"`); n != 0 {
			t.Fatalf("after batch %d: the cache's own memories FTS holds %d rows during the fill", i+1, n)
		}
	}
	side := bulk.side.path
	if err := session.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	if bulk.sideCopies != 1 {
		t.Fatalf("FinishBuild took %d side indexes, want 1", bulk.sideCopies)
	}
	if _, err := os.Stat(side); !os.IsNotExist(err) {
		t.Fatalf("the side file is still there after the fill: %v", err)
	}
	sameCache(t, f, bulk, rows)
	if n := count(t, bulk, `SELECT COUNT(*) FROM "`+tblDeferred+`"`); n != 0 {
		t.Fatalf("%d steps of the fill are still left", n)
	}
	// a write after the fill indexes in place, as usual
	more := []store.Row{f.memory(newMem(), newPrj(), "after the fill gateway")}
	f.apply(bulk, "c", "1", more...)
	f.apply(rows, "c", "1", more...)
	sameCache(t, f, bulk, rows)
}

// TestFTSSideFillCompletedElsewhereRefills is devco:D-1134: a fill whose
// process stopped before FinishBuild (its side file never copied) is
// completed by the next open of the file, which cannot trust the cache's
// FTS tables: it fills them again from `_rows`, so the cache answers as a
// row-by-row build does.
func TestFTSSideFillCompletedElsewhereRefills(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	batches := sideWorld(f)
	bulk, rows := f.openBulk("bulk.db"), f.open("rows.db")
	ctx, _ := store.WithBuildSession(f.ctx)
	for _, b := range batches {
		if err := bulk.Apply(ctx, b.source, b.rows, store.Cursor(b.cursor)); err != nil {
			t.Fatal(err)
		}
		f.apply(rows, b.source, b.cursor, b.rows...)
	}
	if bulk.side == nil {
		t.Fatal("the fill has no FTS side")
	}
	// the process stops: no FinishBuild, no Close (which would finish the
	// fill), the side never copied
	bulk.side.discard()
	bulk.side, bulk.deferring = nil, false
	again := f.open("bulk.db")
	sameCache(t, f, again, rows)
	if n := count(t, again, `SELECT COUNT(*) FROM "`+tblDeferred+`"`); n != 0 {
		t.Fatalf("%d steps of the fill are still left", n)
	}
}

// TestFTSSideFailureRefillsInPlace is devco:D-1134: when the side builder
// fails (a full disk, a broken file), FinishBuild copies nothing and fills
// the FTS tables again from `_rows` in its own transaction; and a cache
// transaction that rolls back takes its side statements with it.
func TestFTSSideFailureRefillsInPlace(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"builder fails", "transaction rolls back"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			batches := sideWorld(f)
			bulk, rows := f.openBulk("bulk.db"), f.open("rows.db")
			ctx, session := store.WithBuildSession(f.ctx)
			for i, b := range batches {
				if err := bulk.Apply(ctx, b.source, b.rows, store.Cursor(b.cursor)); err != nil {
					t.Fatal(err)
				}
				f.apply(rows, b.source, b.cursor, b.rows...)
				if i != 1 || bulk.side == nil {
					continue
				}
				p := bulk.st.plans[schema.TableMemories]
				switch how {
				case "builder fails":
					bulk.side.begin()
					bulk.side.send("INSERT INTO no_such_table VALUES (1)", "")
				default:
					// a transaction that sent a row for rowid 999999 and failed
					cells := `[999999,"mem_gone","a"`
					for range p.def.FTS {
						cells += `,"rolled back words"`
					}
					err := bulk.inTx(f.ctx, func(tx *sql.Tx) error {
						s := sideOf(tx)
						s.begin()
						s.send(p.sql.sideInsertMany, "["+cells+"]]")
						return errRolledBack
					})
					if err == nil {
						t.Fatal("the transaction did not fail")
					}
				}
			}
			if err := session.Finish(ctx); err != nil {
				t.Fatal(err)
			}
			sameCache(t, f, bulk, rows)
			if n := count(t, bulk, `SELECT COUNT(*) FROM "_fts_memories" WHERE rowid = 999999`); n != 0 {
				t.Fatal("a rolled-back transaction's FTS row is in the cache")
			}
		})
	}
}

var errRolledBack = errors.New("rolled back on purpose")

// TestFTSSideTableRefilledMidFill is devco:D-1134: a table whose
// definition changes during a fill (a kind row makes the fill sync its
// tables, and this table's recorded fingerprint no longer matches) is
// dropped and filled again in place from `_rows`, with new rowids. Its
// FTS rows on the side are then stale: the side stops building that table
// and FinishBuild keeps the in-place index, so the cache still answers as
// a row-by-row build does.
func TestFTSSideTableRefilledMidFill(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	batches := sideWorld(f)
	bulk, rows := f.openBulk("bulk.db"), f.open("rows.db")
	ctx, session := store.WithBuildSession(f.ctx)
	fts := ftsPrefix + schema.TableMemories
	for i, b := range batches {
		if err := bulk.Apply(ctx, b.source, b.rows, store.Cursor(b.cursor)); err != nil {
			t.Fatal(err)
		}
		f.apply(rows, b.source, b.cursor, b.rows...)
		if i != 1 {
			continue
		}
		if !bulk.side.routes(fts) {
			t.Fatalf("%s is not built on the side", fts)
		}
		// memories' definition differs from what the file recorded
		if _, err := bulk.db.ExecContext(f.ctx, `UPDATE "`+tblTables+`" SET fingerprint = 'changed' WHERE name = ?`, schema.TableMemories); err != nil {
			t.Fatal(err)
		}
		kind := []store.Row{f.kindRow(must(ids.New[ids.Kind]()), "server")}
		if err := bulk.Apply(ctx, store.SourceRepo, kind, store.Cursor("k1")); err != nil {
			t.Fatal(err)
		}
		f.apply(rows, store.SourceRepo, "k1", kind...)
		if bulk.side.routes(fts) {
			t.Fatalf("%s is still built on the side after its refill in place", fts)
		}
	}
	if err := session.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	sameCache(t, f, bulk, rows)
}
