package wire

// leak_rowcache.go — the leak check's index rows, kept between commands
// (devco:D-1105, hunt H-369; devco:D-1106, hunt H-370).
//
// Why: every `lore check leaks` (the pre-commit hook, and the commit-msg
// hook even for a one-line message) listed every core table of every
// internal store, which reads and decodes every row file of the store
// clones, and normalised every row's text again. In a client repo linked
// to a team store of ~10k rows that was minutes per call on a laptop, so
// every commit took two of them. The rows only change when a store does,
// so they are kept in one file per repo and its choices (D-1105).
//
// H-370: telling whether the kept rows still held opened every attached
// store (to list them, with their branch layers and history), and every
// sync that brought one teammate's note built all the rows again: ~7 s
// warm and ~38 s cold on a store of ~10,600 commits and ~220 layer refs.
// Now the kept file records what it was built from (storesnap.go: the
// config files and one `git status` per store clone) and the stores it
// read (clone, folder, label, metadata keys), so:
//
//	same snapshot            the kept rows, no store opened, no row read
//	a clone moved or edited  the row files that changed (git diff between
//	                         the two HEADs, and what git status lists) are
//	                         read from the clone and their rows added; a
//	                         changed file of another kind (metadata keys,
//	                         allows, roster, policies, a folder or store
//	                         file) or a branch layer that moved under a
//	                         read through it builds everything again
//	config changed           everything built again, from the open stores
//
// A changed note keeps its earlier version in the index next to the new
// one until the next full build: an earlier text was internal too, and an
// edit lore holds back (the store's authority) still shows that text to
// everyone, so dropping it could let it through. A store that is not a git
// clone, or a read that lays an open stage over the store, is never kept:
// it is read as before.
//
// The file is written through a temporary file and a rename, so two hooks
// running at once never read half a file; one that cannot be read or
// decoded is a miss, never an error.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// leakRowsCacheDir is the folder under the lore home's cache that holds
// the cached leak index rows, one file per scope: the repo checked, and
// the stores its check reads and how.
const leakRowsCacheDir = "leakindex"

// leakRowsKeep is how many scope files the folder keeps; writing one more
// removes the least recently written, so the folder never grows past it.
const leakRowsKeep = 16 // homelayout.go names the number

// leakRowsFormat is the layout of a cached file and of the rows in it;
// raise it whenever leakIndexRows, leakRosterRows, leakcheck.IndexRow or
// leakRowsFile change what they hold, so an old file is never read as a
// new one.
const leakRowsFormat = 2

// leakGrowthMax is how many times the rows of the last full build the
// kept rows may grow to by added versions of changed notes before the next
// change builds them all again (the earlier versions go then).
const leakGrowthMax = 2

// leakRowsFile is one cached file: the scope it was built for, what it was
// built from, the stores it read and the rows.
type leakRowsFile struct {
	Format int
	Scope  string
	Snap   storeSnap
	// Stores are the stores the rows were read from (indexed ones only).
	Stores []leakStoreRec
	// Layered: some indexed store was read through a branch layer, so a
	// moved layer ref changes its rows.
	Layered bool
	// Built is how many rows the last full build made (leakGrowthMax).
	Built int
	Rows  []leakcheck.IndexRow
	// Allows are the text allows of the indexed stores before
	// leakcheck.ResolveTextAllows (which reads Rows), RepoKeys the repo's
	// live key rows (a client repo only).
	Allows   []leakcheck.TextAllow
	RepoKeys []leakRepoKey
	// LayerRefs are the branch layer refs the read went through, by clone
	// folder, with the commit each named; LayerRefsKept says they were
	// recorded (a file an earlier lore wrote has none, and an empty map is
	// not kept by gob). devco:D-1126: a move of another layer keeps the
	// rows, a move of a read layer reads what it changed.
	LayerRefs     map[string]map[string]string
	LayerRefsKept bool
}

// leakStoreRec is one indexed store as the rows were read from it.
type leakStoreRec struct {
	Name     store.Source
	Dir      string // the store clone
	Folder   string // the folder attached, rowfs.FolderRoot for the root
	Label    string
	WithMeta bool
	Keys     map[string]leakKeyRec
}

