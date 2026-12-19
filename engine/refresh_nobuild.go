package engine

import (
	"context"
	"slices"
	"sync"

	"github.com/thesatellite-ai/lore/store"
)

// refresh_nobuild.go — a read that never builds a cache from nothing
// (bug hunt H-417, devco:D-1155).
//
// Why: since devco:D-1145 (H-408) lore sync opens the stores row-only and
// builds no cache, so the first command after a sync on a new machine, or
// after the caches were emptied or an upgrade replaced them, builds them.
// lore doctor was often that command: its open refreshed every attached
// store's cache from nothing (every row file read, decoded and written to
// SQLite with its search index), which took doctor from ~4 s to ~7.5 s on
// a laptop reading three stores (the v0.1.100 and v0.1.101 canaries:
// doctor-2), for checks that compare what a cache holds and find nothing
// in a cache that was never built. Under WithoutCacheBuild a refresh still
// brings a built cache up to date (the rows changed since its cursor), but
// leaves an empty one as it is for the next command that reads it (lore
// search, ask, sql), and the engine names it (UnbuiltCaches).

// cacheBuildKey marks a context whose refreshes build no cache from
// nothing (WithoutCacheBuild) or that builds them again (WithCacheBuild).
type cacheBuildKey struct{}

// WithoutCacheBuild is ctx for a run whose reads must not build a cache
// from nothing (lore doctor): a refresh of a source whose cache holds no
// cursor reads and applies nothing and the source is listed by
// UnbuiltCaches. A cache already built is still brought up to date.
func WithoutCacheBuild(ctx context.Context) context.Context {
	return context.WithValue(ctx, cacheBuildKey{}, true)
}

// WithCacheBuild undoes WithoutCacheBuild for one step that must fill a
// cache (doctor --fix rebuilding a stale search index).
func WithCacheBuild(ctx context.Context) context.Context {
	return context.WithValue(ctx, cacheBuildKey{}, false)
}

// cacheBuildOff reports a context marked WithoutCacheBuild.
func cacheBuildOff(ctx context.Context) bool {
	off, _ := ctx.Value(cacheBuildKey{}).(bool)
	return off
}

// unbuiltCaches is the set of sources whose cache a refresh left unbuilt
// under WithoutCacheBuild, until a later refresh fills it.
type unbuiltCaches struct {
	mu  sync.Mutex
	set map[store.Source]bool
}

// mark records whether source's cache was left unbuilt (true) or filled.
func (u *unbuiltCaches) mark(source store.Source, unbuilt bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !unbuilt {
		delete(u.set, source)
		return
	}
	if u.set == nil {
		u.set = map[store.Source]bool{}
	}
	u.set[source] = true
}

// UnbuiltCaches lists, sorted, the sources whose cache a refresh under
// WithoutCacheBuild left unbuilt and no later refresh filled: their cache
// answers no rows until the next command that reads it builds it.
func (e *Engine) UnbuiltCaches() []store.Source {
	e.unbuilt.mu.Lock()
	defer e.unbuilt.mu.Unlock()
	out := make([]store.Source, 0, len(e.unbuilt.set))
	for s := range e.unbuilt.set {
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}
