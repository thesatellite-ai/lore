package wire

// heldremoval.go — a row whose removal is held back is found by its id
// from every folder (devco:D-1185, bug hunt H-446). The by-id lookups
// (idfolder.go in a repo or a store clone, targetoutside.go outside one)
// look for <folder>/<table>/<id>.json in the store clones on disk. When
// someone who may not removes a row file by hand, every reader holds the
// removal back: lists still show the row, but its file is gone, so `lore
// rule show --id` answered E_NOT_FOUND from every place that does not
// attach the folder. The lookups now ask the stores' holds as well:
//
//	<id>.json live in a folder ─▶ the holder, as before
//	                  └▶ its read finds no row (a held new row: a row file
//	                     moved there by hand) ─▶ look again, without it
//	no live file ─▶ a held removal in a folder ─▶ the holder
//	             └▶ else the tombstone, or "in no store"
//
// so only a lookup that would have failed asks a store for its holds (a
// clone opened for it costs ~20 ms).
//
// and a command by id that worked on such a row says on stderr that its
// removal is held back, by whom and in which commit.

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/fspath"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/op"
)

// heldLookup is the held changes of one id, each clone asked once per
// lookup (the scans of one lookup read the same clones again).
type heldLookup struct {
	a  *App
	id ids.AnyID
	by map[string][]gitbackend.HeldRow // clone dir ─▶ its held changes of id
}

// heldLookupOf is the held lookup of id; nil for what is no row id.
func (a *App) heldLookupOf(id string) *heldLookup {
	anyID, err := ids.ParseAny(id)
	if err != nil {
		return nil
	}
	return &heldLookup{a: a, id: anyID, by: map[string][]gitbackend.HeldRow{}}
}

// in is what f's folder holds back of the id; ok is false when nothing.
// A store whose holds cannot be read holds nothing here: the read of the
// folder itself then reports why.
func (l *heldLookup) in(ctx context.Context, f orgFolder) (gitbackend.HeldRow, bool) {
	if l == nil || f.Dir == "" {
		return gitbackend.HeldRow{}, false
	}
	held, asked := l.by[f.Dir]
	if !asked {
		held = l.a.heldRowsOf(ctx, f, l.id)
		l.by[f.Dir] = held
	}
	i := slices.IndexFunc(held, func(h gitbackend.HeldRow) bool { return h.Folder == f.Folder })
	if i < 0 {
		return gitbackend.HeldRow{}, false
	}
	return held[i], true
}

// removedIn reports whether f's reads serve the id though its file is gone.
func (l *heldLookup) removedIn(ctx context.Context, f orgFolder) bool {
	h, ok := l.in(ctx, f)
	return ok && h.Removal()
}

// skipUnreadKey marks the second look of a command by id (rerunHeldMove).
type skipUnreadKey struct{}

// unreadIn reports whether the id's live file in f is a held new row (a
// row moved there by someone who may not), which no read of f serves. It
// asks only on the second look (rerunHeldMove).
func (l *heldLookup) unreadIn(ctx context.Context, f orgFolder) bool {
	if again, _ := ctx.Value(skipUnreadKey{}).(bool); !again {
		return false
	}
	h, ok := l.in(ctx, f)
	return ok && !h.Served
}

// rerunHeldMove is the ctx to run a command by id again with when it found
// no row (err) because a row file was moved by hand and both halves are
// held back: the file it has now is read by nobody, and the folder it left
// still serves the row. ok is false in every other case. A command that
// found no row wrote nothing, so running it again is safe.
func (a *App) rerunHeldMove(ctx context.Context, e op.Entry, d op.Decoder, err error) (context.Context, bool) {
	var le *errs.Error
	if err == nil || !errors.As(err, &le) || le.Code != errs.NotFound {
		return ctx, false
	}
	in, derr := e.Decode(d)
	if derr != nil {
		return ctx, false
	}
	if id := rowIDOf(in); id == "" || !strings.Contains(le.Message, id) || !storedRowID(id) {
		return ctx, false
	}
	if _, live, first := a.rowLookupOutside(ctx, in); !live || first.livePath == "" {
		return ctx, false // no file anywhere: the first look asked the holds
	}
	again := context.WithValue(ctx, skipUnreadKey{}, true)
	if _, live, look := a.rowLookupOutside(again, in); !live || look.livePath != "" {
		return ctx, false
	}
	a.dropStoreOnly()
	return again, true
}