// leakKeyRec is leakKey as the cache file keeps it.
type leakKeyRec struct {
	Type                string
	Internal, Sensitive bool
}

// leakRepoKey is one live key row of the checked repo (withRepoKeys).
type leakRepoKey struct {
	ID, Name, Scope string
}

// leakStored is what a leak setup reads from the stores, kept or built.
type leakStored struct {
	rows     []leakcheck.IndexRow
	allows   []leakcheck.TextAllow // resolved against rows
	repoKeys []leakRepoKey
}

// leakStoredCached is the store-derived part of a leak setup (see the file
// comment): kept, brought up to date from the changed row files, or built
// from the open stores. repoKeys reads the repo's own key rows too (a
// client repo).
func (a *App) leakStoredCached(ctx context.Context, client bool, expected []store.Source, shared, noMeta map[store.Source]bool, repoKeys bool) (leakStored, error) {
	if engine.ReadsStage(ctx) {
		return a.leakStoredBuild(ctx, client, expected, shared, noMeta, repoKeys)
	}
	scope := a.leakScopeKey(client, expected, shared, noMeta, repoKeys)
	path := filepath.Join(a.opts.Home, cacheDir, leakRowsCacheDir, scope[:32]+".gob")
	trace, start := leakTrace(os.Stderr), time.Now()
	why := leakWhyNoFile
	if f, ok := readLeakRowsFile(path, scope); ok {
		d, snapWhy := a.snapCompareWhy(ctx, f.Snap)
		why = snapWhy
		if snapWhy == "" {
			if d.Same {
				trace("leak index: kept, 0 row files read")
				return f.stored(), nil
			}
			n, full := a.leakRowsUpdate(ctx, &f, d, client)
			if full == "" {
				writeLeakRowsFile(path, f)
				trace("leak index: updated, " + strconv.Itoa(n) + " changed row files read")
				return f.stored(), nil
			}
			why = full
		}
	}
	f, stats, ok, err := a.leakRowsFull(ctx, client, expected, shared, noMeta, repoKeys)
	if err != nil {
		return leakStored{}, err
	}
	if ok {
		f.Scope = scope
		writeLeakRowsFile(path, f)
	}
	trace("leak index: full build (" + why + "), " + strconv.Itoa(stats.files) + " row files read from " + strconv.Itoa(stats.clones) +
		" store clones, " + strconv.Itoa(stats.listed) + " store tables listed one by one, " + time.Since(start).Round(time.Millisecond).String())
	return f.stored(), nil
}

// Why a leak check builds its index in full, as LORE_TRACE prints it.
// devco:D-1126 (hunt H-388): each names the kind of change, never a path
// or a row, so a slow commit on a laptop says which trigger it met.
const (
	leakWhyNoFile = "no kept index"
	// the snapshot's reasons (snapWhy*): lore's setup changed, a store
	// clone could not be read, the code branch reads other branch layers,
	// a store's history was rewritten
	// leakWhyStores: a store change only a full build reads, of a kind
	// the more precise reasons below do not name (the old tip gone, a
	// file that cannot be read, many edited notes)
	leakWhyStores = "a store change only a full build reads"
	// leakWhyStoreFile: a store file a full build reads changed (the
	// marker, the org file, a file lore does not know: storeFileSetup):
	// which folders attach, or how, may have changed. A purge record, a
	// starter file or a folder the index does not read keeps the index
	// (devco:D-1154).
	leakWhyStoreFile = "a store change only a full build reads: a store file (the marker, the org file or one lore does not know)"
	// leakWhyFolderFile: the _meta.json of a folder the index reads (its
	// identity or format) changed
	leakWhyFolderFile = "a store change only a full build reads: the _meta.json of a folder the index reads"
	// leakWhyKeys: a metadata key, a policy (the branch layer mode) or a
	// text allow changed: what every row of the store indexes, or how the
	// store is read
	leakWhyKeys = "a store change only a full build reads: metadata keys, policies or text allows"
	// leakWhySetup: a project, repo or project member row changed: where
	// projects and repos live
	leakWhySetup = "a store change only a full build reads: projects or repos"
	// leakWhyNames: a roster change in a store whose text allows name
	// their authors by the roster
	leakWhyNames = "a store change only a full build reads: the roster of a store with text allows"
	// leakWhyLayerMoved: a branch layer moved and the layers the index
	// read are not known (an index an earlier lore kept) or cannot be read
	leakWhyLayerMoved = "a store change only a full build reads: a branch layer moved"
	// leakWhyLayerMade: a branch layer the read goes through was made or
	// removed (a branch's first note)
	leakWhyLayerMade = "a store change only a full build reads: a branch layer was made or removed"
)

