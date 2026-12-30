package git

// authoritymergeread.go — what the replay reads from git to judge a
// store's merges, read for many merges at once. judgeMerge asked git for
// each merge's bases (one or more processes) and, for the files the bases
// did not have, for their trees (one or more again). A store that syncs a
// lot has a merge every few dozen commits, so a full replay of two stores
// with 469 merges between them started several hundred processes: 14 s on
// a laptop, 4 s without them.
//
//	merges of a chunk
//	  ├ fewer than mergeGraphMin ─▶ git merge-base per merge, versions at
//	  │                             a base read as "<base>:<path>"
//	  └ more ─▶ the commit graph, listed once per replay (commitGraph),
//	            and the blob ids at the bases from one diff-tree (baseIDs)
//	row versions ─▶ one read for all merges up to mergeReadNames names
//	                (mergeReads); a version that turns out to be needed
//	                beside them is read on its own
//
// What is read ahead never changes a verdict: judgeMerge names what it
// needs with the roster as it is at that merge, and takes it from here
// when it is here.

import (
	"context"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/model/errs"
)

// mergeGraphMin is how many merges of one chunk make listing the whole
// commit graph cheaper than asking git about each.
const mergeGraphMin = 8

// mergeReadNames is about how many row versions are read ahead for the
// merges at once: a few MB, whatever the history's length.
const mergeReadNames = 4096

// commitGraph is the parents of every commit up to one tip.
type commitGraph struct {
	node    map[string]int32 // commit ─▶ its number
	ids     []string         // by number
	parents [][]int32        // by number
	order   []int32          // by number: its place in a listing with every commit before its parents
}

// numberOf is the number of commit id, given to it when it is new.
func (g *commitGraph) numberOf(id string) int32 {
	if n, ok := g.node[id]; ok {
		return n
	}
	n := int32(len(g.ids))
	id = strings.Clone(id)
	g.node[id] = n
	g.ids = append(g.ids, id)
	g.parents = append(g.parents, nil)
	g.order = append(g.order, 0)
	return n
}

// readGraph lists the commits up to tip.
func (b *Backend) readGraph(ctx context.Context, tip string) (*commitGraph, error) {
	g := &commitGraph{node: map[string]int32{}}
	place := int32(0)
	err := b.git.stream(ctx, call{dir: b.work, args: []string{"rev-list", "--topo-order", "--parents", tip, "--"}}, '\n', func(rec []byte) error {
		f := strings.Fields(string(rec))
		if len(f) == 0 {
			return nil
		}
		n := g.numberOf(f[0])
		g.order[n] = place
		place++
		ps := make([]int32, 0, len(f)-1)
		for _, p := range f[1:] {
			ps = append(ps, g.numberOf(p))
		}
		g.parents[n] = ps
		return nil
	})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: read how the store's commits follow each other", err)
	}
	return g, nil
}

// The lines a commit is on while bases looks for where two of them parted.
const (
	onFirst  = 1 << iota // reached from the first commit
	onSecond             // reached from the second
	belowOne             // built on by a base already found
	onBoth   = onFirst | onSecond
)

// bases is `git merge-base --all x y`, in no certain order; ok is false
// when the graph does not hold both commits. Every commit is looked at
// after all commits built on it (order), so one reached from both lines
// and not below a base already found is a base.
func (g *commitGraph) bases(x, y string) (found []string, ok bool) {
	nx, okx := g.node[x]
	ny, oky := g.node[y]
	if !okx || !oky {
		return nil, false
	}
	marks := map[int32]uint8{}
	var queue []int32 // the next to look at last
	open := 0         // how many of queue are not belowOne
	reach := func(n int32, mark uint8) {
		was, seen := marks[n]
		marks[n] = was | mark
		if !seen {
			at, _ := slices.BinarySearchFunc(queue, g.order[n], func(q, o int32) int { return int(o - g.order[q]) })
			queue = slices.Insert(queue, at, n)
			if mark&belowOne == 0 {
				open++
			}
			return
		}
		if was&belowOne == 0 && mark&belowOne != 0 {
			open--
		}
	}
	reach(nx, onFirst)
	reach(ny, onSecond)
	for open > 0 {
		n := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		mark := marks[n]
		if mark&belowOne == 0 {
			open--
			if mark&onBoth == onBoth {
				found = append(found, g.ids[n])
				mark |= belowOne
			}
		}
		for _, p := range g.parents[n] {
			reach(p, mark)
		}
	}
	return found, true
}

// mergeReads is what was read ahead for a chunk's merges.
type mergeReads struct {
	b       *Backend
	commits []replayCommit
	files   map[string][]mergeFile // mergeFiles
	past    int                    // the first commit nothing is read for yet
	bases   map[string][]string    // by merge, of the merges read for
	asked   map[string]bool        // the names read
	ids     map[string]string      // the "<base>:<path>" names among them whose blob id is known (baseIDs)
	raws    map[string][]byte      // those there are
	ahead   bool                   // bases and ids hold the whole chunk's (readBases)
}

