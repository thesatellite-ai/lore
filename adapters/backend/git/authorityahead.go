package git

// authorityahead.go — a full replay reads its history while it decides.
// What a replay reads from git does not depend on its verdicts, so each
// chunk of commits is read while the one before it is decided (#102), and
// a client store's first chunk while its org's roster, which its verdicts
// start from, is checked (#100):
//
//	org store     read 1 ─▶ decide 1 ─▶ decide 2 ─▶ decide 3 ─▶ roster ─┐
//	                       read 2 ────▶ read 3 ───▶                    │
//	client store  read 1 ─▶ (waits) ────────────────────────────────────┴▶ decide 1
//
// One chunk is read ahead at most, and of its row versions only the first
// window, so a long history holds two chunks' versions at once, whatever
// its length.

import (
	"context"
	"sync"
)

// chunkReads is what replayChunk reads from git for its commits before it
// decides the first one.
type chunkReads struct {
	window *replayWindow
	merges map[string][]mergeFile // mergeFiles
	graph  *commitGraph           // nil when not read
	// bases and baseIDs are where the lines of each of merges parted and
	// what each of its files was there (mergeReads.bases, baseIDs); nil
	// when not read
	bases   map[string][]string
	baseIDs map[string]string
}

// readChunk reads for commits, whose replay accepted accepted so far.
func (b *Backend) readChunk(ctx context.Context, commits []replayCommit, accepted map[string]string) (*chunkReads, error) {
	fixed, err := b.replayRosterDocs(ctx, commits)
	if err != nil {
		return nil, err
	}
	merges, err := b.mergeFiles(ctx, commits)
	if err != nil {
		return nil, err
	}
	return &chunkReads{window: &replayWindow{b: b, commits: commits, accepted: accepted, fixed: fixed}, merges: merges}, nil
}

// readChunkAhead is readChunk for a chunk of head's history whose turn
// has not come: with the first window of row versions (the versions the
// replay accepted by then are read when its turn comes, takeOver), and
// the commit graph when the merges need one and graph, the one read for a
// chunk before, is nil. The rows and the merges are read side by side.
func (b *Backend) readChunkAhead(ctx context.Context, head string, commits []replayCommit, graph *commitGraph) (*chunkReads, error) {
	r := &chunkReads{window: &replayWindow{b: b, commits: commits}, graph: graph}
	var rowsErr, mergesErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		if r.window.fixed, rowsErr = b.replayRosterDocs(ctx, commits); rowsErr == nil {
			rowsErr = r.window.reach(ctx, 0, 0)
		}
	})
	wg.Go(func() {
		if r.merges, mergesErr = b.mergeFiles(ctx, commits); mergesErr == nil && r.graph == nil && len(r.merges) >= mergeGraphMin {
			r.graph, mergesErr = b.readGraph(ctx, head)
		}
		if mergesErr == nil && r.graph != nil {
			mergesErr = b.readBases(ctx, r)
		}
	})
	wg.Wait()
	if rowsErr != nil {
		return nil, rowsErr
	}
	if mergesErr != nil {
		return nil, mergesErr
	}
	return r, nil
}

// readBases reads r.bases and r.baseIDs by r.graph. The replay needs them
// of some files only, which ones by its roster (mergeLook); all are asked
// here, in the one git process it would run anyway.
func (b *Backend) readBases(ctx context.Context, r *chunkReads) error {
	r.bases = make(map[string][]string, len(r.merges))
	var merges []mergeAt
	for _, c := range r.window.commits {
		files := r.merges[c.id]
		if len(files) == 0 {
			continue
		}
		bases, err := b.mergeBases(ctx, r.graph, c)
		if err != nil {
			return err
		}
		r.bases[c.id] = bases
		for _, base := range bases {
			merges = append(merges, mergeAt{id: c.id, base: base, look: files})
		}
	}
	var err error
	r.baseIDs, err = b.baseIDs(ctx, merges)
	return err
}

// replayRosterDocs reads the crossFile rows commits wrote.
func (b *Backend) replayRosterDocs(ctx context.Context, commits []replayCommit) (map[string]rosterDoc, error) {
	var names []string
	seen := map[string]bool{}
	for _, c := range commits {
		for _, f := range c.changes {
			if isRowFile(f.path) && crossFile(tableOfPath(f.path)) && !zeroBlob(f.newBlob) && f.newBlob != "" && !seen[f.newBlob] {
				seen[f.newBlob] = true
				names = append(names, f.newBlob)
			}
		}
	}
	docs, err := b.replayDocs(ctx, names)
	if err != nil {
		return nil, err
	}
	notePeak(len(names))
	return docs, nil
}

// fullReplayLocks holds one lock per clone: two reads that both need a
// clone's whole history checked (the store's own and a client store's,
// which starts from its roster) check it once. A store with a roster
// source waits for its org's store, which never has a source itself
// (SetRosterSource, SetRosterLookup), so no two wait for each other.
var fullReplayLocks = struct {
	sync.Mutex
	byWork map[string]*sync.Mutex
}{byWork: map[string]*sync.Mutex{}}

// lockFullReplay waits for the clone's turn and returns its end.
func (b *Backend) lockFullReplay() (unlock func()) {
	fullReplayLocks.Lock()
	l := fullReplayLocks.byWork[b.work]
	if l == nil {
		l = &sync.Mutex{}
		fullReplayLocks.byWork[b.work] = l
	}
	fullReplayLocks.Unlock()
	l.Lock()
	return l.Unlock
}