// leakTrace is the leak index's LORE_TRACE=1 line printer (signalsTrace:
// counts and timings only, never row content); a no-op when tracing is
// off. Why: a slow commit hook says whether the index was kept, brought up
// to date or built in full, and how much it read (devco:D-1110).
func leakTrace(w io.Writer) func(string) {
	if t := signalsTrace(w); t != nil {
		return t
	}
	return func(string) {}
}

// leakBuildStats is what a full build read (leakTrace).
type leakBuildStats struct {
	// files and clones: the row files read and the store clones they came
	// from (leakCloneReader); listed: the store tables read through the
	// engine instead (a store that is not a git clone, or a staged read).
	files, clones, listed int
}

// stored is the setup part f keeps.
func (f leakRowsFile) stored() leakStored {
	return leakStored{rows: f.Rows, allows: leakcheck.ResolveTextAllows(slices.Clone(f.Allows), f.Rows), repoKeys: f.RepoKeys}
}

// leakScopeKey names a call's file: the repo and the call's own choices
// (what the stores are and their versions are in the file's snapshot).
func (a *App) leakScopeKey(client bool, expected []store.Source, shared, noMeta map[store.Source]bool, repoKeys bool) string {
	var b strings.Builder
	b.WriteString("format " + strconv.Itoa(leakRowsFormat) + "\nrepo " + a.projectDir() + "\nclient " + strconv.FormatBool(client) + "\nrepokeys " + strconv.FormatBool(repoKeys) + "\n")
	names := make([]string, 0, len(expected))
	for _, n := range expected {
		names = append(names, string(n))
	}
	sort.Strings(names)
	b.WriteString("expected " + strings.Join(names, ",") + "\n")
	for _, m := range []struct {
		label string
		set   map[store.Source]bool
	}{{"shared", shared}, {"nometa", noMeta}} {
		var on []string
		for n, v := range m.set {
			if v {
				on = append(on, string(n))
			}
		}
		sort.Strings(on)
		b.WriteString(m.label + " " + strings.Join(on, ",") + "\n")
	}
	a.mu.Lock()
	for _, x := range a.extra {
		b.WriteString("extra " + string(x.Name) + " " + x.URL + " " + x.Folder + " " + x.Branch + "\n")
	}
	a.mu.Unlock()
	return hashHex(b.String())
}

// leakStoredBuild reads the setup part from the open stores, keeping
// nothing (a read over an open stage).
func (a *App) leakStoredBuild(ctx context.Context, client bool, expected []store.Source, shared, noMeta map[store.Source]bool, repoKeys bool) (leakStored, error) {
	f, _, _, err := a.leakRowsFull(ctx, client, expected, shared, noMeta, repoKeys)
	if err != nil {
		return leakStored{}, err
	}
	return f.stored(), nil
}

