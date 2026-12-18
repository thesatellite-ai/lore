package wire

// leak_fullread.go — a full build of the leak index reads each store clone
// once (devco:D-1110, hunt H-374).
//
// Why: leak_rowcache.go keeps the index between commands, but a full build
// (the first check after an upgrade or a cache format change, and every
// change of keys, allows, policies, the roster, a folder or store file, a
// moved layer or the config) listed every core table of every indexed
// folder through the engine: ~40 tables x 22 folders, each its own store
// read with its own listing and blob read. That was ~1,400 git processes
// for one check where git's in-process reader falls back to git itself,
// and 66 s on a laptop on a store of ~10,000 notes, more than the whole
// check took before the index was kept.
//
// Now the build reads through leakCloneReader:
//
//	indexed stores ─▶ grouped by store clone
//	each clone     ─▶ ONE listing of its tree at the snapshot's HEAD
//	                  (gitbackend.TreeFiles) and its folders' row files in
//	                  a few bulk reads (FilesAt); a row file the work tree
//	                  changes (git status) is read from disk as well
//	each store     ─▶ its folder's rows (FolderRel), with the branch layer
//	                  this command reads laid over them, as Read does
//	List           ─▶ served from those rows; a store that is not a git
//	                  clone is listed through the engine as before
//
// What it reads is what the clone holds: no roster replay and no history.
// A change lore holds back (the store's authority) is indexed as the clone
// holds it, which is the text everyone with the clone sees. A read over an
// open stage (engine.ReadsStage) still lists through the engine.

import (
	"bytes"
	"context"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/direction"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
)

// leakPreloader is a leakReader that reads the indexed stores in bulk
// before leakRowsRead lists them one table at a time.
type leakPreloader interface {
	preload(ctx context.Context, names []store.Source) error
}

// leakCloneReader is the leakReader of a full build (see the file
// comment): the indexed stores that are git clones are read once per
// clone, every other list goes to the App.
type leakCloneReader struct {
	a *App
	// heads are the store clones as the build's snapshot saw them, by
	// clone folder (the HEAD to read and the paths git status listed).
	heads map[string]cloneSnap
	// rows are the preloaded stores' rows, by store and table.
	rows map[store.Source]map[row.Table][]row.Row
	// stats counts what the build read (leakTrace).
	stats leakBuildStats
	// layerRefs are the layer refs the read went through, by clone folder,
	// with the commit each named (layerReadRefs, devco:D-1126)
	layerRefs map[string]map[string]string
}

var (
	_ leakReader    = (*leakCloneReader)(nil)
	_ leakPreloader = (*leakCloneReader)(nil)
)

// newLeakCloneReader reads for a full build whose snapshot is snap (the
// zero snapshot when none was taken: each clone's HEAD is read from its
// ref files then, and no work-tree change is read).
func newLeakCloneReader(a *App, snap storeSnap) *leakCloneReader {
	heads := make(map[string]cloneSnap, len(snap.Clones))
	for _, c := range snap.Clones {
		heads[c.Dir] = c
	}
	return &leakCloneReader{a: a, heads: heads, rows: map[store.Source]map[row.Table][]row.Row{}, layerRefs: map[string]map[string]string{}}
}

// StoreIdentities implements leakReader.
func (r *leakCloneReader) StoreIdentities(ctx context.Context) ([]StoreIdentity, error) {
	return r.a.StoreIdentities(ctx)
}

// StoreClass implements leakReader.
func (r *leakCloneReader) StoreClass(ctx context.Context, name store.Source) (direction.Class, error) {
	return r.a.StoreClass(ctx, name)
}

// List implements leakReader: a preloaded store's rows of table, else the
// App's list.
func (r *leakCloneReader) List(ctx context.Context, source store.Source, table row.Table) ([]row.Row, error) {
	if m, ok := r.rows[source]; ok {
		return m[table], nil
	}
	r.stats.listed++
	return r.a.List(ctx, source, table)
}

// leakCloneMember is one indexed store of a clone.
type leakCloneMember struct {
	name store.Source
	gb   *gitbackend.Backend
	lb   *layerBackend
}

