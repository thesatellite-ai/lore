package engine

import (
	"context"
	"errors"
	"runtime"
	"sync"

	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
)

// Refresh brings source's cache up to date with its backend: every row
// changed since the cache's cursor (tombstones included) is applied with
// the backend's new cursor in one cache transaction. It is how rows written
// outside lore (a git pull, a hand edit, another process) reach search and
// render. Returns the number of rows applied.
func (e *Engine) Refresh(ctx context.Context, source store.Source) (int, error) {
	return e.applyRefresh(ctx, e.readRefresh(ctx, source))
}

// RefreshAll is Refresh for each of sources in order, the rows of the next
// sources read (and masked) while the cache applies the current one's: a
// cache built from nothing spends about as long reading a store's row
// files as writing them, and the two overlap (bug hunt H-282,
// devco:D-1020). Several sources are read at once (refreshReaders): one
// reader alone was as slow as the one cache writer, so a big store's first
// build waited on both (bug hunt H-294, devco:D-1119). The reads are
// applied in sources' order, and at most refreshReaders+1 sources are read
// and not yet applied, which bounds the rows memory holds. It stops at the
// first failure and returns the source that failed with the error; the
// sources before it stay applied, as with Refresh one by one.
//
// The refreshes share one store.BuildSession: a cache filled from nothing
// builds its indexes and task closure once, when the last source is
// applied (also after a failure; after a cancel the cache completes it on
// its next open).
func (e *Engine) RefreshAll(ctx context.Context, sources []store.Source) (store.Source, error) {
	ctx, session := store.WithBuildSession(ctx)
	var hold buildHold
	defer hold.end()
	failed, err := e.refreshAll(ctx, sources, &hold)
	if ctx.Err() != nil {
		return failed, err
	}
	if ferr := session.Finish(ctx); ferr != nil {
		if err != nil {
			return failed, errors.Join(err, ferr)
		}
		return sources[len(sources)-1], ferr
	}
	return failed, err
}

// buildHold keeps a cache-build phase (CacheBuildPace) from the first
// source read from nothing until the build session has finished. Why (bug
// hunt H-391, devco:D-1129): each source's phase ended once its rows were
// applied, so the session's end, which builds the indexes and the task
// closure the fill left (about a sixth of a big store's first build), ran
// with the command's own cores and collector pace again.
type buildHold struct{ stop func() }

// begin starts the hold once (ctx's CacheBuildPace, if any).
func (h *buildHold) begin(ctx context.Context) {
	if h.stop == nil {
		h.stop = beginCacheBuild(ctx)
		if h.stop == nil {
			h.stop = func() {}
		}
	}
}

// end ends the hold, if it began.
func (h *buildHold) end() {
	if h.stop != nil {
		h.stop()
		h.stop = nil
	}
}

// refreshAll is RefreshAll's refreshes, before the session finishes; the
// first source read from nothing begins hold.
func (e *Engine) refreshAll(ctx context.Context, sources []store.Source, hold *buildHold) (store.Source, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// every cursor is read before the first Apply: the cache answers a
	// cursor only between two Applies, so a reader asking it while the
	// writer applied waited for that Apply, and the reads ran one after
	// another behind the writer (H-294)
	cursors := make([]cursorRead, len(sources))
	fromNothing := false
	for i, s := range sources {
		cursors[i].cur, cursors[i].err = e.cache.Cursor(ctx, s)
		fromNothing = fromNothing || (cursors[i].err == nil && cursors[i].cur == "" && !cacheBuildOff(ctx))
	}
	// a build from nothing begins its phase before the readers are
	// counted: the phase gives the build its cores (lore doctor: up to
	// eight instead of four), and counted before it the readers were two
	// (bug hunt H-396, devco:D-1134)
	if fromNothing {
		hold.begin(ctx)
	}
	readers := e.refreshReaders(len(sources))
	// each read lands in its source's slot (never blocks); window holds one
	// token per source read and not yet applied
	slots := make([]chan refreshRead, len(sources))
	for i := range slots {
		slots[i] = make(chan refreshRead, 1)
	}
	window := make(chan struct{}, readers+1)
	var reads sync.WaitGroup
	started := make(chan int, len(sources)) // indexes whose read started, in order
	go func() {
		defer close(started)
		for i, s := range sources {
			select {
			case window <- struct{}{}:
			case <-ctx.Done():
				return
			}
			started <- i
			reads.Add(1)
			go func() {
				defer reads.Done()
				slots[i] <- e.readRefreshFrom(ctx, s, cursors[i])
			}()
		}
	}()
	// stop ends the reads after a failure or a cancel: every started read is
	// waited for and its cache-build phase ended, never applied
	stop := func(from int) {
		cancel()
		for i := range started {
			if i >= from {
				rr := <-slots[i]
				rr.finish()
			}
		}
		reads.Wait()
	}
	done := 0
	for i := range sources {
		if _, ok := <-started; !ok { // the dispatcher stopped: ctx ended
			reads.Wait()
			return sources[done], ctx.Err()
		}
		rr := <-slots[i]
		if rr.endBuild != nil {
			hold.begin(ctx) // while rr's own phase still runs: no gap
		}
		_, err := e.applyRefresh(ctx, rr)
		<-window
		if err != nil {
			stop(i + 1)
			return rr.source, err
		}
		done++
	}
	return "", nil
}