// leakRowsFull builds the file from the open stores; ok is false when it
// must not be kept (a store that is not a git clone, or a snapshot that
// cannot be read). The snapshot is taken before the rows are read, so a
// change during the build is a change for the next call.
func (a *App) leakRowsFull(ctx context.Context, client bool, expected []store.Source, shared, noMeta map[store.Source]bool, repoKeys bool) (leakRowsFile, leakBuildStats, bool, error) {
	f := leakRowsFile{Format: leakRowsFormat}
	dirs, layered, cacheable := a.leakCloneDirs(ctx)
	var snapOK bool
	if cacheable {
		f.Snap, snapOK = a.snapBuild(ctx, dirs)
	}
	ctx = engine.WithMovedCopies(engine.EnsureReadSnapshot(ctx))
	var reader leakReader = a
	var clones *leakCloneReader
	if !engine.ReadsStage(ctx) {
		clones = newLeakCloneReader(a, f.Snap) // leak_fullread.go (devco:D-1110): each store clone read once
		reader = clones
	}
	rows, read, err := leakRowsRead(ctx, reader, client, expected, shared, noMeta)
	if err != nil {
		return leakRowsFile{}, leakBuildStats{}, false, err
	}
	raw, err := leakTextAllowsRaw(ctx, reader, rows)
	if err != nil {
		return leakRowsFile{}, leakBuildStats{}, false, err
	}
	var stats leakBuildStats
	if clones != nil {
		stats = clones.stats
	}
	if repoKeys {
		keys, kerr := a.List(ctx, store.SourceRepo, schema.TableMetaKeys)
		if kerr != nil {
			return leakRowsFile{}, leakBuildStats{}, false, leakCannotCheckErr("the repo's key rows", kerr)
		}
		f.RepoKeys = leakRepoKeysOf(keys)
	}
	leakcheck.PrepareWindows(rows) // kept with the rows: the next call never normalises their text again
	f.Rows, f.Allows, f.Built, f.Layered = rows, raw, len(rows), layered
	if clones != nil {
		f.LayerRefs, f.LayerRefsKept = clones.layerRefs, true
	}
	for _, r := range read {
		dir, _, folder, isGit := a.storeClone(ctx, r.name)
		if !isGit {
			cacheable = false
			break
		}
		if folder == "" {
			folder = rowfs.FolderRoot
		}
		rec := leakStoreRec{Name: r.name, Dir: dir, Folder: folder, Label: r.label, WithMeta: r.withMeta, Keys: map[string]leakKeyRec{}}
		for id, k := range r.keys {
			rec.Keys[id] = leakKeyRec{Type: k.typ, Internal: k.internal, Sensitive: k.sensitive}
		}
		f.Stores = append(f.Stores, rec)
	}
	return f, stats, cacheable && snapOK, nil
}

// leakCloneDirs is the clone of every attached store (the repo's own
// checkout aside: the config stamp covers its .lore files), whether some
// store is read through an isolated branch layer, and whether every store
// is a git clone (cacheable).
func (a *App) leakCloneDirs(ctx context.Context) (dirs []string, layered, cacheable bool) {
	st, err := a.hookRowsState(ctx) // the setup only: a hook fills no cache for it (devco:D-1131)
	if err != nil {
		return nil, false, false
	}
	for _, name := range st.eng.Stores() {
		if name == store.SourceRepo {
			continue
		}
		b := st.byName[name]
		gb := gitOf(b)
		if gb == nil || !gb.CloneMode() {
			return nil, false, false
		}
		dirs = append(dirs, gb.Dir())
		if lb := layerOf(b); lb != nil {
			if iso, ierr := lb.isolated(ctx); ierr != nil || iso {
				layered = true
			}
		}
	}
	slices.Sort(dirs)
	return slices.Compact(dirs), layered, true
}

// leakTableUse is how the leak index reads a table of a store
// (leakRowsUpdate): what a changed row file of it asks for.
type leakTableUse int

const (
	// leakTableUnread: no full build reads the table (sessions, runs,
	// render histories, roles, ...): a change of it changes nothing kept
	leakTableUnread leakTableUse = iota
	// leakTableText: the table's rows add text to the index and nothing
	// else; a changed one is read alone
	leakTableText
	// leakTableRoster: the roster (actors and their contacts) a client
	// repo's index holds as actor rows; read again from its folder
	leakTableRoster
	// leakTableKeys: metadata keys (what every row indexes), policies
	// (the branch layer mode) and text allows: a full build
	leakTableKeys
	// leakTableSetup: projects, repos and their members (where projects
	// and repos live): a full build
	leakTableSetup
)

