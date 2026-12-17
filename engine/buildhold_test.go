package engine

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/store/memstore"
)

// finishCache is fakeCache that, like the SQLite cache filling a file from
// nothing, leaves work for the end of the build session, and records
// whether a cache-build phase ran while that work did.
type finishCache struct {
	*fakeCache
	pace     *atomic.Int32 // cache-build phases running
	finished atomic.Bool
	paced    atomic.Bool
}

func (c *finishCache) Apply(ctx context.Context, src store.Source, rows []store.Row, next store.Cursor) error {
	if s := store.BuildSessionOf(ctx); s != nil {
		s.OnFinish(c)
	}
	return c.fakeCache.Apply(ctx, src, rows, next)
}

func (c *finishCache) FinishBuild(context.Context) error {
	c.finished.Store(true)
	c.paced.Store(c.pace.Load() > 0)
	return nil
}

// TestRefreshAllPacesTheSessionsEnd is devco:D-1129 (bug hunt H-391): a
// cache built from nothing builds its indexes and task closure at the end
// of the build session, about a sixth of a big store's first build; that
// end ran after every store's cache-build phase had ended, so it had the
// command's own cores and collector pace again (lore doctor: four cores).
// The phase now lasts until the session has finished, and ends after it.
func TestRefreshAllPacesTheSessionsEnd(t *testing.T) {
	t.Parallel()
	var running, began atomic.Int32
	pace := CacheBuildPace(func() func() {
		running.Add(1)
		began.Add(1)
		var once atomic.Bool
		return func() {
			if once.CompareAndSwap(false, true) {
				running.Add(-1)
			}
		}
	})
	fc := &finishCache{fakeCache: newFakeCache(), pace: &running}
	var extra []Option
	var names []store.Source
	var datas []*memstore.Data
	for i := range 3 {
		d := memstore.NewData()
		name := store.Source("folder" + string(rune('a'+i)))
		datas = append(datas, d)
		names = append(names, name)
		extra = append(extra, WithStore(Attached{Name: name, Backend: d.Open(store.OpenOptions{})}))
	}
	f := setup(t, append(extra, WithCache(fc))...)
	ctx := WithCacheBuildPace(context.Background(), pace)
	for _, d := range datas {
		id, err := uuidIDs{}.NewID(ids.PrefixProject)
		if err != nil {
			t.Fatal(err)
		}
		sr, err := store.FromRow(row.Row{Table: schema.TableProjects, ID: id, HLC: hlc.Next(hlc.HLC{}, time.Now(), testActor), Fields: map[string]value.Value{"name": txt("p")}})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Open(store.OpenOptions{}).Write(ctx, []store.Change{{Row: sr}}); err != nil {
			t.Fatal(err)
		}
	}
	if failed, err := f.eng.RefreshAll(ctx, names); err != nil {
		t.Fatalf("RefreshAll: %s: %v", failed, err)
	}
	if !fc.finished.Load() {
		t.Fatal("the build session's end never ran")
	}
	if !fc.paced.Load() {
		t.Fatal("the build session's end ran with no cache-build phase running: the indexes and task closure of a cache filled from nothing were built on the command's own cores and collector pace")
	}
	if n := running.Load(); n != 0 {
		t.Fatalf("%d cache-build phases still run after RefreshAll returned", n)
	}
	if began.Load() == 0 {
		t.Fatal("no cache-build phase began for stores read from nothing")
	}
}