// preload implements leakPreloader: every store of names that is a git
// store clone, read once per clone. A store it cannot place (not a
// clone, no HEAD yet) is left to List; a clone that cannot be read
// refuses, as the engine's read would.
func (r *leakCloneReader) preload(ctx context.Context, names []store.Source) error {
	st, err := r.a.hookRowsState(ctx) // the clones are read here, not through a cache
	if err != nil {
		return nil // List reads through the App, which says why
	}
	byDir := map[string][]leakCloneMember{}
	var dirs []string
	for _, n := range names {
		b := st.byName[n]
		gb := gitOf(b)
		if gb == nil || !gb.CloneMode() {
			continue
		}
		dir := gb.Dir()
		if _, seen := byDir[dir]; !seen {
			dirs = append(dirs, dir)
		}
		byDir[dir] = append(byDir[dir], leakCloneMember{name: n, gb: gb, lb: layerOf(b)})
	}
	// every clone is read and decoded at once (each has its own git and
	// its own files), then the layers are laid over each in turn
	// (devco:D-1142, bug hunt H-405: a client repo of two team stores read
	// them one after the other)
	fetched := make([]leakCloneFetch, len(dirs))
	var wg sync.WaitGroup
	for i, dir := range dirs {
		wg.Go(func() { fetched[i] = r.fetchClone(ctx, dir, byDir[dir]) })
	}
	wg.Wait()
	for i, dir := range dirs {
		if err := r.finishClone(ctx, dir, byDir[dir], fetched[i]); err != nil {
			return err
		}
	}
	return nil
}

// leakReadChunk is how many row files of a clone one read asks git for
// while the files of the read before are decoded (fetchClone). A var: a
// test reads a few files per chunk.
var leakReadChunk = 1024

// leakCloneFetch is one clone's row files as fetchClone read and decoded
// them: read[i] the rows of member i, files how many row files it
// decoded, skip that the clone is left to List, err why it cannot be read.
type leakCloneFetch struct {
	read  [][]leakReadRow
	files int
	skip  bool
	err   error
}

// fetchClone reads the row files of every member's folder from the clone
// at dir and decodes them: the tree at HEAD once, then the files git
// status lists. It touches nothing of r but r.heads, so clones are
// fetched at once.
func (r *leakCloneReader) fetchClone(ctx context.Context, dir string, ms []leakCloneMember) leakCloneFetch {
	c, ok := r.heads[dir]
	if !ok {
		head, found := gitbackend.RefFromFiles(dir, "HEAD")
		if !found {
			return leakCloneFetch{skip: true} // left to List (an unborn clone, or refs git alone can read)
		}
		c = cloneSnap{Dir: dir, Head: head}
	}
	if c.Head == "" {
		return leakCloneFetch{skip: true} // no commit yet: List reads the empty store
	}
	failed := func(err error) leakCloneFetch {
		return leakCloneFetch{err: leakCannotCheckErr("store "+string(ms[0].name), err)}
	}
	paths, err := ms[0].gb.TreeFiles(ctx, c.Head)
	if err != nil {
		return failed(err)
	}
	owners := leakOwnersOf(ms)
	// the files to decode: every row file at HEAD, and a row file the work
	// tree changes (a hand edit not committed yet), read from disk: its
	// text is in the clone as much as the committed one
	type job struct {
		p   string
		doc []byte
		own []int // the members holding p (owners is not safe for the workers)
		ok  bool  // read: the commit holds the file
	}
	var jobs []job
	for _, p := range paths {
		if own := owners(p); len(own) > 0 {
			jobs = append(jobs, job{p: p, own: own})
		}
	}
	committed := len(jobs)
	decodedRows := make([]leakReadRow, committed, committed+len(c.Dirty))
	usable := make([]bool, committed, committed+len(c.Dirty))
	// decoding is most of a full build: spread over the cores, each file
	// decoded once whatever number of folders hold it
	decode := func(j int) {
		jb := jobs[j]
		if !jb.ok || len(jb.doc) > rowfs.MaxFileSize {
			return // as Read: a file past the limit is not a row
		}
		rel, ok := ms[jb.own[0]].gb.FolderRel(jb.p)
		if !ok {
			return
		}
		sr, rr, derr := rowfs.DecodeRowFileRow(rel, jb.doc)
		if derr != nil {
			return // one lore cannot read is reported by doctor, as Read skips it
		}
		decodedRows[j], usable[j] = leakReadRow{sr: sr, r: rr}, true
	}
	// the files are asked of git a chunk at a time, and each chunk is
	// decoded while git reads the next (devco:D-1142: reading every blob,
	// then decoding every one, added the two)
	files := 0
	var wg sync.WaitGroup
	for start := 0; start < committed; start += leakReadChunk {
		end := min(start+leakReadChunk, committed)
		names := make([]string, 0, end-start)
		for _, jb := range jobs[start:end] {
			names = append(names, jb.p)
		}
		docs, err := ms[0].gb.FilesAt(ctx, c.Head, names)
		if err != nil {
			wg.Wait()
			return failed(err)
		}
		for j := start; j < end; j++ {
			jobs[j].doc, jobs[j].ok = docs[jobs[j].p]
			if jobs[j].ok {
				files++
			}
		}
		wg.Go(func() { parallelEach(end-start, func(k int) { decode(start + k) }) })
	}
	wg.Wait()
	atHead := make(map[string][]byte, committed)
	for _, jb := range jobs {
		if jb.ok {
			atHead[jb.p] = jb.doc
		}
	}
	for _, p := range c.Dirty {
		own := owners(p)
		if len(own) == 0 {
			continue
		}
		doc, rerr := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if rerr != nil || bytes.Equal(doc, atHead[p]) {
			continue // removed, a folder, or the committed text again
		}
		jobs = append(jobs, job{p: p, doc: doc, own: own, ok: true})
		decodedRows, usable = append(decodedRows, leakReadRow{}), append(usable, false)
		files++
	}
	parallelEach(len(jobs)-committed, func(k int) { decode(committed + k) })
	read := make([][]leakReadRow, len(ms))
	for j, jb := range jobs {
		if !usable[j] {
			continue
		}
		for _, i := range jb.own {
			read[i] = append(read[i], decodedRows[j])
		}
	}
	return leakCloneFetch{read: read, files: files}
}

