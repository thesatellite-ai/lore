package git

// authorityahead.go — a full replay reads its history while it waits. The
// first read of a client store beside its org's store checks both whole
// histories, and the client store's check starts from the org's roster:
// one after the other they added up (#100). What a replay reads from git
// does not depend on the roster, only its verdicts do:
//
//	org store     log ─▶ rows, merges ─▶ verdicts ─▶ roster ─┐
//	client store  log ─▶ rows, merges ─▶ (waits) ────────────┴▶ verdicts
//
// Only the first chunk of the history is read ahead, so a long history
// holds no more row versions at once than before.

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

// readFirstChunk is readChunk for the first commits of head's history,
// nothing accepted before them, with the first window of row versions and
// the commit graph the merges need; the rows and the merges are read side
// by side.
func (b *Backend) readFirstChunk(ctx context.Context, head string, commits []replayCommit) (*chunkReads, error) {
	r := &chunkReads{window: &replayWindow{b: b, commits: commits}}
	var rowsErr, mergesErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		if r.window.fixed, rowsErr = b.replayRosterDocs(ctx, commits); rowsErr == nil {
			rowsErr = r.window.reach(ctx, 0, 0)
		}
	})
	wg.Go(func() {
		if r.merges, mergesErr = b.mergeFiles(ctx, commits); mergesErr == nil && len(r.merges) >= mergeGraphMin {
			r.graph, mergesErr = b.readGraph(ctx, head)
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