// leakTableUses is leakTableUse by table name; a table not in it is
// leakTableUnread. Why (devco:D-1126, hunt H-388): any changed row file of
// a table that was not text built the whole index again, so a sync that
// merged a teammate's session or run rows cost a full build (1.6-5.5 s on
// a laptop); only the tables a full build reads, in the way it reads
// them, decide now. Keep it in step with leakRowsRead,
// leakTextAllowsRaw and leakRosterRows (TestLeakTableUsesMatchFullBuild).
var leakTableUses = func() map[string]leakTableUse {
	out := map[string]leakTableUse{}
	for _, t := range CoreTables() {
		out[t.String()] = leakTableText
	}
	for _, t := range []row.Table{schema.TableMetaKeys, schema.TableSecretAllows, schema.TablePolicies} {
		out[t.String()] = leakTableKeys
	}
	for _, t := range []row.Table{schema.TableActors, schema.TableActorContacts} {
		out[t.String()] = leakTableRoster
	}
	for _, t := range []row.Table{schema.TableProjects, schema.TableRepos, schema.TableProjectMembers} {
		out[t.String()] = leakTableSetup
	}
	return out
}()

// leakRowsUpdate brings f up to date with the changes d names by reading
// the changed row files alone (see the file comment). full is empty when
// it did, else why only a full build can (leakWhy*). client is the call's
// (a linked client repo's index holds the roster).
func (a *App) leakRowsUpdate(ctx context.Context, f *leakRowsFile, d snapDelta, client bool) (read int, full string) {
	moves, layerRefs, why := layerMoves(keptLayers{f.Layered, f.LayerRefsKept, f.LayerRefs}, d.RefsMoved)
	if why != "" {
		return 0, why
	}
	type place struct{ dir, folder string }
	byPlace := map[place][]*leakStoreRec{}
	for i := range f.Stores {
		s := &f.Stores[i]
		byPlace[place{s.Dir, s.Folder}] = append(byPlace[place{s.Dir, s.Folder}], s)
	}
	type have struct{ src, table, id string }
	known := map[have][]int{}
	srcOf := map[string]string{} // note id -> its store, for the allows
	for i, r := range f.Rows {
		k := have{r.Source, r.Table, r.ID}
		known[k] = append(known[k], i)
		srcOf[r.ID] = r.Source
	}
	allowsOf := map[string]bool{} // the stores whose notes a text allow names
	for _, al := range f.Allows {
		allowsOf[srcOf[al.RowID]] = true
	}
	var added []leakcheck.IndexRow
	addedAt := map[have][]int{}
	addNew := func(irs []leakcheck.IndexRow) {
		for _, ir := range irs {
			k := have{ir.Source, ir.Table, ir.ID}
			if slices.ContainsFunc(known[k], func(i int) bool { return sameIndexText(f.Rows[i], ir) }) ||
				slices.ContainsFunc(addedAt[k], func(i int) bool { return sameIndexText(added[i], ir) }) {
				continue
			}
			addedAt[k] = append(addedAt[k], len(added))
			added = append(added, ir)
		}
	}
	type rosterAt struct {
		place
		dataDir string // the folder's data dir in the clone
	}
	rosters := map[rosterAt]bool{}
	// one changed path of the clone at dir; doc reads its text (ok false:
	// gone, its rows stay until the next full build)
	change := func(dir, p string, doc func() ([]byte, bool, error)) string {
		folder, rel, isRow := rowfs.LayoutStore.SplitRowPath(p)
		if !isRow {
			// devco:D-1154 (bug hunt H-416): only a file a full build reads
			// builds the index again (storefileuse.go)
			switch use, f := storeFileUseOf(p); use {
			case storeFileInert:
				return ""
			case storeFileFolder:
				if len(byPlace[place{dir, f}]) == 0 {
					return "" // a folder no indexed store reads: the scope says which do
				}
				return leakWhyFolderFile
			}
			return leakWhyStoreFile // what attaches or how may have changed
		}
		recs := byPlace[place{dir, folder}]
		if len(recs) == 0 {
			return "" // a folder no indexed store reads
		}
		table, _, _ := rowfs.ParseRowPath(rel)
		switch leakTableUses[table.String()] {
		case leakTableUnread:
			return ""
		case leakTableKeys:
			return leakWhyKeys
		case leakTableSetup:
			return leakWhySetup
		case leakTableRoster:
			for _, rec := range recs {
				if allowsOf[string(rec.Name)] {
					return leakWhyNames // an allow names its author by the roster
				}
			}
			if client {
				rosters[rosterAt{place{dir, folder}, path.Dir(path.Dir(p))}] = true
			}
			return "" // elsewhere the roster is no internal text (leakRowsRead)
		}
		b, ok, err := doc()
		if err != nil {
			return leakWhyStores
		}
		if !ok {
			return "" // removed: its rows stay until the next full build (see the file comment)
		}
		read++
		_, r, err := rowfs.DecodeRowFileRow(rel, b)
		if err != nil {
			return leakWhyStores // a row file lore cannot read: the full build says why
		}
		for _, rec := range recs {
			addNew(leakIndexRows([]row.Row{r}, table, rec.Name, rec.Label, rec.keys(), rec.WithMeta))
		}
		return ""
	}
	for _, dir := range slices.Sorted(maps.Keys(d.Paths)) {
		for _, p := range d.Paths[dir] {
			onDisk := func() ([]byte, bool, error) {
				b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
				if os.IsNotExist(err) {
					return nil, false, nil
				}
				return b, err == nil, err
			}
			if why := change(dir, p, onDisk); why != "" {
				return 0, why
			}
		}
	}
	for _, m := range moves {
		paths, docs, ok := leakLayerFiles(ctx, m)
		if !ok {
			return 0, leakWhyLayerMoved
		}
		for _, p := range paths {
			if _, rel, isRow := rowfs.LayoutStore.SplitRowPath(p); isRow {
				if t, _, _ := rowfs.ParseRowPath(rel); leakTableUses[t.String()] == leakTableRoster {
					return 0, leakWhyLayerMoved // the roster is read again from the work tree, not a layer
				}
			}
			atTip := func() ([]byte, bool, error) { b, ok := docs[p]; return b, ok, nil }
			if why := change(m.dir, p, atTip); why != "" {
				return 0, why
			}
		}
	}
	for _, at := range slices.SortedFunc(maps.Keys(rosters), func(x, y rosterAt) int { return strings.Compare(x.dir+"\x00"+x.dataDir, y.dir+"\x00"+y.dataDir) }) {
		actors, contacts, n, ok := leakRosterFromDisk(at.dir, at.dataDir)
		if !ok {
			return 0, leakWhyStores
		}
		read += n
		for _, rec := range byPlace[at.place] {
			addNew(leakRosterIndex(actors, contacts, rec.Name, rec.Label))
		}
	}
	if len(f.Rows)+len(added) > leakGrowthMax*max(f.Built, 1)+1000 {
		return 0, leakWhyStores // many edited notes: a full build drops their earlier versions
	}
	leakcheck.PrepareWindows(added)
	f.Rows = append(f.Rows, added...)
	f.Snap = d.Now
	f.LayerRefs = layerRefs
	return read, ""
}

