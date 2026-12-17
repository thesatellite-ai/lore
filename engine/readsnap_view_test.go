package engine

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

// TestReadSnapshotTouchMovesInPlace: using a kept read moves it to the
// newest end of the snapshot's list without allocating, the others keep
// their order (bug hunt H-395, devco:D-1133: touch rebuilt the list on
// every use, ~530 MB of a 19-folder store's lore doctor).
func TestReadSnapshotTouchMovesInPlace(t *testing.T) {
	s := &readSnapshot{}
	fills := make([]*snapFill, 50)
	for i := range fills {
		fills[i] = &snapFill{}
		s.kept = append(s.kept, snapKept{f: fills[i], size: int64(i)})
	}
	s.touch(fills[10])
	if got := s.kept[len(s.kept)-1].f; got != fills[10] {
		t.Fatal("the read used last is not the newest")
	}
	for i, k := range s.kept[:len(s.kept)-1] {
		want := i
		if i >= 10 {
			want = i + 1
		}
		if k.f != fills[want] {
			t.Fatalf("kept[%d] is fill %d's neighbour, the order of the others changed", i, want)
		}
	}
	i := 0
	if n := testing.AllocsPerRun(200, func() { s.touch(fills[i%len(fills)]); i++ }); n != 0 {
		t.Fatalf("touch allocated %.1f times per use, want 0", n)
	}
	if len(s.kept) != len(fills) {
		t.Fatalf("%d kept reads after touching, want %d", len(s.kept), len(fills))
	}
}

// TestTableViewsShareRowsCallersGetCopies: under a read snapshot a
// reader that only looks (readTableView) shares the kept rows of a table
// read, never a copy of them, and cannot grow them in place; readTable and
// readOneTable still hand each caller its own slice, so writing into it
// changes no later read (bug hunt H-395, devco:D-1133: each read copied
// the kept rows, ~280 MB of a 19-folder store's lore doctor).
func TestTableViewsShareRowsCallersGetCopies(t *testing.T) {
	reg, err := schema.NewRegistry(schema.Builtin()...)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := scan.NewRegexScanner(nil)
	if err != nil {
		t.Fatal(err)
	}
	def, _ := reg.Table(schema.TableMemories)
	data := memstore.NewData()
	var changes []store.Change
	for _, body := range []string{"first note", "second note"} {
		sr, err := store.FromRow(row.Row{Table: schema.TableMemories, ID: mustID(t, def.Prefix), HLC: hlc.Next(hlc.HLC{}, time.Now(), testActor), Fields: map[string]value.Value{"body": txt(body)}})
		if err != nil {
			t.Fatal(err)
		}
		changes = append(changes, store.Change{Row: sr})
	}
	if err := data.Open(store.OpenOptions{}).Write(context.Background(), changes); err != nil {
		t.Fatal(err)
	}
	e, err := New(WithCache(newFakeCache()), WithRegistry(reg), WithScanner(sc), WithActor(testActor), WithAudit(&auditLog{}),
		WithStore(Attached{Name: store.SourceRepo, Backend: anyReadBackend{data.Open(store.OpenOptions{}), &atomic.Int64{}}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, snap := range []struct {
		name string
		ctx  context.Context
	}{{"full snapshot", WithReadSnapshot(context.Background())}, {"table snapshot", WithTableSnapshot(context.Background())}} {
		ctx := snap.ctx
		own, err := e.readTable(ctx, store.SourceRepo, schema.TableMemories) // the first read hides and keeps the table
		if err != nil || len(own) != 2 {
			t.Fatalf("%s: readTable: %d rows, %v", snap.name, len(own), err)
		}
		v1, err := e.readTableView(ctx, store.SourceRepo, schema.TableMemories)
		if err != nil {
			t.Fatal(err)
		}
		v2, err := e.readTableView(ctx, store.SourceRepo, schema.TableMemories)
		if err != nil || len(v1) != 2 || len(v2) != 2 {
			t.Fatalf("%s: views of %d and %d rows, %v", snap.name, len(v1), len(v2), err)
		}
		if &v1[0] != &v2[0] {
			t.Fatalf("%s: two views of the kept table are copies, want the kept rows shared", snap.name)
		}
		if cap(v1) != len(v1) {
			t.Fatalf("%s: a view has room to grow in place (cap %d, len %d)", snap.name, cap(v1), len(v1))
		}
		again, err := e.readTable(ctx, store.SourceRepo, schema.TableMemories)
		if err != nil {
			t.Fatal(err)
		}
		if &again[0] == &v1[0] {
			t.Fatalf("%s: readTable handed out the kept rows, want the caller's own copy", snap.name)
		}
		want := v1[0]
		again[0] = store.Row{}
		one, err := readOneTable(ctx, e.stores[store.SourceRepo], schema.TableMemories)
		if err != nil || len(one) != 2 {
			t.Fatalf("%s: readOneTable: %d rows, %v", snap.name, len(one), err)
		}
		one[1] = store.Row{}
		after, err := e.readTableView(ctx, store.SourceRepo, schema.TableMemories)
		if err != nil {
			t.Fatal(err)
		}
		if after[0].ID != want.ID || after[1].ID.IsZero() {
			t.Fatalf("%s: writing into a caller's rows changed the kept table", snap.name)
		}
	}
}
