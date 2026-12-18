package git

// oldrowstap.go — lore doctor's old-row counts of the store folders a
// repo does not attach, taken from the full reads the same process
// already made of them (bug hunt H-397, devco:D-1135).
//
// Why: the first lore doctor after the lore home's cache was emptied
// builds the cache from every row file of every folder of each store
// clone (the unattached folders are sources of the combined cache too),
// then counted the rows of each unattached folder written in an older
// format by reading every one of its files from disk again
// (rowfs.OldRowsKept): ~15 s at 1.26M rows, after a build that had just
// decoded them all. Now each full read of a folder at HEAD notes, per
// table folder, which row files it read and how many of them OldRows
// counts, and the count takes a table folder from that note when git
// says its files on disk are HEAD's:
//
//	full read of folder F at h ─▶ per table folder of F: the name sum and
//	                              number of its row files at h, the
//	                              counts per table, and whether the read
//	                              had the content at h of every file (a
//	                              held row is read as its accepted
//	                              version: not)
//	OldRowsKnowledge().For(F)  ─▶ HEAD still h; `git status` of the clone's
//	                              tracked files (one per count of the
//	                              clone's folders, asked only when a table
//	                              folder has no kept count) names no path in the
//	                              table folder ─▶ rowfs.KnownOldRows,
//	                              true at the time the status was asked
//	rowfs.OldRowsKept          ─▶ a table folder not kept takes the known
//	                              counts when its files on disk have the
//	                              same name sum and number and none is
//	                              newer than that time (less the settle
//	                              time); every other one is read
//
// Exact by construction: a tracked file git reports unchanged has HEAD's
// content, which the read classified the way OldRows does
// (rowfs.OldRowTable); a file git does not track (a new or an ignored
// one) or a removed one changes the name sum, and a file written after the
// status is too new to be trusted. The status leaves untracked files out
// (the name sum finds them) and is not the kept answer HandChanges reads:
// that one is checked against a walk that stats every file of the clone
// (~12 s at 1.26M row files), git's own answer took 0.3 s.

import (
	"context"
	"maps"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/model/row"
)

// oldRowsTap is what the full reads of one clone at one commit noted.
type oldRowsTap struct {
	// commit is the HEAD the reads were made at
	commit string
	// folders are, by folder data path (rowfs Folder.DataPath), the
	// table folders read
	folders map[string]map[string]*oldRowsTable
}

// oldRowsTable is what a full read noted of one table folder.
type oldRowsTable struct {
	known rowfs.KnownOldTable
	// unread is true when the read did not have the content at the
	// commit of every row file of the table folder
	unread bool
}

// oldRowsTaps holds each clone's tap, by clean clone path; oldRowsTapMu
// guards every oldRowsTap.
var (
	oldRowsTaps  sync.Map
	oldRowsTapMu sync.Mutex
)

// oldNoted is old with name noted as a row of table t (made on first use).
func oldNoted(old map[string]row.Table, name string, t row.Table) map[string]row.Table {
	if old == nil {
		old = map[string]row.Table{}
	}
	old[name] = t
	return old
}

// tapOldRows notes, for a full read at commit h of b's folder listing
// paths (root-relative), each table folder's row files: had reports
// whether the read had the content at h of the file read under a name
// ("<h>:<path>" for a file read as it is at h), old the names of the rows
// OldRows counts with their table.
func (b *Backend) tapOldRows(h string, paths []string, had func(name string) bool, old map[string]row.Table) {
	if h == "" || b.folder == nil {
		return
	}
	tables := map[string]*oldRowsTable{}
	for _, p := range paths {
		rel, ok := b.folder.FileRel(p)
		if !ok {
			continue
		}
		name, _, ok := strings.Cut(rel, "/")
		if !ok {
			continue
		}
		t := tables[name]
		if t == nil {
			t = &oldRowsTable{known: rowfs.KnownOldTable{Old: map[string]int{}}}
			tables[name] = t
		}
		t.known.Names = rowfs.NameSum(t.known.Names, rel)
		t.known.Files++
		key := h + ":" + p
		if !had(key) {
			t.unread = true
			continue
		}
		if tb, ok := old[key]; ok {
			t.known.Old[tb.String()]++
		}
	}
	key := filepath.Clean(b.work)
	oldRowsTapMu.Lock()
	defer oldRowsTapMu.Unlock()
	v, _ := oldRowsTaps.Load(key)
	tap, _ := v.(*oldRowsTap)
	if tap == nil || tap.commit != h {
		tap = &oldRowsTap{commit: h, folders: map[string]map[string]*oldRowsTable{}}
		oldRowsTaps.Store(key, tap)
	}
	tap.folders[b.folder.DataPath()] = tables
}