// readMerges prepares the reads for the merges among commits, whose files
// are read.merges.
func (b *Backend) readMerges(ctx context.Context, a *authority, commits []replayCommit, read *chunkReads) (*mergeReads, error) {
	files := read.merges
	if read.bases != nil {
		return &mergeReads{b: b, commits: commits, files: files, bases: read.bases, ids: read.baseIDs, ahead: true}, nil
	}
	if a.graph == nil && a.goal != "" && len(files) >= mergeGraphMin {
		g, err := b.readGraph(ctx, a.goal)
		if err != nil {
			return nil, err
		}
		a.graph = g
	}
	return &mergeReads{b: b, commits: commits, files: files}, nil
}

// reach makes sure the merge at commits[ci] is read for: when it is past
// what was, the reads go on from there.
func (r *mergeReads) reach(ctx context.Context, a *authority, docOf func(string) (rosterDoc, bool), ci int) error {
	if ci < r.past {
		return nil
	}
	r.asked, r.raws = map[string]bool{}, nil
	if !r.ahead {
		r.bases, r.ids = map[string][]string{}, nil
	}
	var names []string
	var merges []mergeAt
	for r.past = ci; r.past < len(r.commits) && len(names) < mergeReadNames; r.past++ {
		c := r.commits[r.past]
		files := r.files[c.id]
		if len(files) == 0 {
			continue
		}
		look := a.state.mergeLook(files, a.state.authorActor(c, docOf))
		if len(look) == 0 {
			continue
		}
		bases, err := r.basesOf(ctx, a, c)
		if err != nil {
			return err
		}
		for _, base := range bases {
			merges = append(merges, mergeAt{id: c.id, base: base, look: look})
		}
		for _, n := range mergeNames(a, look, bases) {
			if !r.asked[n] {
				r.asked[n] = true
				names = append(names, n)
			}
		}
	}
	if r.ahead {
		names = r.byID(names)
	} else if a.graph != nil {
		var err error
		if r.ids, err = r.b.baseIDs(ctx, merges); err != nil {
			return err
		}
		names = r.byID(names)
	}
	raws, err := r.b.replayBlobs(ctx, names)
	if err != nil {
		return err
	}
	r.raws = raws
	return nil
}

// byID is names with each one whose blob id is known as that id, each
// once; one whose file is not at its base is left out.
func (r *mergeReads) byID(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if id, ok := r.ids[n]; ok {
			n = id
		}
		if n != "" {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// mergeAt is a merge commit against one of its bases: look are the files
// whose version at base is asked.
type mergeAt struct {
	id, base string
	look     []mergeFile
}

// baseIDs is the blob id of each asked file at each merge's base, by
// "<base>:<path>" ("" = the base does not have it).
func (b *Backend) baseIDs(ctx context.Context, merges []mergeAt) (map[string]string, error) {
	ids := map[string]string{}
	pairs := make([][2]string, 0, len(merges))
	for _, m := range merges {
		pairs = append(pairs, [2]string{m.id, m.base})
		for _, f := range m.look {
			id := f.blob // the same at the base, unless the two differ below
			if zeroBlob(id) {
				id = ""
			}
			ids[m.base+":"+f.path] = id
		}
	}
	if len(pairs) == 0 {
		return ids, nil
	}
	err := b.diffPairs(ctx, pairs, func(n int, p, atBase, _ string) {
		name := merges[n].base + ":" + p
		if _, ok := ids[name]; !ok {
			return
		}
		if zeroBlob(atBase) {
			atBase = ""
		}
		ids[name] = strings.Clone(atBase)
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// basesOf is mergeBases of c, asked for once.
func (r *mergeReads) basesOf(ctx context.Context, a *authority, c replayCommit) ([]string, error) {
	if bases, ok := r.bases[c.id]; ok {
		return bases, nil
	}
	bases, err := r.b.mergeBases(ctx, a.graph, c)
	if err != nil {
		return nil, err
	}
	r.bases[c.id] = bases
	return bases, nil
}

// blobs is replayBlobs of names, from what was read ahead where it is.
func (r *mergeReads) blobs(ctx context.Context, names []string) (map[string][]byte, error) {
	var more []string
	for _, n := range names {
		if !r.asked[n] {
			more = append(more, n)
		}
	}
	out, err := r.b.replayBlobs(ctx, more)
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		at := n
		if id, ok := r.ids[n]; ok {
			at = id
		}
		if raw, ok := r.raws[at]; ok {
			out[n] = raw
		}
	}
	return out, nil
}