// refreshReaders is how many sources RefreshAll reads at once: the cores
// beside the one cache writer and the collector, at least one, at most
// four (more readers only hold more rows while the writer is the bound;
// lore doctor runs on four cores, where a third reader took the writer's).
func (e *Engine) refreshReaders(sources int) int {
	if e.readers > 0 { // a test's setting
		return max(1, min(e.readers, sources))
	}
	procs := runtime.GOMAXPROCS(0)
	if e.procs != nil {
		procs = e.procs()
	}
	return max(1, min(4, procs-2, sources))
}

// refreshRead is the read half of one Refresh: source's rows changed
// since the cache's cursor, masked, with the backend's new cursor.
type refreshRead struct {
	source    store.Source
	backend   store.Backend
	rows      []store.Row
	cur, next store.Cursor
	err       error
	// endBuild ends the cache-build phase the read began (CacheBuildPace);
	// nil when it began none
	endBuild func()
	// unbuilt: the cache held no cursor and the read ran under
	// WithoutCacheBuild, so nothing was read and nothing is applied
	unbuilt bool
}

// finish ends rr's cache-build phase, if it began one: once its rows are
// applied, or when they never will be.
func (rr *refreshRead) finish() {
	if rr.endBuild != nil {
		rr.endBuild()
		rr.endBuild = nil
	}
}

// CacheBuildPace is told when a refresh starts building a store's cache
// from nothing (the cache holds no cursor for it: a new machine, a removed
// cache, lore search rebuild) and returns the function that ends that
// phase, called once the store's rows are applied. Phases may overlap
// (RefreshAll reads the next store while it applies one). Why (bug hunt
// H-284, devco:D-1022): such a build allocates fast for minutes on a big
// store while keeping little, and the command's collector pace (lore
// doctor: a 256 MB limit, and GOGC 50 once a long history was replayed)
// collected about every 100 MB: 42% of the CPU. The CLI paces the
// collector for the phase (app); the engine only says when it runs.
type CacheBuildPace func() (end func())

type cacheBuildPaceKey struct{}

// WithCacheBuildPace returns ctx whose refreshes tell p when they build a
// store's cache from nothing.
func WithCacheBuildPace(ctx context.Context, p CacheBuildPace) context.Context {
	return context.WithValue(ctx, cacheBuildPaceKey{}, p)
}

// beginCacheBuild tells ctx's CacheBuildPace, if any, that a cache build
// from nothing starts, and returns its end (nil without a pace).
func beginCacheBuild(ctx context.Context) func() {
	p, _ := ctx.Value(cacheBuildPaceKey{}).(CacheBuildPace)
	if p == nil {
		return nil
	}
	return p()
}

// cursorRead is the cache's cursor of one source, or the error reading it.
type cursorRead struct {
	cur store.Cursor
	err error
}

// readRefresh reads what Refresh applies for source.
func (e *Engine) readRefresh(ctx context.Context, source store.Source) refreshRead {
	var c cursorRead
	c.cur, c.err = e.cache.Cursor(ctx, source)
	return e.readRefreshFrom(ctx, source, c)
}