// OldRowsKnowledge is what the full reads of one clone made in this
// process know for rowfs.OldRowsKept, checked against one `git status` of
// the clone asked at the current HEAD; For gives one folder's part. One
// count of a clone's folders asks it once: never kept across commands, so
// a long-lived process asks git again for each count.
type OldRowsKnowledge struct {
	at      time.Time
	dirs    map[string]bool // the folders holding a path the status names
	folders map[string]map[string]*oldRowsTable
}

// OldRowsKnowledge is the clone's knowledge at its current HEAD, nil when
// no full read was made at that HEAD in this process (the counts then
// read the files).
func (b *Backend) OldRowsKnowledge(ctx context.Context) (*OldRowsKnowledge, error) {
	if !b.CloneMode() {
		return nil, nil
	}
	h, err := b.head(ctx)
	if err != nil || h == "" {
		return nil, err
	}
	folders := tappedOldRows(b.work, h)
	if folders == nil {
		return nil, nil
	}
	at := time.Now() // before git looks: a file changed after it is too new to trust
	out, err := b.git.run(ctx, call{dir: b.work, args: oldRowsStatusArgs})
	if err != nil {
		return nil, err
	}
	if after, err := b.head(ctx); err != nil || after != h {
		return nil, err // HEAD moved while git looked: nothing is known
	}
	k := &OldRowsKnowledge{at: at, dirs: map[string]bool{}, folders: folders}
	for _, f := range splitZ(out) {
		if len(f) < len("XY ")+1 {
			continue
		}
		p := f[3:]
		d := path.Dir(p)
		if dir, ok := strings.CutSuffix(p, "/"); ok {
			d = dir // a folder git did not look into (a nested repository): itself
		}
		for ; d != "." && d != "/" && !k.dirs[d]; d = path.Dir(d) {
			k.dirs[d] = true
		}
	}
	return k, nil
}

// For is what k knows of the folder at data path dataPath (rowfs
// Folder.DataPath): its table folders a full read had whole at HEAD and
// in which the status names no path; nil for none.
func (k *OldRowsKnowledge) For(dataPath string) *rowfs.KnownOldRows {
	if k == nil {
		return nil
	}
	tables := k.folders[dataPath]
	if tables == nil {
		return nil
	}
	out := &rowfs.KnownOldRows{Below: row.FormatVersion, At: k.at, Tables: map[string]rowfs.KnownOldTable{}}
	for name, t := range tables {
		if t.unread || k.dirs[path.Join(dataPath, name)] {
			continue
		}
		out.Tables[name] = rowfs.KnownOldTable{Names: t.known.Names, Files: t.known.Files, Old: maps.Clone(t.known.Old)}
	}
	return out
}

// tappedOldRows is the tap of the clone at work at commit h, by folder
// data path (nil: none). A folder's tables are never changed once noted
// (a new read notes a new map), so the caller reads them without the lock.
func tappedOldRows(work, h string) map[string]map[string]*oldRowsTable {
	oldRowsTapMu.Lock()
	defer oldRowsTapMu.Unlock()
	v, _ := oldRowsTaps.Load(filepath.Clean(work))
	tap, _ := v.(*oldRowsTap)
	if tap == nil || tap.commit != h {
		return nil
	}
	return maps.Clone(tap.folders)
}

// oldRowsStatusArgs is the status OldRowsKnowledge asks: the tracked files
// that differ from HEAD (staged, changed on disk or removed).
var oldRowsStatusArgs = []string{"-c", "core.quotePath=false", "status", "--porcelain", "-z", "--untracked-files=no", "--no-renames"}
