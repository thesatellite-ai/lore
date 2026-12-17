package engine

// devco:D-1130 (bug hunt H-392): lore doctor lists each table of every
// attached store, and each List reads the table of every other store too
// (hideMoveLeftovers); every one of those reads hid purged and trashed
// rows again. Under a snapshot each store's table is hidden once, and a
// write through the engine makes the next read hide it again.

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/logic/scan"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/store/memstore"
)

func TestReadTableHidesEachStoresTableOncePerSnapshot(t *testing.T) {
	reg, err := schema.NewRegistry(schema.Builtin()...)
	if err != nil {
		t.Fatal(err)
	}
	names := []store.Source{store.SourceRepo, "kb", "ops"}
	sc, err := scan.NewRegexScanner(nil)
	if err != nil {
		t.Fatal(err)
	}
	opts := []Option{WithCache(newFakeCache()), WithRegistry(reg), WithScanner(sc), WithActor(testActor), WithAudit(&auditLog{})}
	def, _ := reg.Table(schema.TableMemories)
	note := func(body string) store.Row {
		t.Helper()
		sr, err := store.FromRow(row.Row{Table: schema.TableMemories, ID: mustID(t, def.Prefix), HLC: hlc.Next(hlc.HLC{}, time.Now(), testActor), Fields: map[string]value.Value{"body": txt(body)}})
		if err != nil {
			t.Fatal(err)
		}
		return sr
	}
	for _, n := range names {
		data := memstore.NewData()
		if err := data.Open(store.OpenOptions{}).Write(context.Background(), []store.Change{{Row: note("a note in " + string(n))}}); err != nil {
			t.Fatal(err)
		}
		opts = append(opts, WithStore(Attached{Name: n, Backend: anyReadBackend{data.Open(store.OpenOptions{}), &atomic.Int64{}}}))
	}
	e, err := New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	listAll := func(ctx context.Context, want map[store.Source]int) {
		t.Helper()
		for range 3 {
			for _, n := range names {
				rows, err := e.List(ctx, n, schema.TableMemories)
				if w := max(want[n], 1); err != nil || len(rows) != w {
					t.Fatalf("list %s: %d rows, %v; want %d", n, len(rows), err, w)
				}
			}
		}
	}
	kbRows := 1
	for _, snap := range []struct {
		name string
		ctx  context.Context
	}{{"full snapshot", WithReadSnapshot(context.Background())}, {"table snapshot", WithTableSnapshot(context.Background())}} {
		ctx := snap.ctx
		want := map[store.Source]int{"kb": kbRows}
		before := shownBuilds.Load()
		listAll(ctx, want) // a full snapshot fills on its first whole-store read; reads are one table here
		if got := shownBuilds.Load() - before; got != int64(len(names)) {
			t.Fatalf("%s: hid %d tables for 9 lists of 3 stores, want %d (each store's table once)", snap.name, got, len(names))
		}
		// a write through the engine drops that store's reads: the next
		// list hides its table again and sees the new row
		kb, _ := e.attached("kb")
		if err := e.writeChanges(ctx, kb, []store.Change{{Row: note("another note")}}, nil); err != nil {
			t.Fatal(err)
		}
		kbRows++
		want["kb"] = kbRows
		before = shownBuilds.Load()
		listAll(ctx, want)
		if got := shownBuilds.Load() - before; got != 1 {
			t.Fatalf("%s: after a write to kb, hid %d tables, want 1 (kb's again)", snap.name, got)
		}
	}
}
