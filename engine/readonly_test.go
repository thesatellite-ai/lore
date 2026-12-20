package engine

import (
	"context"
	"testing"

	"github.com/thesatellite-ai/lore/logic/scan"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestWritesRefusedRefusesEveryWrite is devco:D-1173 (bug hunt H-434): a
// git hook's check opens the stores read-only and skips the write gates of
// a full open (the writing actor's contact match, the left, contractor and
// bot gates). That is only safe while no write can go through such an
// engine: every write path (create, update, move, trash, the write
// funnel itself, a store sync) answers E_STORE_READ_ONLY, reads keep
// working, and the store holds what it held.
func TestWritesRefusedRefusesEveryWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := setup(t) // writable: the project and a note are written first
	note := f.memory(t, "the loading dock opens at six")
	reg, err := schema.NewRegistry(schema.Builtin()...)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := scan.NewRegexScanner(nil)
	if err != nil {
		t.Fatal(err)
	}
	refusal := errs.New(errs.StoreReadOnly, "a hook's check only reads")
	ro, err := New(
		WithStore(Attached{Name: store.SourceRepo, Backend: f.repo.Open(store.OpenOptions{})}),
		WithStore(Attached{Name: agency, Backend: f.agency.Open(store.OpenOptions{})}), // writable on its own: the engine-wide refusal decides
		WithCache(newFakeCache()), WithRegistry(reg), WithScanner(sc), WithActor(testActor), WithAudit(&auditLog{}),
		WithWritesRefused(refusal),
	)
	if err != nil {
		t.Fatal(err)
	}
	if ro.WritesRefused() == nil {
		t.Fatal("WritesRefused() = nil on an engine built WithWritesRefused")
	}
	count := func() int {
		t.Helper()
		rows, lerr := f.eng.List(ctx, store.SourceRepo, schema.TableMemories)
		if lerr != nil {
			t.Fatal(lerr)
		}
		return len(rows)
	}
	before := count()
	ref := Ref{Store: store.SourceRepo, Table: schema.TableMemories, ID: note.ID}
	refused := func(what string, err error) {
		t.Helper()
		if !errs.Has(err, errs.StoreReadOnly) {
			t.Errorf("%s through a read-only engine: %v, want E_STORE_READ_ONLY", what, err)
		}
	}
	_, err = ro.Create(ctx, "", schema.TableMemories, f.memFields("the night shift keeps the keys"))
	refused("create", err)
	_, err = ro.Create(ctx, agency, schema.TableMemories, f.memFields("the night shift keeps the keys"))
	refused("create in another store", err)
	_, err = ro.Update(ctx, ref, map[string]value.Value{"body": txt("the loading dock opens at seven")})
	refused("update", err)
	_, err = ro.Move(ctx, ref, agency)
	refused("move", err)
	_, err = ro.TrashMany(ctx, []Ref{ref})
	refused("trash", err)
	refused("check writable", ro.CheckWritable(ctx, store.SourceRepo))
	a, _ := ro.attached(store.SourceRepo)
	refused("the write funnel", ro.writeChanges(ctx, a, nil, nil))
	refused("a purge write", ro.writePurge(ctx, a, nil, nil, nil, nil))
	_, err = ro.Sync(ctx, store.SourceRepo)
	refused("sync", err)
	_, err = ro.SyncRows(ctx, store.SourceRepo)
	refused("sync rows", err)

	if _, got, gerr := ro.Get(ctx, ref); gerr != nil || got.ID != note.ID {
		t.Errorf("a read through the read-only engine: %v (row %v), want the note", gerr, got.ID)
	}
	if after := count(); after != before {
		t.Errorf("the store holds %d rows after the refused writes, want %d as before", after, before)
	}
}