// finishClone lays each member's branch layer over its rows as fetchClone
// read them and keeps them in r (one clone at a time).
func (r *leakCloneReader) finishClone(ctx context.Context, dir string, ms []leakCloneMember, f leakCloneFetch) error {
	if f.err != nil {
		return f.err
	}
	if f.skip {
		return nil
	}
	r.stats.clones++
	r.stats.files += f.files
	for i, m := range ms {
		rows, err := leakLayerOverlay(ctx, m.lb, f.read[i])
		if err != nil {
			return leakCannotCheckErr("store "+string(m.name), err)
		}
		if m.lb != nil {
			if refs := m.lb.readRefs(); len(refs) > 0 {
				if r.layerRefs[dir] == nil {
					r.layerRefs[dir] = map[string]string{}
				}
				maps.Copy(r.layerRefs[dir], refs)
			}
		}
		tables := map[row.Table][]row.Row{}
		for _, dr := range rows {
			tables[dr.sr.Table] = append(tables[dr.sr.Table], dr.r)
		}
		r.rows[m.name] = tables
	}
	return nil
}

// leakReadRow is one row file as read: the store row (its key) and its
// decoded row.
type leakReadRow struct {
	sr store.Row
	r  row.Row
}

// leakOwnersOf returns which members' folders hold the row file at a
// clone path. Each member is asked once per table folder ("client04/
// memories"), then only the members that took it are asked for its files:
// asking every member for every file of a store of 22 folders was a
// quarter of a full build.
func leakOwnersOf(ms []leakCloneMember) func(p string) []int {
	byDir := map[string][]int{}
	return func(p string) []int {
		dir := path.Dir(p)
		cands, seen := byDir[dir]
		if !seen {
			for i := range ms {
				cands = append(cands, i)
			}
		}
		var out []int
		for _, i := range cands {
			if _, ok := ms[i].gb.FolderRel(p); ok {
				out = append(out, i)
			}
		}
		if !seen && len(out) > 0 {
			byDir[dir] = out // a file name that is no row leaves the folder unknown
		}
		return out
	}
}

// leakLayerOverlay lays the branch layer this command reads (when lb is
// isolated) over a store's rows, as layerBackend.Read does: a row the
// layer holds replaces the store's, and the layer's own rows are added.
func leakLayerOverlay(ctx context.Context, lb *layerBackend, rows []leakReadRow) ([]leakReadRow, error) {
	if lb == nil {
		return rows, nil
	}
	iso, err := lb.isolated(ctx)
	if err != nil || !iso {
		return rows, err
	}
	_, layer, err := lb.layerRows(ctx)
	if err != nil {
		return nil, err
	}
	decoded := func(sr store.Row) (leakReadRow, bool) {
		r, derr := sr.Decode()
		return leakReadRow{sr: sr, r: r}, derr == nil
	}
	out := make([]leakReadRow, 0, len(rows)+len(layer))
	seen := make(map[store.Key]bool, len(rows))
	for _, dr := range rows {
		seen[dr.sr.Key()] = true
		if lr, ok := layer[dr.sr.Key()]; ok {
			if d, ok := decoded(lr); ok {
				out = append(out, d)
			}
			continue
		}
		out = append(out, dr)
	}
	var extra []store.Row
	for k, lr := range layer {
		if !seen[k] {
			extra = append(extra, lr)
		}
	}
	slices.SortFunc(extra, func(x, y store.Row) int { return compareKeys(x.Key(), y.Key()) })
	for _, lr := range extra {
		if d, ok := decoded(lr); ok {
			out = append(out, d)
		}
	}
	return out, nil
}

// compareKeys orders store keys by table, then id.
func compareKeys(x, y store.Key) int {
	if x.Table != y.Table {
		if x.Table < y.Table {
			return -1
		}
		return 1
	}
	xs, ys := x.ID.String(), y.ID.String()
	switch {
	case xs < ys:
		return -1
	case xs > ys:
		return 1
	}
	return 0
}
