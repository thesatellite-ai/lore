package stores

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/store"
)

// slowSyncer is a Syncer whose every store's sync waits wait (its remote),
// counts how many run at once, and fails for the stores in fail.
type slowSyncer struct {
	names []store.Source
	wait  time.Duration
	fail  map[store.Source]error

	mu        sync.Mutex
	now, most int
	synced    []store.Source
}

func (f *slowSyncer) Stores() []store.Source { return f.names }

func (f *slowSyncer) Sync(_ context.Context, n store.Source) (store.SyncReport, error) {
	f.mu.Lock()
	f.now++
	f.most = max(f.most, f.now)
	f.synced = append(f.synced, n)
	f.mu.Unlock()
	time.Sleep(f.wait)
	f.mu.Lock()
	f.now--
	f.mu.Unlock()
	if err := f.fail[n]; err != nil {
		return store.SyncReport{}, err
	}
	return store.SyncReport{Received: len(n)}, nil
}

// TestSyncAllReportsEveryStoresFailure is devco:D-1151: a store that fails
// no longer stops the stores after it (lore sync's docs say it does not);
// the error names every failed store, keeps the first one's code, the
// stores that synced are reported, and the stores sync in their order,
// one at a time.
func TestSyncAllReportsEveryStoresFailure(t *testing.T) {
	f := &slowSyncer{
		names: []store.Source{"acme", "globex", "initech"},
		fail: map[store.Source]error{
			"acme":    errs.New(errs.Offline, "acme's host did not answer"),
			"initech": errs.New(errs.Stale, "initech moved"),
		},
	}
	out, err := SyncAll(context.Background(), f, "")
	if errs.CodeOf(err) != errs.Offline {
		t.Fatalf("code %s, want the first failure's %s: %v", errs.CodeOf(err), errs.Offline, err)
	}
	for _, want := range []string{"sync: acme: acme's host did not answer", "sync: initech: initech moved"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error does not say %q: %v", want, err)
		}
	}
	if len(out.Stores) != 1 || out.Stores[0].Store != "globex" {
		t.Errorf("the store that synced is not reported: %+v", out.Stores)
	}
	if !slices.Equal(f.synced, []store.Source{"acme", "globex", "initech"}) || f.most != 1 {
		t.Errorf("synced %q (%d at once), want every store in order, one at a time", f.synced, f.most)
	}
}

// TestSyncAllOneStore: a sync of one store runs it alone.
func TestSyncAllOneStore(t *testing.T) {
	f := &slowSyncer{names: []store.Source{"acme", "globex"}}
	out, err := SyncAll(context.Background(), f, "globex")
	if err != nil || len(out.Stores) != 1 || out.Stores[0].Store != "globex" || !slices.Equal(f.synced, []store.Source{"globex"}) {
		t.Fatalf("got %+v %v, synced %q", out, err, f.synced)
	}
}
