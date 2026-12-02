package wire

import (
	"context"
	"testing"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	opsbatch "github.com/thesatellite-ai/lore/ops/batch"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestBatchLogKeepsWhereRowsWent pins devco:D-1052: the batch log keeps
// where each row of a batch went, so `lore batch undo` puts it back there
// from any code branch: a --no-layer write is the shared notes, a row the
// layer wrapper noted is the code branch's notes with that branch, any
// other row of a command with a write log is the shared notes, and a write
// without a log is unknown.
func TestBatchLogKeepsWhereRowsWent(t *testing.T) {
	t.Setenv(EnvLayer, "")
	dir := t.TempDir()
	bid, err := ids.New[ids.Batch]()
	if err != nil {
		t.Fatal(err)
	}
	newEv := func() engine.Event {
		t.Helper()
		id, nerr := ids.New[ids.Memory]()
		if nerr != nil {
			t.Fatal(nerr)
		}
		return engine.Event{Batch: engine.Batch{ID: bid, Kind: "apply"}, Op: "memory.add", Action: engine.ActionCreate,
			Store: store.Source("acme"), Table: schema.TableMemories, ID: id.Any(), HLC: hlc.HLC{}}
	}
	logged, _ := WithWriteLog(context.Background())
	layerEv, sharedEv, noLayerEv, unknownEv := newEv(), newEv(), newEv(), newEv()
	NoteLayerWrite(logged, layerEv.Table, layerEv.ID.String(), "feat/x", "app")
	for _, c := range []struct {
		ctx context.Context
		ev  engine.Event
	}{
		{logged, layerEv},
		{logged, sharedEv},
		{store.WithNoLayer(context.Background()), noLayerEv},
		{context.Background(), unknownEv},
	} {
		if err = recordBatch(c.ctx, dir, c.ev); err != nil {
			t.Fatal(err)
		}
	}
	evs, err := readBatchFile(dir + "/" + bid.String() + batchExt)
	if err != nil {
		t.Fatal(err)
	}
	want := map[ids.AnyID][2]string{
		layerEv.ID:   {string(opsbatch.NotesLayer), "feat/x"},
		sharedEv.ID:  {string(opsbatch.NotesShared), ""},
		noLayerEv.ID: {string(opsbatch.NotesShared), ""},
		unknownEv.ID: {"", ""},
	}
	if len(evs) != len(want) {
		t.Fatalf("%d events, want %d", len(evs), len(want))
	}
	for _, ev := range evs {
		if got := [2]string{string(ev.Notes), ev.Branch}; got != want[ev.ID] {
			t.Errorf("%s: notes %q branch %q, want %q", ev.ID, got[0], got[1], want[ev.ID])
		}
	}
}
