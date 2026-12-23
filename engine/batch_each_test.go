package engine

import (
	"context"
	"slices"
	"testing"

	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestCommitEachWritesEveryStore (devco D-925, `lore batch apply`): a
// stage holding rows of two stores, which Commit refuses, is written by
// CommitEach as one backend write per store, in first-written order, with
// every row stored and audited once; the stage is closed afterwards, so a
// second CommitEach writes nothing.
func TestCommitEachWritesEveryStore(t *testing.T) {
	t.Parallel()
	f, sink, _, _ := journalEngine(t)
	ctx := Staging(context.Background())
	m1, err := f.eng.Create(ctx, store.SourceRepo, schema.TableMemories, f.memFields("repo one"))
	if err != nil {
		t.Fatal(err)
	}
	k, err := f.eng.Create(ctx, kbStore, schema.TableMetaKeys, metaKeyFields("kb-one"))
	if err != nil {
		t.Fatal(err)
	}
	m2, err := f.eng.Create(ctx, store.SourceRepo, schema.TableMemories, f.memFields("repo two"))
	if err != nil {
		t.Fatal(err)
	}
	if got := StagedStores(ctx); !slices.Equal(got, []store.Source{store.SourceRepo, kbStore}) {
		t.Fatalf("StagedStores = %v, want [repo %s]", got, kbStore)
	}
	if storedIDs(t, f.eng, store.SourceRepo, schema.TableMemories)[m1.Row.ID] {
		t.Fatal("a staged row reached the store before CommitEach")
	}
	written, _, err := CommitEach(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(written, []store.Source{store.SourceRepo, kbStore}) {
		t.Fatalf("CommitEach wrote %v, want [repo %s]", written, kbStore)
	}
	repo := storedIDs(t, f.eng, store.SourceRepo, schema.TableMemories)
	if !repo[m1.Row.ID] || !repo[m2.Row.ID] || !storedIDs(t, f.eng, kbStore, schema.TableMetaKeys)[k.Row.ID] {
		t.Fatal("CommitEach left a staged row unwritten")
	}
	if sink.recorded(m1.Row.ID) != 1 || sink.recorded(m2.Row.ID) != 1 || sink.recorded(k.Row.ID) != 1 {
		t.Fatal("CommitEach did not audit every row once")
	}
	again, _, err := CommitEach(ctx)
	if err != nil || len(again) != 0 {
		t.Fatalf("second CommitEach = %v, %v; want nothing written", again, err)
	}
	if len(StagedStores(ctx)) != 0 {
		t.Fatal("a committed stage still reports staged stores")
	}
}

// TestStageKeepsRowsPerStoreD1182 (bug hunt H-443): one stage may create a
// row of the same id in two stores (the writer's actor row in each folder
// a file writes) and take its parts from two engines (each line of a batch
// run in a store clone opens the store it names). Before, the second
// store's row was dropped as a second create of the first's, and every part
// was finished by the first engine, which does not know the others' stores.
func TestStageKeepsRowsPerStoreD1182(t *testing.T) {
	t.Parallel()
	f, _, _, _ := journalEngine(t)
	g, sink, _, _ := journalEngine(t)
	ctx := Staging(context.Background())
	m, err := f.eng.Create(ctx, store.SourceRepo, schema.TableMemories, f.memFields("in the repo"))
	if err != nil {
		t.Fatal(err)
	}
	k, err := g.eng.Create(ctx, kbStore, schema.TableMetaKeys, metaKeyFields("kb-one"))
	if err != nil {
		t.Fatal(err)
	}
	s := stageOf(ctx)
	st := f.eng.stores[kbStore]
	kept, err := s.addWrite(f.eng, st, []store.Change{{Row: store.Row{Table: m.Row.Table, ID: m.Row.ID}}}, nil, false)
	if err != nil || !kept {
		t.Fatalf("the row's create in a second store: kept %v, %v; want it kept", kept, err)
	}
	p := s.bySrc[kbStore] // the bare change only proves the bookkeeping: never written
	p.changes = p.changes[:1]
	if _, _, err := CommitEach(ctx); err != nil {
		t.Fatal(err)
	}
	if !storedIDs(t, f.eng, store.SourceRepo, schema.TableMemories)[m.Row.ID] || !storedIDs(t, g.eng, kbStore, schema.TableMetaKeys)[k.Row.ID] {
		t.Fatal("a part was not written")
	}
	if sink.recorded(k.Row.ID) != 1 {
		t.Fatal("the second engine's row was not audited by its own engine")
	}
	if len(f.eng.open) != 0 || len(g.eng.open) != 0 {
		t.Fatal("a committed stage is still open in an engine")
	}
}