// readRefreshFrom is readRefresh from the cursor the cache held (c).
func (e *Engine) readRefreshFrom(ctx context.Context, source store.Source, c cursorRead) refreshRead {
	rr := refreshRead{source: source}
	a, err := e.attached(source)
	if err != nil {
		rr.err = err
		return rr
	}
	rr.backend = a.Backend
	cur, err := c.cur, c.err
	if err != nil {
		rr.err = err
		return rr
	}
	if cur, err = e.dropLostCursor(ctx, source, a.Backend, cur); err != nil {
		rr.err = err
		return rr
	}
	if cur == "" && cacheBuildOff(ctx) {
		rr.unbuilt = true // lore doctor builds no cache (refresh_nobuild.go, devco:D-1155)
		return rr
	}
	rctx := ctx
	if cur == "" {
		// a cache built from nothing uses each row once: the read is not
		// kept for later readers (store.WithPassingRead), and the
		// collector is paced for the build (CacheBuildPace, H-284)
		rctx = store.WithPassingRead(ctx)
		rr.endBuild = beginCacheBuild(ctx)
	}
	rows, next, err := e.readRows(rctx, source, cur) // purged ids reach the cache as tombstones
	if err != nil {
		rr.err = err
		return rr
	}
	rr.cur, rr.next = cur, next
	if len(rows) == 0 && next == cur && cur != "" {
		return rr // nothing changed: the cache is current, not rewritten (B1-16)
	}
	// devco:R-14: search and sql read the cache, so they see the same
	// masked text show does (readmask.go).
	rr.rows = e.maskStoreRows(ctx, source, rows)
	return rr
}

// applyRefresh applies what readRefresh read; returns the rows applied.
// It ends the read's cache-build phase, if any, when it returns.
func (e *Engine) applyRefresh(ctx context.Context, rr refreshRead) (int, error) {
	defer rr.finish()
	if rr.err != nil {
		return 0, rr.err
	}
	if rr.unbuilt {
		e.unbuilt.mark(rr.source, true)
		return 0, nil
	}
	if len(rr.rows) == 0 && rr.next == rr.cur && rr.cur != "" {
		return 0, nil // nothing changed: the cache is current, not rewritten (B1-16)
	}
	// The rows are the backend's current state: one older than the
	// cache's copy replaces it when the backend still holds it
	// (stillCurrent, devco D-920).
	b := rr.backend
	ctx = store.WithCurrentCheck(ctx, func(ctx context.Context, r store.Row) bool { return stillCurrent(ctx, b, r) })
	if err := e.cache.Apply(ctx, rr.source, rr.rows, rr.next); err != nil {
		return 0, err
	}
	e.unbuilt.mark(rr.source, false)
	return len(rr.rows), nil
}

// CurrentRows is every row source's backend holds now, as a refresh from
// the start would hand them to the cache (purged and trashed rows as
// tombstones, readRows), through ctx's read snapshot when it has one. Why
// (devco D-920): `lore doctor` compares them with the versions the cache
// holds to find a stale search index.
func (e *Engine) CurrentRows(ctx context.Context, source store.Source) ([]store.Row, error) {
	if _, err := e.attached(source); err != nil {
		return nil, err
	}
	rows, _, err := e.readRows(ctx, source, "")
	return rows, err
}

// CurrentTableRows is CurrentRows narrowed to one table: the same rows
// (readTable applies the same purge and trash filters), read one table at
// a time, so a check comparing a big store table by table holds one
// table's rows, never the whole store's (devco:D-1016: lore doctor's
// search_index check held every row of every folder at once).
func (e *Engine) CurrentTableRows(ctx context.Context, source store.Source, table row.Table) ([]store.Row, error) {
	if _, err := e.attached(source); err != nil {
		return nil, err
	}
	return e.readTable(ctx, source, table)
}

// stillCurrent reports whether b holds r's version of its row now: the
// store.CurrentCheck a refresh hands the cache. A row b no longer has
// (gone, unreadable) is not current; a tombstone is current while b
// holds that tombstone or the row it hid (purged and trashed rows reach
// the cache as tombstones with the row's hlc, purge.go and trash.go).
func stillCurrent(ctx context.Context, b store.Backend, r store.Row) bool {
	got, err := b.Get(ctx, r.Table, r.ID)
	if err != nil {
		return false
	}
	return got.HLC.Compare(r.HLC) == 0
}

