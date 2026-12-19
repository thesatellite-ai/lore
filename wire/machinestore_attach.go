package wire

// machinestore_attach.go — the state half of the machine store (P3-LOCAL-2):
// open and storeOnlyApp attach it through withMachine, refresh it with
// refreshAll, and state.close closes it (state.machine).

import (
	"context"
	"os"
	"strconv"
	"time"

	"github.com/thesatellite-ai/lore/adapters/cache/sqlite"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// withMachine appends the machine store's attach option to engOpts when
// reg needs it, keeping its closer on st for close (P3-LOCAL-2).
func (st *state) withMachine(ctx context.Context, home string, reg *schema.Registry, exp sqlite.Expander, engOpts []engine.Option) ([]engine.Option, error) {
	o, closer, err := openMachine(ctx, home, reg, st.caches, exp)
	if err != nil || o == nil {
		return engOpts, err
	}
	st.machine = closer
	return append(engOpts, o), nil
}

// cacheRefreshKey marks an open whose caches are left as they are
// (withoutCacheRefresh).
type cacheRefreshKey struct{}

// withoutCacheRefresh is ctx for an open that must not refresh the
// caches: App.rowState, whose reads go to the row files only. The state it
// opens says so (refreshPending) and App.finishOpen refreshes later.
func withoutCacheRefresh(ctx context.Context) context.Context {
	return context.WithValue(ctx, cacheRefreshKey{}, true)
}

// refreshUnlessDeferred is refreshAll, or, under withoutCacheRefresh, only
// the note that it is still to run (refreshPending).
func (st *state) refreshUnlessDeferred(ctx context.Context) error {
	if deferred, _ := ctx.Value(cacheRefreshKey{}).(bool); deferred {
		st.refreshPending = true
		return nil
	}
	return st.refreshAll(ctx)
}

// refreshAll brings every attached store's cache up to date, then the
// machine store's when attached (it is never one of Stores()): in order,
// each store's rows read while the one before is applied (RefreshAll).
func (st *state) refreshAll(ctx context.Context) error {
	names := st.eng.Stores()
	if st.eng.HasMachineStore() {
		names = append(names, store.SourceMachine)
	}
	// devco:D-1154 (bug hunt H-416): the commit hooks and lore sync never
	// refresh the caches (D-1131, D-1145), so the first command that
	// queries one (lore render, list, search) brings them up to date with
	// everything those brought; LORE_TRACE says how long that took, so a
	// slow command on a laptop says whether it was this
	trace, start := leakTrace(os.Stderr), time.Now()
	if name, err := st.eng.RefreshAll(ctx, names); err != nil {
		return errs.Prefix("wire: refresh the cache of store "+string(name), err)
	}
	trace("cache refresh: " + strconv.Itoa(len(names)) + " stores brought up to date, " + time.Since(start).Round(time.Millisecond).String())
	return nil
}
