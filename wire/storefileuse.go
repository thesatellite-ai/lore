package wire

// storefileuse.go — what a changed file of a store clone that is not a
// row file asks of an answer kept from the stores' rows (devco:D-1154,
// bug hunt H-416).
//
// Why: the answers lore keeps between commands (the leak index, the kept
// secret rules, the private render's per-folder keys) are brought up to
// date from the paths a sync changed. Every path that was not a row file
// counted as "what attaches, or how, may have changed": a teammate's
// purge (_purged.json), a new folder somewhere else in the store
// (<folder>/_meta.json) or a git host's README built the whole leak index
// again on the next commit (0.32 s -> 1.18 s on a laptop, the v0.1.101
// release canary). Each kind of file is told apart here, once:
//
//	_purged.json of any folder        inert: it only stops a write from
//	                                  bringing a purged id back; no read
//	                                  of rows reads it
//	README*, LICENSE*, .gitignore,    inert: a git host's starter files,
//	.gitattributes at the top,        lore's CI workflow, the copy of the
//	.github/workflows/lore-*.yml,     org file `lore migrate` keeps, and
//	lore-org.yaml.migrated, OS junk   operating-system clutter
//	<folder>/_meta.json               the folder's identity and format:
//	                                  only an answer that reads that folder
//	                                  is built again
//	anything else                     setup: the store's marker (its
//	                                  visibility), the signpost, the org
//	                                  file, a file lore does not know
//
// A caller keeps its own rules for row files (storeFileRow).

import (
	"path"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
)

// storeFileUse is what one changed path of a store clone asks of a kept
// answer (storeFileUseOf).
type storeFileUse uint8

const (
	// storeFileRow is a row file: the caller's own rules decide.
	storeFileRow storeFileUse = iota
	// storeFileInert is a file no read of rows reads: nothing kept
	// changes.
	storeFileInert
	// storeFileFolder is a folder's _meta.json: an answer that reads that
	// folder is built again, any other keeps.
	storeFileFolder
	// storeFileSetup is any other file: which folders attach, or how, may
	// have changed, so the answer is built again.
	storeFileSetup
)

// storeFileUseOf tells what the path p of a store clone (slash separated,
// from the clone's top, as git prints it) asks of a kept answer; folder is
// the folder whose file it is for storeFileRow and storeFileFolder
// (rowfs.FolderRoot for the store's own _store/).
func storeFileUseOf(p string) (use storeFileUse, folder string) {
	if f, _, ok := rowfs.LayoutStore.SplitRowPath(p); ok {
		return storeFileRow, f
	}
	if f, name, ok := rowfs.LayoutStore.SplitFolderFile(p); ok {
		if name == rowfs.PurgedFileName {
			return storeFileInert, f
		}
		return storeFileFolder, f
	}
	name := path.Base(p)
	switch {
	case rowfs.IsOSJunk(name), rowfs.IsStarterFile(p), name == rowfs.OrgFileKeptName,
		path.Dir(p) == ".github/workflows" && rowfs.StoreFileAllowed(p): // lore's CI workflow
		return storeFileInert, ""
	}
	return storeFileSetup, ""
}

// rowTableOf is the table name of the row file p of a store clone ("" for
// any other path).
func rowTableOf(p string) string {
	_, rel, ok := rowfs.LayoutStore.SplitRowPath(p)
	if !ok {
		return ""
	}
	t, _, _ := rowfs.ParseRowPath(rel)
	return t.String()
}
