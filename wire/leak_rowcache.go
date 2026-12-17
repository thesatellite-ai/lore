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
	"os"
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

// leakIncrementalTables are the tables whose changed rows are read alone:
// their rows add text to the index and nothing else. A change in any other
// table (metadata keys, allows, policies, the roster) builds everything.
var leakIncrementalTables = func() map[string]bool {
	out := map[string]bool{}
	for _, t := range CoreTables() {
		switch t {
		case schema.TableMetaKeys, schema.TableSecretAllows, schema.TablePolicies:
			continue
		}
		out[t.String()] = true
	}
	return out
}()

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
		why = leakWhyConfig
		if d, ok := a.snapCompare(ctx, f.Snap); ok {
			if d.Same {
				trace("leak index: kept, 0 row files read")
				return f.stored(), nil
			}
			n, ok := a.leakRowsUpdate(&f, d)
			if ok {
				writeLeakRowsFile(path, f)
				trace("leak index: updated, " + strconv.Itoa(n) + " changed row files read")
				return f.stored(), nil
			}
			why = leakWhyStores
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
const (
	leakWhyNoFile = "no kept index"
	leakWhyConfig = "lore's setup changed"
	leakWhyStores = "a store change only a full build reads"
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
	st, err := a.state(ctx)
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

// leakRowsUpdate brings f up to date with the changes d names by reading
// the changed row files alone; false when only a full build can (see the
// file comment).
func (a *App) leakRowsUpdate(f *leakRowsFile, d snapDelta) (read int, ok bool) {
	if f.Layered && len(d.RefsMoved) > 0 {
		return 0, false
	}
	type place struct{ dir, folder string }
	byPlace := map[place][]*leakStoreRec{}
	for i := range f.Stores {
		s := &f.Stores[i]
		byPlace[place{s.Dir, s.Folder}] = append(byPlace[place{s.Dir, s.Folder}], s)
	}
	type have struct{ src, table, id string }
	known := map[have][]int{}
	for i, r := range f.Rows {
		k := have{r.Source, r.Table, r.ID}
		known[k] = append(known[k], i)
	}
	var added []leakcheck.IndexRow
	for dir, paths := range d.Paths {
		for _, p := range paths {
			folder, rel, ok := rowfs.LayoutStore.SplitRowPath(p)
			if !ok {
				return 0, false // a folder, store or setup file: what attaches or how may have changed
			}
			recs := byPlace[place{dir, folder}]
			if len(recs) == 0 {
				continue // a folder no indexed store reads
			}
			table, _, _ := rowfs.ParseRowPath(rel)
			if !leakIncrementalTables[table.String()] {
				return 0, false
			}
			doc, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
			if err != nil {
				if os.IsNotExist(err) {
					continue // removed: its rows stay until the next full build (see the file comment)
				}
				return 0, false
			}
			read++
			_, r, err := rowfs.DecodeRowFileRow(rel, doc)
			if err != nil {
				return 0, false // a row file lore cannot read: the full build says why
			}
			for _, rec := range recs {
				keys := make(map[string]leakKey, len(rec.Keys))
				for id, k := range rec.Keys {
					keys[id] = leakKey{typ: k.Type, internal: k.Internal, sensitive: k.Sensitive}
				}
				for _, ir := range leakIndexRows([]row.Row{r}, table, rec.Name, rec.Label, keys, rec.WithMeta) {
					if !slices.ContainsFunc(known[have{ir.Source, ir.Table, ir.ID}], func(i int) bool { return sameIndexText(f.Rows[i], ir) }) {
						added = append(added, ir)
					}
				}
			}
		}
	}
	if len(f.Rows)+len(added) > leakGrowthMax*max(f.Built, 1)+1000 {
		return 0, false // many edited notes: a full build drops their earlier versions
	}
	leakcheck.PrepareWindows(added)
	f.Rows = append(f.Rows, added...)
	f.Snap = d.Now
	return read, true
}

// sameIndexText reports whether two index rows of one note hold the same
// text and tokens (an unchanged note whose file was only touched).
func sameIndexText(a, b leakcheck.IndexRow) bool {
	return slices.Equal(a.Texts, b.Texts) && slices.Equal(a.Tokens, b.Tokens) && slices.Equal(a.KeyNames, b.KeyNames)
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

// executableStamp names the running binary by size and modification time:
// a rebuilt development binary (whose version stays "dev") never reads
// rows an older build cached.
func executableStamp() string {
	exe, err := os.Executable()
	if err != nil {
		return "?"
	}
	return fileStamp(exe)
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
