package wire

import (
	"context"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/op"
	opssync "github.com/thesatellite-ai/lore/ops/sync"
)

// runEngine is the engine App.run runs operation e on: `lore sync`'s own
// open (syncEngine) for sync.run, the full open (Engine) for every other
// operation.
func (a *App) runEngine(ctx context.Context, e op.Entry) (*engine.Engine, error) {
	if e.Spec().Name == opssync.OpRun {
		return a.syncEngine(ctx)
	}
	return a.Engine(ctx)
}

// syncEngine is the engine of `lore sync`: the row-only open (rowState),
// then what a sync needs of the rest of a full open, the format reads its
// writes check and the pick-up of hand edits (syncFinish), but no cache
// refresh. A step of the sync that queries a cache calls state, which
// builds the caches first, as for any other command.
//
// Why (devco:D-1145, bug hunt H-408): since the commit checks open the
// stores row-only (devco:D-1131), the first full open after them, most
// often the person's next `lore sync`, built the SQLite row cache of every
// attached store (8 s on a laptop with a store of the measured shape A),
// though a sync exchanges and merges row files and commits at the git
// level and reads no cache. The cache is built by the first command that
// queries it (list, search, sql, render).
func (a *App) syncEngine(ctx context.Context) (*engine.Engine, error) {
	st, err := a.syncState(ctx)
	if err != nil {
		return nil, err
	}
	return st.eng, nil
}

// syncState is the state of syncEngine: the row-only open, then
// syncFinish. Every App a sync opens takes it for its setup and row reads
// (hookRowsState under withSyncRun), so each picks up the hand edits of
// its own folders, as its full open did: `lore sync --setup <name>` syncs
// each store of the setup on an App of its own, and a hand edit in a
// folder only another App opens waited unnamed (stories O hand reset and
// checkout old, devco:D-1058, D-1059, D-1062).
func (a *App) syncState(ctx context.Context) (*state, error) {
	st, err := a.rowState(ctx)
	if err != nil {
		return st, err
	}
	if err = a.syncFinish(ctx, st); err != nil {
		return nil, err
	}
	return st, nil
}

// syncFinish runs, once per opened state, the part of finishOpen a sync
// needs from a row-only open: the format reads (the O6 answers a write
// checks) and the pick-up of hand edits, whose held changes the sync
// reports (devco:D-1067). The cache refresh stays pending; finishOpen
// skips the pick-up this ran. A state already finished needs neither.
func (a *App) syncFinish(ctx context.Context, st *state) error {
	a.mu.Lock()
	if !st.unfinished || st.pickedUp {
		a.mu.Unlock()
		return nil
	}
	st.pickedUp = true
	var err error
	if st.refreshPending && !st.formatsRead {
		if err = st.readFormats(ctx, a.opts); err == nil {
			st.formatsRead = true
		}
	}
	a.mu.Unlock()
	if err != nil {
		return err
	}
	st.pickUpHandEdits(ctx, a.finishNotice(st))
	return nil
}

// syncRunKey marks the run of `lore sync` (withSyncRun).
type syncRunKey struct{}

// withSyncRun is ctx for the run of `lore sync` (App.run): its steps that
// read only the setup or row files open row-only (hookRowsState), so no
// cache is built for them.
func withSyncRun(ctx context.Context) context.Context {
	return context.WithValue(ctx, syncRunKey{}, true)
}

// syncRun reports a step of `lore sync`'s run (withSyncRun).
func syncRun(ctx context.Context) bool {
	on, _ := ctx.Value(syncRunKey{}).(bool)
	return on
}

// WithSyncRun is withSyncRun for a step the binary runs around `lore
// sync` (the re-render check after it, app/syncrender.go): the reads that
// decide whether LORE.md is stale take the row-only open too.
func WithSyncRun(ctx context.Context) context.Context { return withSyncRun(ctx) }
