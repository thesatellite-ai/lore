package wire

import (
	"context"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/policy"
	opssettings "github.com/thesatellite-ai/lore/ops/settings"
	"github.com/thesatellite-ai/lore/store"
)

// ShareableStores lists the attached stores (never store.SourceRepo) whose
// lore-store.yaml marker reads visibility: shareable (CFG4/CFG6: a committed
// render holds repo rows plus these stores only). A backend without a
// marker, or a marker without a visibility, counts as internal (fail
// closed). Order is the engine's Stores() order. Inside a store folder the
// folder's own store answers for the repo store (RepoStandsFor), so it is
// left out too: a caller that reads the repo store and these would read
// the folder twice (devco D-479).
func (a *App) ShareableStores(ctx context.Context) ([]store.Source, error) {
	st, err := a.hookRowsState(ctx) // the stores' markers only (devco:D-1145: lore sync's render check)
	if err != nil {
		return nil, err
	}
	var out []store.Source
	for _, name := range st.eng.Stores() {
		if name == store.SourceRepo || name == st.here {
			continue
		}
		m, ok := concrete(st.byName[name]).(markerOf)
		if ok && m.Marker().Visibility == rowfs.VisibilityShareable {
			out = append(out, name)
		}
	}
	return out, nil
}

// RepoStandsFor is the attached store that answers when an operation
// names the repo store: inside a store folder (a clone's folder, not a code
// repo) it is that folder's store (engine.WithRepoAlias, storehere.go);
// "" in a code repo, whose repo store is its own. Why (devco D-479): a
// caller that reads store.SourceRepo and then every attached store by
// name must skip this one, or each row of the folder is read twice (in a
// store folder `lore context` printed every rule and memory twice).
func (a *App) RepoStandsFor(ctx context.Context) (store.Source, error) {
	st, err := a.state(ctx)
	if err != nil {
		return "", err
	}
	return st.here, nil
}

// StoreLevel implements settings.Leveler: the attached store's settings
// level (engine.Level); ok=false before the App opened or for a store that
// is not attached.
func (a *App) StoreLevel(name store.Source) (policy.Level, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.st == nil || !slices.Contains(a.st.eng.Stores(), name) {
		return "", false
	}
	return a.st.eng.Level(name), true
}

// StoreLabel is how a row's store is shown beside it ("[label]"): the
// attached name, with "/<folder>" added when the store is attached at a
// non-root folder and its name does not already say so. v0.1.17 showed
// the org store's linked folder this way (`[northwind/acme]`), while the
// core attaches that folder under the bare org name so `--to northwind`
// keeps working. The repo store, a store attached at its root, a
// `<store>/<folder>` name, and a name this App does not know (or an App
// not opened yet) are returned unchanged.
func (a *App) StoreLabel(name store.Source) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.st == nil || strings.Contains(string(name), targetSep) {
		return string(name)
	}
	f := strings.Trim(a.st.folders[name], "/")
	if f == "" || f == rowfs.FolderRoot {
		return string(name)
	}
	return string(name) + targetSep + f
}

var _ opssettings.ResourceViewer = (*App)(nil)

// ResourceStores implements settings.ResourceViewer: in a client repo only
// the repo store (RES 3.9: a client repo never lists store resources, even
// on an agency machine with the store attached); elsewhere every attached
// store, as Stores.
func (a *App) ResourceStores() []store.Source {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.st == nil {
		return nil
	}
	if a.st.eng.IsClient(store.SourceRepo) {
		return []store.Source{store.SourceRepo}
	}
	return a.st.eng.Stores()
}

// ClientRepo reports whether the repo store is a client repo (opening the
// App if needed), for surfaces outside the core that list store rows
// (RES 3.9: the old external rows must leave resources out there).
func (a *App) ClientRepo(ctx context.Context) (bool, error) {
	st, err := a.hookRowsState(ctx) // the setup only: lore sync fills no cache for it (devco:D-1145)
	if err != nil {
		return false, err
	}
	return st.eng.IsClient(store.SourceRepo), nil
}

// LinkedByRemote is the remote a store link names this repo by when the
// repo holds no lore data (no .lore/ at its top), "" otherwise. render
// asks it (devco D-429): a linked own repo with no .lore folder gets the
// private render instead of the not-set-up refusal.
func (a *App) LinkedByRemote(ctx context.Context) string { return linkedByRemote(ctx, a.opts) }
