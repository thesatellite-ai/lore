package wire

// storegone.go — a store the repo's committed .lore/stores.yaml attaches as
// a local folder (file://) that no longer exists (H-366, devco:D-1101): a
// repo whose config points at another repo's folder that was migrated,
// moved or deleted since. One dead entry used to fail every open of the
// repo with E_NOT_A_STORE, so `lore migrate run` and `lore fix --all
// --migrate` stopped on it and every doctor check "could not run". Now the
// open leaves the store out the way an unreachable org store is left out
// (state.unreachable): reads go on without it, a write that names it (or
// that could belong to it: no explicit target) is refused with the steps,
// and doctor reports it as a finding with the same steps.

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/folder"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/store"
)

// goneStore is one stores.yaml entry whose local folder no longer exists.
type goneStore struct {
	Name store.Source
	// Path is the folder the entry names (the file:// url's path; a
	// relative one taken from the repo top).
	Path string
	// Empty is true when the folder is still there with nothing in it (the
	// store's files were moved out of it), false when it is gone.
	Empty bool
}

// goneFolderStores splits the committed stores.yaml entries of the repo at
// top into those to open and those whose file:// folder no longer exists
// or is empty. Only a folder that is certainly absent (fs.ErrNotExist, a
// dangling link too) or holds no entry counts: any other failure, and a
// folder that holds something but is no store, is left to the open, which
// reports it as before.
func goneFolderStores(top string, stores []attach.Store) (keep []attach.Store, gone []goneStore) {
	for _, s := range stores {
		p, ok := localStorePath(top, s.URL)
		if !ok {
			keep = append(keep, s)
			continue
		}
		entries, err := os.ReadDir(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			gone = append(gone, goneStore{Name: s.Name, Path: p})
		case err == nil && len(entries) == 0:
			gone = append(gone, goneStore{Name: s.Name, Path: p, Empty: true})
		default:
			keep = append(keep, s)
		}
	}
	return keep, gone
}

// localStorePath is the folder of a file:// store url; ok is false for any
// other url (a git store has its own unreachable handling). A relative
// path (file://../other/.lore/stores, which the folder backend refuses) is
// taken from the repo top, so a dead one is left out like an absolute one;
// one whose folder is there still reaches the open and its E_STORE_SCHEME.
func localStorePath(top, raw string) (string, bool) {
	rest, ok := strings.CutPrefix(raw, folderURLScheme)
	if !ok {
		return "", false
	}
	if u, err := url.Parse(raw); err == nil {
		if p, perr := folder.PathOf(u); perr == nil {
			return p, true
		}
	}
	// only a path that starts with . or .. is read as relative: any other
	// url PathOf refused (file://host/x) keeps the open's E_STORE_SCHEME
	if rest, _, _ = strings.Cut(rest, "?"); top == "" || !strings.HasPrefix(rest, ".") {
		return "", false
	}
	return filepath.Join(top, filepath.FromSlash(rest)), true
}

// what is the shared head of the error, the notice and the doctor finding.
func (g goneStore) what() string {
	why := "that folder no longer exists"
	if g.Empty {
		why = "that folder is empty now (no lore store is left in it)"
	}
	return "store " + string(g.Name) + " is attached by this repo's " + attach.FileName + " at " + g.Path + ", and " + why
}

// steps are the ways out, each a command that runs in this repo as
// printed: drop the entry, or point it at where its rows went. When the
// folder sat inside another lore repo that still exists (another repo's
// .lore/stores), that repo's `lore store list` names where its rows are now.
func (g goneStore) steps() string {
	out := "drop it: lore store remove --name " + string(g.Name) + " (asks first; --yes for scripts); or, if its rows moved to another store, point it there: lore store set-url --name " + string(g.Name) + " --url <url>"
	if owner := loreRepoAbove(g.Path); owner != "" {
		out += " (lore store list in " + owner + " shows where that repo keeps its rows now)"
	}
	return out
}

// err is a write's refusal while the store is left out (unreachableGuard,
// unreachableTarget).
func (g goneStore) err() error {
	return errs.New(errs.NotAStore, g.what()+", so lore left it out: nothing is written to it").WithHint(g.steps())
}

// line is the notice an open prints and doctor's finding message.
func (g goneStore) line() string {
	return g.what() + ": lore reads, migrates and fixes the rest without it"
}

// loreRepoAbove is the folder holding the .lore that p sits in (p is
// <repo>/.lore/... ), when that folder still has its .lore; "" otherwise.
func loreRepoAbove(p string) string {
	for dir := filepath.Dir(p); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if filepath.Base(dir) != ".lore" {
			continue
		}
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			return filepath.Dir(dir)
		}
		return ""
	}
	return ""
}

// goneErrs are the left-out errors of gone, keyed by store, for
// state.unreachable.
func goneErrs(gone []goneStore, into map[store.Source]error) map[store.Source]error {
	if len(gone) == 0 {
		return into
	}
	if into == nil {
		into = make(map[store.Source]error, len(gone))
	}
	for _, g := range gone {
		into[g.Name] = g.err()
	}
	return into
}

// isGoneStoreErr tells a gone folder store's entry in state.unreachable
// from an unreachable org store's (unreachableGuard words them apart).
func isGoneStoreErr(err error) bool {
	return errs.Has(err, errs.NotAStore)
}

// onlyGoneStores is the first gone folder store (by name) of left, when
// every store left out at open is one; ok is false when an unreachable org
// store is among them (its own wording and hint answer).
func onlyGoneStores(left map[store.Source]error) (store.Source, bool) {
	var first store.Source
	for n, err := range left {
		if !isGoneStoreErr(err) {
			return "", false
		}
		if first == "" || n < first {
			first = n
		}
	}
	return first, first != ""
}

// goneGuard is unreachableGuard for a repo whose only left-out stores are
// gone folders: a write with no explicit target could belong to one of
// them (its links or precedence), so it is refused with the gone store's
// steps, as a client repo's repo-store write is (the leak check cannot
// compare against rows it cannot read). Any other target writes.
func goneGuard(ctx context.Context, opts Options, target store.Source, gone error) error {
	switch target {
	case "":
		return errs.Prefix("cannot tell where this write belongs (or name the target: --to repo or --to <store>)", gone)
	case store.SourceRepo:
		if client, _ := repoIsClient(ctx, opts); client {
			return errs.Prefix("cannot check this write for internal content", gone)
		}
	}
	return nil
}

// goneStoreFindings are doctor's warnings for the stores this repo's
// stores.yaml attaches as folders that no longer exist: a finding with the
// steps, never an error that stops the other checks.
func (a *App) goneStoreFindings(ctx context.Context) []DoctorFinding {
	top, err := a.repoTop(ctx)
	if err != nil || top == "" {
		return nil
	}
	c, err := readStoresFile(top)
	if err != nil {
		return nil // the open reports a stores.yaml it cannot read
	}
	_, gone := goneFolderStores(top, c.Stores)
	out := make([]DoctorFinding, 0, len(gone))
	for _, g := range gone {
		out = append(out, DoctorFinding{Check: DoctorCheckStoreAccess, Level: DoctorWarning, Message: g.line(), Fix: g.steps()})
	}
	return out
}
