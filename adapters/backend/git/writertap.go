package git

// writertap.go — lore doctor's writer counts taken from the full reads
// the same process already made of a store clone (bug hunt H-396,
// devco:D-1134).
//
// Why: with no kept counts (writerscan.go: the first lore doctor after the
// lore home's cache was emptied, a new clone) OrphanWritersKept read the
// writer fields of every row file at HEAD with one `git grep` over the
// whole tree: ~24 s, ~116 CPU-s and ~730 MB of git at 1.26M row files,
// at the end of a doctor whose cache build had just read every one of
// those files in process. Now each full read of a folder at HEAD
// (readCommits with no cursor) notes the writers its row files name, with
// the very match git grep makes (writersIn), and the whole read only
// greps what no such read covered:
//
//	full read of folder F at h ─▶ tap of the clone at h: F's pathspecs,
//	                              the writers F's row files name, and the
//	                              row files whose content at h the read did
//	                              not have (a held row read as its accepted
//	                              version, a row taken from the row mirror)
//	counts at h, none kept     ─▶ the tap's writers
//	                              + git grep h -- <each tree entry beside a
//	                                tapped pathspec> (other folders, files
//	                                beside the table folders; outsideTaps)
//	                              + the writers of each unread row file's
//	                                content at h (one cat-file read)
//
// Exact by construction: every row file at h is either under a tapped
// pathspec (counted by the read that listed it, or read at h now) or
// under one of the grep's pathspecs, never both (pathspecs that overlap a
// tapped one are not tapped). A tap of an older HEAD is dropped by the
// first read at a new one. The grep names what it reads, never what it
// skips: with one `:(exclude)` pathspec per tapped folder table git still
// walked every excluded tree and matched each of its 1.26M entries against
// each exclusion (~70 s instead of the ~24 s of the whole grep).

import (
	"context"
	"maps"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/thesatellite-ai/lore/model/errs"
)

// writerTap is what the full reads of one clone at one commit noted.
type writerTap struct {
	// commit is the HEAD the reads were made at
	commit string
	// specs are the pathspecs a tapped read listed (plainSpecs)
	specs []string
	// writers counts, per actor id, the row files under specs (outside
	// the actors table) naming it as creator or last writer
	writers map[string]int
	// unread are the row files under specs whose content at commit the
	// reads did not have
	unread []string
}

// writerTaps holds each clone's tap, by clean clone path.
var writerTaps sync.Map

// writerScanTapped counts the counts made from a tap, for the tests.
var writerScanTapped atomic.Int64

// writerTapMu guards every writerTap.
var writerTapMu sync.Mutex

// tapWriters notes, for a full read of pathspecs at commit h, the writers
// of the row files in paths (every file the read listed) whose content at
// h is in blobs under "<h>:<path>"; the others are noted unread. A read
// whose pathspecs are not plain, or overlap a pathspec already tapped at
// h, notes nothing (its files are then grepped or counted by the other
// read).
func (b *Backend) tapWriters(h string, specs, paths []string, blobs map[string][]byte) {
	if h == "" || len(specs) == 0 || !plainSpecs(specs) {
		return
	}
	writers := map[string]int{}
	var unread []string
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		if seen[p] || !isRowFile(p) || tableOfPath(p) == actorsTable {
			continue
		}
		seen[p] = true
		doc, ok := blobs[h+":"+p]
		if !ok {
			unread = append(unread, p)
			continue
		}
		for _, id := range writersIn(doc) {
			writers[id]++
		}
	}
	key := filepath.Clean(b.work)
	writerTapMu.Lock()
	defer writerTapMu.Unlock()
	t, _ := writerTaps.Load(key)
	tap, _ := t.(*writerTap)
	if tap == nil || tap.commit != h {
		tap = &writerTap{commit: h, writers: map[string]int{}}
		writerTaps.Store(key, tap)
	}
	for _, s := range specs {
		for _, o := range tap.specs {
			if specsOverlap(s, o) {
				return
			}
		}
	}
	tap.specs = append(tap.specs, specs...)
	for id, n := range writers {
		tap.writers[id] += n
	}
	tap.unread = append(tap.unread, unread...)
}

