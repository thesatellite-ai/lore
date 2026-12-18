package wire

// leak_layerrefs.go — the branch layers a kept leak index read, followed
// without a full build (devco:D-1126, hunt H-388).
//
// Why: on a code branch that reads a branch layer, every move of any
// layer ref of the store clone (a teammate's layer fetched by a sync, a
// `git pack-refs`) built the whole leak index again, 1.6-5.5 s on a laptop
// for an index that had not changed. The kept file now names the layer
// refs the read went through and the commit each named: a move of another
// layer keeps the index, and a move of a layer the read went through reads
// the row files that changed between its old and new tip.

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	git "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/branchlayer"
)

// layerReadRefs are the refs layers resolve from: each layer's own ref
// and its fetched copy, with the commit each names ("" for none). A layer
// reads its own ref when it has one, else the fetched copy (LayerOpen).
func layerReadRefs(lys ...git.Layer) map[string]string {
	out := map[string]string{}
	for _, ly := range lys {
		own := ly.Key.Ref()
		local := ""
		if ly.Local {
			local = ly.Tip
		}
		out[own] = local
		out[layerTrackingRef(own)] = ly.Remote
	}
	return out
}

// layerTrackingRef is the fetched copy of the layer ref own (git
// trackingOf, for a layer that is not in the trash).
func layerTrackingRef(own string) string {
	return git.LayerTrackingPrefix + strings.TrimPrefix(own, branchlayer.RefPrefix)
}

// readRefs is a copy of the refs the last layerRows resolved (nil before
// one ran).
func (l *layerBackend) readRefs() map[string]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return maps.Clone(l.refs)
}

// layerTip is the commit a layer is read at, from its refs: its own
// ref's, else the fetched copy's.
func layerTip(refs map[string]string, own string) string {
	if t := refs[own]; t != "" {
		return t
	}
	return refs[layerTrackingRef(own)]
}

// leakLayerMove is one read layer whose tip moved.
type leakLayerMove struct {
	dir      string
	was, now string
}

// keptLayers is what a kept answer read through branch layers: whether
// some store was read through one, and the layer refs the read resolved
// by clone folder (kept false: an answer an earlier lore kept, which did
// not record them).
type keptLayers struct {
	layered, kept bool
	refs          map[string]map[string]string
}

// layerMoves compares the layer refs a kept answer read with the clones'
// ref files now, for the clones whose layer refs moved. why is set when
// only a rebuild can follow (a ref that cannot be read, a layer made or
// removed, or an answer kept without its refs); moves are the read layers
// whose tips moved, and now the refs as they are.
func layerMoves(k keptLayers, moved map[string]bool) (moves []leakLayerMove, now map[string]map[string]string, why string) {
	if !k.layered || len(moved) == 0 {
		return nil, k.refs, ""
	}
	if !k.kept {
		return nil, nil, leakWhyLayerMoved
	}
	now = maps.Clone(k.refs)
	if now == nil {
		now = map[string]map[string]string{}
	}
	for _, dir := range slices.Sorted(maps.Keys(moved)) {
		was := k.refs[dir]
		if len(was) == 0 {
			continue // no layer of this clone is read: another layer moved
		}
		cur := make(map[string]string, len(was))
		for ref := range was {
			oid, ok := git.RefFromFiles(dir, ref)
			if !ok {
				return nil, nil, leakWhyLayerMoved
			}
			cur[ref] = oid
		}
		now[dir] = cur
		for _, own := range slices.Sorted(maps.Keys(was)) {
			if !strings.HasPrefix(own, branchlayer.RefPrefix) {
				continue // a fetched copy: its layer's own ref names it
			}
			a, b := layerTip(was, own), layerTip(cur, own)
			switch {
			case a == b:
			case a == "" || b == "":
				return nil, nil, leakWhyLayerMade // the layer's first note, or a layer gone: what the branch reads changed whole
			default:
				moves = append(moves, leakLayerMove{dir: dir, was: a, now: b})
			}
		}
	}
	return moves, now, ""
}

// leakLayerFiles is what a moved layer changed: every path between its
// old and new tip, and the text at the new tip of each row file among
// them (one git process for the paths, one for the texts). ok is false
// when git cannot say (the old tip is gone).
func leakLayerFiles(ctx context.Context, m leakLayerMove) (paths []string, docs map[string][]byte, ok bool) {
	out, err := gitRun{dir: m.dir, args: []string{"-c", "core.quotePath=false", "diff", "--name-only", "-z", "--no-renames", m.was, m.now}}.output(ctx)
	if err != nil {
		return nil, nil, false
	}
	paths = splitNUL(out)
	var rows []string
	for _, p := range paths {
		if _, _, isRow := rowfs.LayoutStore.SplitRowPath(p); isRow {
			rows = append(rows, p)
		}
	}
	docs, ok = blobsAt(ctx, m.dir, m.now, rows)
	return paths, docs, ok
}

// blobsAt reads the files paths at commit in the clone at dir with one
// `git cat-file --batch`; a path missing there (removed) is left out.
func blobsAt(ctx context.Context, dir, commit string, paths []string) (map[string][]byte, bool) {
	docs := make(map[string][]byte, len(paths))
	if len(paths) == 0 {
		return docs, true
	}
	var in bytes.Buffer
	for _, p := range paths {
		in.WriteString(commit + ":" + p + "\n")
	}
	out, err := gitRun{dir: dir, args: []string{"cat-file", "--batch"}, stdin: in.Bytes()}.output(ctx)
	if err != nil {
		return nil, false
	}
	for _, p := range paths {
		header, rest, found := bytes.Cut(out, []byte{'\n'})
		if !found {
			return nil, false
		}
		f := strings.Fields(string(header))
		if len(f) == 2 && f[1] == "missing" {
			out = rest
			continue
		}
		if len(f) != 3 {
			return nil, false
		}
		size, err := strconv.Atoi(f[2])
		if err != nil || size+1 > len(rest) {
			return nil, false
		}
		docs[p] = rest[:size:size]
		out = rest[size+1:]
	}
	return docs, true
}

// stateLayerRefs are the layer refs every store of st that reads a
// branch layer goes through, with the commit each names, by clone folder:
// what an answer read from st went through. ok is false when one cannot be
// told (the answer then keeps no refs, and any layer move rebuilds it).
func stateLayerRefs(ctx context.Context, st *state) (refs map[string]map[string]string, ok bool) {
	out := map[string]map[string]string{}
	for _, b := range st.byName {
		lb, gb := layerOf(b), gitOf(b)
		if lb == nil || gb == nil {
			continue
		}
		iso, err := lb.isolated(ctx)
		if err != nil {
			return nil, false
		}
		if !iso {
			continue
		}
		got := lb.readRefs()
		if len(got) == 0 {
			if _, _, err := lb.layerRows(ctx); err != nil {
				return nil, false
			}
			got = lb.readRefs()
		}
		if out[gb.Dir()] == nil {
			out[gb.Dir()] = map[string]string{}
		}
		maps.Copy(out[gb.Dir()], got)
	}
	return out, true
}
