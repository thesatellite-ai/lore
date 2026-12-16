package wire

// fixmigrate_current.go — lore fix's migrate step on a repo that needs no
// migration (devco:D-1102). The step used to learn "current" from
// `lore migrate status` (App.Status), which opens every store the repo
// attaches and reads every row in it; each open of a git store takes that
// store's lock. Under lore fix --all, repos sharing the personal store or
// an org store then queued on one lock for a step with nothing to do, and
// a repo whose turn came late failed "migrate" with E_STORE_LOCKED and the
// false "rows still in the lore 0.1.17 format". The files on disk answer
// the same question without opening a store:
//
//	migrateCurrentOnDisk ─▶ format 2 recorded in _meta.json, no 0.1.17 row in
//	                        .lore/data, no 0.1.17 database or backup file
//	                     ─▶ no shared-database pointer, none to heal
//	                     ─▶ no interrupted migration journal
//	                     ─▶ no 0.1.17 personal rows left after a flatten
//	                     ─▶ every store it uses: a clone or folder on disk
//	                        whose marker is current
//	  all yes ─▶ "current", nothing opened; any doubt ─▶ the full check

import (
	"context"
	"net/url"
	"os"
	"path/filepath"

	"github.com/thesatellite-ai/lore/adapters/backend/folder"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/logic/fileuri"
)

// migrateCurrentOnDisk reports, from files on disk alone, that the migrate
// step has nothing to do in the repo at top: every condition under which
// fixMigrateStep runs a migration is read without opening a store. false
// means "not sure": the step then runs its full check.
func (a *App) migrateCurrentOnDisk(ctx context.Context, top string) bool {
	// the format recorded in _meta.json, not the one guessed from the row
	// files: a 0.1.17 project whose rows are only in its database has no
	// row file to tell it by
	pf, err := rowfs.ReadProjectFormat(top)
	if err != nil || pf.Format != rowfs.ProjectFormatCurrent || hasV017Rows(top) {
		return false
	}
	for _, f := range v017RepoFiles {
		if _, err := os.Lstat(filepath.Join(top, filepath.FromSlash(f))); err == nil {
			return false // a 0.1.17 database or backup: the full check reads it
		}
	}
	if _, modeB := FindModeBPointer(top); modeB {
		return false
	}
	if _, heal := modeBHealNeeded(top); heal {
		return false
	}
	_, path, err := a.journalPath(ctx)
	if err != nil {
		return false
	}
	if j, ok, jerr := readJournal(path); jerr != nil || (ok && j.Phase == phaseRunning) {
		return false
	}
	mc, err := readMachineConfig(a.opts.Home)
	if err != nil || mc.flattenedLocalPersonal(ctx, a.opts.Home, a.opts.rowfsOptions()...) != "" {
		return false
	}
	return a.storesCurrentOnDisk(ctx)
}

// storesCurrentOnDisk reports whether every store the repo uses that this
// person may change (the ones v017Stores looks at) has a folder on disk
// whose marker is the current one. A store with no clone yet, a url that
// does not parse, a marker that cannot be read or one still v0.1.17's is
// "not sure" (false): the full check opens it and says what it found.
func (a *App) storesCurrentOnDisk(ctx context.Context) bool {
	var stores []attach.Store
	list, err := a.ListStores(ctx)
	if err != nil {
		return false
	}
	for _, e := range list {
		if !e.ReadOnly {
			stores = append(stores, attach.Store{URL: e.URL, Branch: e.Branch})
		}
	}
	stores = append(stores, a.orgStoresHere(ctx)...)
	for _, s := range stores {
		dir, ok := storeFolderOnDisk(a.opts.Home, s)
		if !ok {
			return false
		}
		if m, merr := rowfs.ReadMarker(dir); merr != nil || m.Version < rowfs.MarkerFirstStores {
			return false
		}
	}
	return true
}

// storeFolderOnDisk is the folder holding s on this machine without
// opening it: a folder store's own folder, a git store's clone folder
// (the one the git opener uses); ok is false when it cannot be told.
func storeFolderOnDisk(home string, s attach.Store) (string, bool) {
	if dir := cloneDirOf(home, s); dir != "" {
		return dir, true
	}
	canon, err := canonical(attach.Store{URL: s.URL, Branch: s.Branch})
	if err != nil {
		return "", false
	}
	u, err := url.Parse(canon)
	if err != nil || u.Scheme != folder.Scheme {
		return "", false
	}
	return fileuri.OSPath(u.Path), true
}
