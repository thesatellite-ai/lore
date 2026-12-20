package gitfast

// blobread.go — many blobs of one repository read in process, on a few
// goroutines (devco:D-1173, bug hunt H-434).
//
// Why: the leak index's full build reads every row file of a store clone
// at one commit (~10,000 on a large store). Its bulk read went to one kept
// `git cat-file --batch` process, a git process on every cold commit check
// and ~0.18 s read one blob after another. The object store is safe for
// reads of different objects at once (objectStore.mu is held only to look
// up and keep, devco:D-1129), so blobReaders goroutines read the same ids
// in ~0.135 s with no git process at all. Where gitfast does not read the
// repository (LORE_GIT_FAST=0, a layout only git reads) the caller keeps
// its one cat-file process.

import (
	"context"
	"sync"
	"sync/atomic"
)

// blobReaders is how many goroutines ReadBlobs reads with. Why 4: the
// build server's A/B (H-433) gained 25% over one reader at 4 and little
// more beyond, while each reader adds inflate CPU next to the decode that
// runs at the same time.
const blobReaders = 4

// ReadBlobs reads the blobs ids (full object ids) of the repository at dir
// from its object files, on blobReaders goroutines, keyed by id. ok is
// false when the Session in ctx does not read that repository in process,
// or when any id is not a blob this reader can give (missing, another
// type, a layout it cannot read): the caller reads them all with git then,
// which gives git's own answer and error.
func ReadBlobs(ctx context.Context, dir string, ids []string) (map[string][]byte, bool) {
	s := From(ctx)
	if s == nil || s.disabled {
		return nil, false
	}
	r := s.repoFor(dir)
	if r == nil {
		return nil, false
	}
	objs, err := r.objects()
	if err != nil {
		return nil, false
	}
	out := make([][]byte, len(ids))
	var next atomic.Int64
	var failed atomic.Bool
	var wg sync.WaitGroup
	for range min(blobReaders, len(ids)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !failed.Load() && ctx.Err() == nil {
				i := int(next.Add(1) - 1)
				if i >= len(ids) {
					return
				}
				o, rerr := objs.read(ids[i])
				if rerr != nil || o.typ != typeBlob {
					failed.Store(true)
					return
				}
				out[i] = o.data
			}
		}()
	}
	wg.Wait()
	if failed.Load() || ctx.Err() != nil {
		return nil, false
	}
	blobs := make(map[string][]byte, len(ids))
	for i, id := range ids {
		blobs[id] = out[i]
	}
	return blobs, true
}