// specsOverlap reports whether the plain pathspecs a and b match a common
// path: one is the other or a folder above it.
func specsOverlap(a, b string) bool {
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// tappedAt is a copy of the clone's tap at commit h (nil: none).
func (b *Backend) tappedAt(h string) *writerTap {
	writerTapMu.Lock()
	defer writerTapMu.Unlock()
	t, _ := writerTaps.Load(filepath.Clean(b.work))
	tap, _ := t.(*writerTap)
	if tap == nil || tap.commit != h || len(tap.specs) == 0 {
		return nil
	}
	return &writerTap{commit: tap.commit, specs: append([]string(nil), tap.specs...), writers: maps.Clone(tap.writers), unread: append([]string(nil), tap.unread...)}
}

// writerCountsTapped is writerCountsWhole made from the clone's tap at h:
// the tapped counts, a grep of everything outside the tapped pathspecs
// and a read of the unread row files. ok false when there is no tap at h,
// or more unread files than a kept count is brought up to date with.
func (b *Backend) writerCountsTapped(ctx context.Context, h string) (*writerScanFile, bool, error) {
	tap := b.tappedAt(h)
	if tap == nil || len(tap.unread) > writerScanMaxChanges {
		return nil, false, nil
	}
	outside, err := b.outsideTaps(ctx, h, tap.specs)
	if err != nil {
		return nil, false, err
	}
	f, err := b.writerCountsGrep(ctx, h, outside)
	if err != nil {
		return nil, false, err
	}
	for id, n := range tap.writers {
		f.Writers[id] += n
	}
	names := make([]string, len(tap.unread))
	for i, p := range tap.unread {
		names[i] = h + ":" + p
	}
	blobs, err := b.readBlobs(ctx, names)
	if err != nil {
		return nil, false, err
	}
	for _, name := range names {
		for _, id := range writersIn(blobs[name]) {
			f.Writers[id]++
		}
	}
	writerScanTapped.Add(1)
	return f, true, nil
}

// outsideTaps is a literal pathspec for each tree entry of h that no
// tapped spec covers and that holds none below it: h's tree is listed one
// level at a time, and only the folders above a tapped spec are listed
// further (a few ls-tree calls, as deep as the specs go, never the row
// files under a tapped spec). A file entry that cannot be a row file
// (isRowFile: a root file, a folder's own `_meta.json`) is left out.
func (b *Backend) outsideTaps(ctx context.Context, h string, specs []string) ([]string, error) {
	tapped := make(map[string]bool, len(specs))
	above := map[string]bool{}
	for _, s := range specs {
		tapped[s] = true
		for i := range len(s) {
			if s[i] == '/' {
				above[s[:i]] = true
			}
		}
	}
	var out []string
	level := []string{""}
	for len(level) > 0 {
		args := []string{"ls-tree", "-z", h}
		if level[0] != "" {
			args = append(args, "--")
			for _, d := range level {
				args = append(args, d+"/")
			}
		}
		var next []string
		err := b.git.stream(ctx, call{dir: b.work, args: args}, 0, func(line []byte) error {
			// "<mode> <type> <object>\t<path>"
			meta, p, ok := strings.Cut(string(line), "\t")
			if !ok {
				return nil
			}
			switch {
			case tapped[p]:
			case above[p]:
				next = append(next, p)
			case strings.Contains(meta, " tree ") || isRowFile(p):
				out = append(out, ":(literal)"+p)
			}
			return nil
		})
		if err != nil {
			return nil, errs.Wrap(errs.Internal, "git: list the store's tree", err)
		}
		level = next
	}
	return out, nil
}
