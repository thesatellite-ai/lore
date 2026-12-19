package engine

import (
	"context"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestMoveKeepNewerSettlesEveryCopyOnItsNewestText: a bulk move's
// --copied (devco:D-1162, bug hunt H-423) settles each row two stores hold
// on its newest text in the target, in one batch: a newer moving copy is
// written over the target's older one (without KeepNewer that row refuses
// the whole batch, devco:D-934), an older or equal one only leaves its
// tombstone; the source keeps tombstones only.
func TestMoveKeepNewerSettlesEveryCopyOnItsNewestText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	created := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	text := func(w *f15World, n store.Source, id ids.AnyID) string {
		got, _, err := w.eng.getRow(ctx, n, schema.TableMemories, id)
		if err != nil {
			t.Fatal(err)
		}
		r, err := got.Decode()
		if err != nil {
			t.Fatal(err)
		}
		if r.Deleted {
			return "(tombstone)"
		}
		return r.Fields["body"].String()
	}
	w := newF15World(t, false)
	newer, older, same := mustID(t, ids.PrefixMemory), mustID(t, ids.PrefixMemory), mustID(t, ids.PrefixMemory)
	w.putCopy(t, store.SourceRepo, newer, created, created.Add(time.Hour), "edited in the repo")
	w.putCopy(t, agency, newer, created, created, "old in the store")
	w.putCopy(t, store.SourceRepo, older, created, created, "old in the repo")
	w.putCopy(t, agency, older, created, created.Add(time.Hour), "edited in the store")
	w.putCopy(t, store.SourceRepo, same, created, created, "one version")
	w.putCopy(t, agency, same, created, created, "one version")
	refs := []Ref{{Store: store.SourceRepo, Table: schema.TableMemories, ID: newer},
		{Store: store.SourceRepo, Table: schema.TableMemories, ID: older},
		{Store: store.SourceRepo, Table: schema.TableMemories, ID: same}}

	if _, err := w.eng.MoveMany(ctx, refs, agency, MoveOptions{}); err == nil {
		t.Fatal("bulk move without KeepNewer over an older target copy: want the batch refused")
	}
	if got := text(w, agency, newer); got != "old in the store" {
		t.Fatalf("refused batch changed the store copy: %q", got)
	}
	if _, err := w.eng.MoveMany(ctx, refs, agency, MoveOptions{KeepNewer: true}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id   ids.AnyID
		want string
	}{{newer, "edited in the repo"}, {older, "edited in the store"}, {same, "one version"}} {
		if got := text(w, agency, c.id); got != c.want {
			t.Errorf("store copy of %s = %q, want %q (the newest text)", c.id, got, c.want)
		}
		if got := text(w, store.SourceRepo, c.id); got != "(tombstone)" {
			t.Errorf("repo copy of %s = %q, want a tombstone", c.id, got)
		}
	}
}