// dropLostCursor empties source's cache when its backend says cur no
// longer describes a past state of its rows (store.CursorChecker: a store
// clone reset by hand behind the cache), and returns the zero cursor so
// the refresh refills it from every row file; any other cursor is
// returned as is. Without it the cache kept the rows the reset dropped
// (owner P-5, devco D-763).
func (e *Engine) dropLostCursor(ctx context.Context, source store.Source, b store.Backend, cur store.Cursor) (store.Cursor, error) {
	if cur == "" {
		return cur, nil
	}
	for b != nil {
		if c, ok := b.(store.CursorChecker); ok {
			lost, err := c.CursorLost(ctx, cur)
			if err != nil || !lost {
				return cur, err
			}
			if err := e.cache.Rebuild(ctx, source); err != nil {
				return cur, err
			}
			return "", nil
		}
		u, ok := b.(unwrapper)
		if !ok {
			break
		}
		b = u.Unwrap()
	}
	return cur, nil
}

// Sync exchanges source's changes with its remote (Backend.Sync), then
// refreshes the cache with whatever arrived. A read-only store still
// syncs: it receives, it just never sends local writes (it has none).
func (e *Engine) Sync(ctx context.Context, source store.Source) (store.SyncReport, error) {
	if err := e.refuseAllWrites(ctx); err != nil {
		return store.SyncReport{}, err // a read-only open merges and sends nothing (WithWritesRefused)
	}
	a, err := e.attached(source)
	if err != nil {
		return store.SyncReport{}, err
	}
	dropSnapshot(ctx, a)
	rep, err := a.Backend.Sync(ctx)
	dropSnapshot(ctx, a) // readsnap.go: the next read sees what arrived
	if err != nil {
		return rep, err
	}
	if _, err := e.Refresh(ctx, source); err != nil {
		return rep, err
	}
	return rep, nil
}

// SyncRows is Sync without the cache refresh: source's changes are
// exchanged with its remote and the cache is left where it was, so the
// next Refresh reads what arrived from the cache's cursor.
//
// Why (devco:D-1145, bug hunt H-408): `lore sync` opens the stores
// row-only; refreshing a cache that was never filled after the exchange
// built it whole (seconds on a big store) for a command that reads none.
func (e *Engine) SyncRows(ctx context.Context, source store.Source) (store.SyncReport, error) {
	if err := e.refuseAllWrites(ctx); err != nil {
		return store.SyncReport{}, err // a read-only open merges and sends nothing (WithWritesRefused)
	}
	a, err := e.attached(source)
	if err != nil {
		return store.SyncReport{}, err
	}
	dropSnapshot(ctx, a)
	rep, err := a.Backend.Sync(ctx)
	dropSnapshot(ctx, a) // readsnap.go: the next read sees what arrived
	return rep, err
}

// HasOtherWriter is the DOCS O6 test for the one-time `_v:1 → _v:2`
// question on the first 0.1.18 write in a project (FORMAT_EVOLUTION rule
// 2, F5): ask only when the rows show a writer other than the caller. A row
// whose writer is unknown (no created_by and no updated_by, as in rows
// written before actors existed) does not count: a solo repo never asks.
// Phase 2 calls it before that write; the engine does not ask by itself.
//
// A v0.1.17 row names its writer in a table field instead of the envelope
// (v1CreatorField on memories and other knowledge rows); it counts too.
func HasOtherWriter(rows []row.Row, caller ids.ID[ids.Actor]) bool {
	for _, r := range rows {
		writers := []ids.ID[ids.Actor]{r.CreatedBy, r.UpdatedBy, r.HLC.Actor}
		if v, ok := r.Fields[v1CreatorField]; ok && v != nil {
			if a, err := ids.Parse[ids.Actor](v.String()); err == nil {
				writers = append(writers, a)
			}
		}
		for _, a := range writers {
			if !a.IsZero() && a != caller {
				return true
			}
		}
	}
	return false
}

// v1CreatorField is the v0.1.17 column holding a row's creator
// (created_by_actor_id), which `_v: 1` rows keep as an ordinary field.
const v1CreatorField = "created_by_actor_id"