// dropStoreOnly lets go of a store-only open, so the next run opens as the
// first one did: in a repo lore is not set up in, the run after one on a
// store alone was refused with "this command needs a repo".
func (a *App) dropStoreOnly() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.st == nil || !a.st.storeOnly {
		return
	}
	_ = a.letGoLocked(a.st) // setaside.go; the next run opens its own
	a.opened, a.st, a.err = false, nil, nil
	a.cfgOpened, a.cfgErr = a.cfg != nil, nil
}

// heldRowsOf asks the clone f's folder is in for the held changes of id:
// the backend this App has open on that clone, else one opened for it.
func (a *App) heldRowsOf(ctx context.Context, f orgFolder, id ids.AnyID) []gitbackend.HeldRow {
	if g := a.openClone(f.Dir); g != nil {
		held, _ := g.HeldByID(ctx, id)
		return held
	}
	g, done := a.cloneBackend(ctx, attach.Store{URL: f.URL, Branch: f.Branch})
	defer done()
	if g == nil || !fspath.Same(g.Dir(), f.Dir) {
		return nil // a store that is no git clone holds nothing back
	}
	if !g.HasOrgFolder() {
		// a client store is judged by its org's roster (linkRosterSources)
		if roster, ok := rosterStoreOf(a.opts.Home, f.Org); ok {
			org, orgDone := a.cloneBackend(ctx, roster)
			defer orgDone()
			if org != nil {
				g.SetRosterSource(org)
			}
		}
	}
	held, _ := g.HeldByID(ctx, id)
	return held
}

// openClone is the git backend this App has open on the clone at dir, nil
// when none is.
func (a *App) openClone(dir string) *gitbackend.Backend {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.st == nil {
		return nil
	}
	for _, b := range a.st.byName {
		if g, ok := concrete(b).(*gitbackend.Backend); ok && g.CloneMode() && fspath.Same(g.Dir(), dir) {
			return g
		}
	}
	return nil
}

// cloneBackend opens the git store s names, nil when it is none or does
// not open; done closes it.
func (a *App) cloneBackend(ctx context.Context, s attach.Store) (g *gitbackend.Backend, done func()) {
	canon, err := canonical(s)
	if err != nil {
		return nil, func() {}
	}
	b, err := a.openStore(ctx, canon, s.URL)
	if err != nil {
		return nil, func() {}
	}
	g, ok := concrete(b).(*gitbackend.Backend)
	if !ok || !g.CloneMode() {
		g = nil
	}
	return g, func() { _ = b.Close() } // opened to be read only
}

// rosterStoreOf is the store of org's entry in the home's config that
// holds its org folder (the roster); ok is false when none is known.
func rosterStoreOf(home, org string) (attach.Store, bool) {
	cfg, _, err := orgcfg.LoadConfig(home)
	if err != nil || cfg == nil || org == "" {
		return attach.Store{}, false
	}
	o := cfg.FindOrg(org)
	if o == nil {
		return attach.Store{}, false
	}
	s := orgFolderStoreOf(o)
	if s == nil {
		return attach.Store{}, false
	}
	return attach.Store{URL: s.URL, Branch: s.Branch}, true
}

// noteHeldRemoval says on stderr that the removal of the row a command by
// id just worked on is held back. It asks only the clones this command
// opened, and git only when one of them holds something of the id back
// (MayHold), so any other command by id pays nothing for it.
func (a *App) noteHeldRemoval(ctx context.Context, e op.Entry, d op.Decoder) {
	in, err := e.Decode(d)
	if err != nil {
		return
	}
	id, err := ids.ParseAny(rowIDOf(in))
	if err != nil {
		if id, err = ids.ParseAny(idArg(e, d)); err != nil {
			return
		}
	}
	a.mu.Lock()
	st := a.st
	a.mu.Unlock()
	if st == nil {
		return // the command opened no store
	}
	for _, src := range slices.Sorted(maps.Keys(st.byName)) {
		g, ok := concrete(st.byName[src]).(*gitbackend.Backend)
		if !ok || !g.CloneMode() || !g.MayHold(id) {
			continue
		}
		folder := st.folders[src]
		if folder == "" {
			folder = rowfs.FolderRoot
		}
		held, herr := g.HeldByID(ctx, id)
		if herr != nil {
			continue // the command itself worked; doctor reports a store it cannot read
		}
		for _, h := range held {
			if !h.Removal() || h.Folder != folder {
				continue
			}
			c := heldChange{src: src, held: h.HeldChange, url: g.RemoteURL(), folder: st.folders[src], dir: g.Dir()}
			a.notice("lore: " + id.String() + " was removed by hand and the removal is " + a.heldLine(ctx, c) + "; this is the last accepted version. " + h.PutBack)
			return
		}
	}
}