// keys is the store's metadata keys as leakIndexRows takes them.
func (rec leakStoreRec) keys() map[string]leakKey {
	keys := make(map[string]leakKey, len(rec.Keys))
	for id, k := range rec.Keys {
		keys[id] = leakKey{typ: k.Type, internal: k.Internal, sensitive: k.Sensitive}
	}
	return keys
}

// leakRosterFromDisk reads every actor and actor contact row file of the
// folder whose data dir (clone-relative) is dataDir, from the clone's work
// tree (HEAD and what git status lists, as a full build reads them). n is
// how many files it read; ok is false when one cannot be read.
func leakRosterFromDisk(dir, dataDir string) (actors, contacts []row.Row, n int, ok bool) {
	for _, t := range []row.Table{schema.TableActors, schema.TableActorContacts} {
		tdir := filepath.Join(dir, filepath.FromSlash(dataDir), t.String())
		ents, err := os.ReadDir(tdir)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, nil, 0, false
		}
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), rowfs.RowFileExt) {
				continue
			}
			b, err := os.ReadFile(filepath.Join(tdir, e.Name()))
			if err != nil {
				return nil, nil, 0, false
			}
			n++
			if len(b) > rowfs.MaxFileSize {
				continue // as a full build: a file past the limit is not a row
			}
			_, r, err := rowfs.DecodeRowFileRow(t.String()+"/"+e.Name(), b)
			if err != nil {
				continue // as a full build: one lore cannot read is doctor's
			}
			if t == schema.TableActors {
				actors = append(actors, r)
			} else {
				contacts = append(contacts, r)
			}
		}
	}
	return actors, contacts, n, true
}

