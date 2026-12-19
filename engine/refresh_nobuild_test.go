package engine

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestRefreshWithoutCacheBuild (bug hunt H-417, devco:D-1155): under
// WithoutCacheBuild (lore doctor) a refresh leaves a cache that holds no
// cursor unbuilt, reads nothing for it and names it (UnbuiltCaches), so
// doctor after a sync on caches no command built no longer builds every
// store's cache from nothing; a refresh without the mark builds it, and a
// built cache is still brought up to date under the mark.
func TestRefreshWithoutCacheBuild(t *testing.T) {
	t.Parallel()
	f := setup(t)
	ctx := context.Background()
	pulled := func(name string) ids.AnyID {
		t.Helper()
		id, err := uuidIDs{}.NewID(ids.PrefixProject)
		if err != nil {
			t.Fatal(err)
		}
		sr, err := store.FromRow(row.Row{Table: schema.TableProjects, ID: id, HLC: hlc.Next(hlc.HLC{}, time.Now(), testActor), Fields: map[string]value.Value{"name": txt(name)}})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.agency.Open(store.OpenOptions{}).Write(ctx, []store.Change{{Row: sr}}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	cached := func(id ids.AnyID) bool {
		f.cache.mu.Lock()
		defer f.cache.mu.Unlock()
		_, ok := f.cache.rows[agency][store.Key{Table: schema.TableProjects, ID: id}]
		return ok
	}
	first := pulled("pulled-first")

	off := WithoutCacheBuild(ctx)
	if failed, err := f.eng.RefreshAll(off, []store.Source{agency}); err != nil {
		t.Fatalf("RefreshAll without cache build: %s: %v", failed, err)
	}
	if cached(first) {
		t.Fatal("a refresh under WithoutCacheBuild built the cache of a store from nothing")
	}
	if got := f.eng.UnbuiltCaches(); !slices.Equal(got, []store.Source{agency}) {
		t.Fatalf("UnbuiltCaches = %v, want [%s]", got, agency)
	}
	if _, err := f.eng.Refresh(off, agency); err != nil || cached(first) {
		t.Fatalf("Refresh under WithoutCacheBuild: err %v, built %v; want no build", err, cached(first))
	}

	// the next command's open (no mark) builds it
	if failed, err := f.eng.RefreshAll(ctx, []store.Source{agency}); err != nil {
		t.Fatalf("RefreshAll: %s: %v", failed, err)
	}
	if !cached(first) {
		t.Fatal("a refresh without the mark did not build the cache")
	}
	if got := f.eng.UnbuiltCaches(); len(got) != 0 {
		t.Fatalf("UnbuiltCaches after the build = %v, want none", got)
	}

	// a built cache is brought up to date under the mark (a sync's rows)
	second := pulled("pulled-second")
	if failed, err := f.eng.RefreshAll(WithoutCacheBuild(ctx), []store.Source{agency}); err != nil {
		t.Fatalf("RefreshAll without cache build: %s: %v", failed, err)
	}
	if !cached(second) {
		t.Fatal("a refresh under WithoutCacheBuild did not bring a built cache up to date")
	}
	if got := f.eng.UnbuiltCaches(); len(got) != 0 {
		t.Fatalf("UnbuiltCaches = %v, want none", got)
	}
	// WithCacheBuild undoes the mark for one step (doctor --fix's rebuild)
	if !cacheBuildOff(off) || cacheBuildOff(WithCacheBuild(off)) {
		t.Fatal("WithCacheBuild did not undo WithoutCacheBuild")
	}
}
