package engine

import (
	"context"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestWithMovedCopiesListsTheLeftover pins devco:D-1105 (hunt H-369): a
// row a move took from the repo to me, whose leftover copy the repo still
// holds, is hidden from the repo's List by default (D-749) but listed under
// WithMovedCopies, which the leak index reads with: the leftover is still
// internal text the check must catch, and listing it never reads another
// store's table (the hiding did, once per list: stores x tables x stores).
func TestWithMovedCopiesListsTheLeftover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t0 := time.Now().Add(-time.Hour)
	w := newF15World(t, false)
	def, _ := w.eng.Registry().Table(schema.TableMemories)
	id := mustID(t, def.Prefix)
	putCopy(t, w, id, store.SourceRepo, t0, "")
	putCopy(t, w, id, personal, t0.Add(time.Minute), w.eng.placeOf(store.SourceRepo))

	if rows, err := w.eng.List(ctx, store.SourceRepo, schema.TableMemories); err != nil || len(rows) != 0 {
		t.Fatalf("default List of the repo = %d rows %v, want the leftover hidden", len(rows), err)
	}
	rows, err := w.eng.List(WithMovedCopies(ctx), store.SourceRepo, schema.TableMemories)
	if err != nil || len(rows) != 1 || rows[0].ID != id {
		t.Fatalf("WithMovedCopies List of the repo = %v %v, want the leftover copy", rows, err)
	}
	if mine, err := w.eng.List(WithMovedCopies(ctx), personal, schema.TableMemories); err != nil || len(mine) != 1 {
		t.Fatalf("WithMovedCopies List of me = %d rows %v, want the moved copy", len(mine), err)
	}
}