// sameIndexText reports whether two index rows of one note hold the same
// text and tokens (an unchanged note whose file was only touched).
func sameIndexText(a, b leakcheck.IndexRow) bool {
	return slices.Equal(a.Texts, b.Texts) && slices.Equal(a.Tokens, b.Tokens) && slices.Equal(a.KeyNames, b.KeyNames) && slices.Equal(a.Emails, b.Emails)
}

// leakRepoKeysOf is the live key rows of the repo as the cache keeps them.
func leakRepoKeysOf(keys []row.Row) []leakRepoKey {
	var out []leakRepoKey
	for _, k := range keys {
		if !k.Deleted {
			out = append(out, leakRepoKey{ID: k.ID.String(), Name: fieldText(k, leakKeyName), Scope: fieldText(k, leakKeyScope)})
		}
	}
	return out
}

// fileStamp is a file's size and modification time ("-" when it is gone),
// so a file edited twice without a commit between still changes the key.
func fileStamp(path string) string {
	fi, err := os.Lstat(path)
	if err != nil {
		return "-"
	}
	return strconv.FormatInt(fi.Size(), 10) + "@" + strconv.FormatInt(fi.ModTime().UnixNano(), 10)
}

// hashHex is the hex sha256 of s.
func hashHex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// readLeakRowsFile reads the file kept at path for scope; ok is false for
// a missing, unreadable, older or other-scope file.
func readLeakRowsFile(path, scope string) (leakRowsFile, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return leakRowsFile{}, false
	}
	var f leakRowsFile
	if err := gob.NewDecoder(bytes.NewReader(b)).Decode(&f); err != nil || f.Format != leakRowsFormat || f.Scope != scope {
		return leakRowsFile{}, false
	}
	return f, true
}

// writeLeakRowsFile keeps f at path. Best effort: a cache that cannot be
// written only makes the next call build the rows again.
func writeLeakRowsFile(path string, f leakRowsFile) {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(f); err != nil {
		return
	}
	if writeFileAtomic(path, buf.Bytes(), 0o600) == nil { // best effort, see above
		pruneLeakRowsFiles(filepath.Dir(path), leakRowsKeep)
	}
}

// pruneLeakRowsFiles removes the least recently written files of dir past
// keep (a scope no repo checks any more). Best effort.
func pruneLeakRowsFiles(dir string, keep int) {
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) <= keep {
		return
	}
	type aged struct {
		path string
		at   int64
	}
	var files []aged
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if strings.HasPrefix(e.Name(), ".") {
			if time.Since(fi.ModTime()) > time.Hour {
				_ = os.Remove(filepath.Join(dir, e.Name())) // a temporary file a stopped lore left
			}
			continue // another lore may be writing it now
		}
		files = append(files, aged{filepath.Join(dir, e.Name()), fi.ModTime().UnixNano()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].at > files[j].at })
	for _, f := range files[min(keep, len(files)):] {
		_ = os.Remove(f.path) // best effort: a file another lore holds open goes next time
	}
}

// repoDataStamp names every file of the repo's own .lore/data by path,
// size and modification time: a store's listing hides a row the repo holds
// a newer copy of (engine staleCopyOf), so a change there changes the key.
func repoDataStamp(top string) string {
	if top == "" {
		return ""
	}
	var lines []string
	root := filepath.Join(top, ".lore", "data")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error { // best effort: a missing folder stamps empty
		if err != nil || d.IsDir() {
			return nil
		}
		lines = append(lines, p+" "+fileStamp(p))
		return nil
	})
	sort.Strings(lines)
	return hashHex(strings.Join(lines, "\n"))
}
