package git

// blobids.go — a bulk read asks git for blob ids, not paths (devco:D-1117,
// bug hunt H-381).
//
// Why: a read of a whole store at one commit (the leak index's full build,
// FilesAt; a folder's full read, Read) named each row file as
// "<commit>:<path>". `git cat-file --batch` then walks the commit's trees
// again for every name: on a store of ~10,000 notes that was ~570 ms of a
// ~1 s check, and several seconds on a laptop, while reading the same
// blobs by their ids took ~90 ms in the same one process. The clone's one
// listing at that commit (clonereads.go keepListing) now keeps each file's
// blob id, so a read of bulkBlobs or more names of one commit asks for the
// ids. A name the listing cannot place (another commit, a path relative to
// the working folder, a file the commit does not hold, a listing too big
// to keep) is asked as before, so what a read returns, and every error it
// gives, stays the same.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
)

// catBatchByID is catBatch with the names blobIDNames places asked by
// blob id: out is keyed, and missing names, by the names as given.
func (b *Backend) catBatchByID(ctx context.Context, names, env []string, bulk bool, out map[string][]byte) ([]string, error) {
	asked, back, err := b.blobIDNames(ctx, names)
	if err != nil {
		return nil, err
	}
	if back == nil {
		return b.catBatch(ctx, names, env, bulk, out)
	}
	got := make(map[string][]byte, len(asked))
	missing, err := b.catBatch(ctx, asked, env, bulk, got)
	if err != nil {
		return nil, err
	}
	for name, doc := range got {
		if orig, ok := back[name]; ok {
			for _, o := range orig {
				out[o] = doc
			}
			continue
		}
		out[name] = doc
	}
	var gone []string
	for _, m := range missing {
		if orig, ok := back[m]; ok {
			gone = append(gone, orig...) // a blob this clone lacks: absentObjects names it by its path
			continue
		}
		gone = append(gone, m)
	}
	return gone, nil
}

// blobIDNames returns the names to ask cat-file for: each "<commit>:<path>"
// of a commit named bulkBlobs or more times, as the blob id the clone's
// kept listing at that commit gives the path (once per id), and every
// other name as it is. back maps each blob id asked to the names it
// stands for; nil when no name was replaced (names is then returned).
func (b *Backend) blobIDNames(ctx context.Context, names []string) (asked []string, back map[string][]string, err error) {
	if len(names) < bulkBlobs || !b.isCloneTop() {
		return names, nil, nil
	}
	perCommit := map[string]int{}
	for _, n := range names {
		if rev, p, ok := strings.Cut(n, ":"); ok && isOID(rev) && plainTreePath(p) {
			perCommit[rev]++
		}
	}
	ids := map[string]map[string]string{} // commit -> path -> blob id
	for rev, n := range perCommit {
		if n < bulkBlobs {
			continue
		}
		blobs, ok, lerr := b.listedBlobs(ctx, rev)
		if lerr != nil {
			return nil, nil, lerr
		}
		if ok {
			ids[rev] = blobs
		}
	}
	if len(ids) == 0 {
		return names, nil, nil
	}
	back = map[string][]string{}
	asked = make([]string, 0, len(names))
	for _, n := range names {
		rev, p, _ := strings.Cut(n, ":")
		id, ok := ids[rev][p]
		if !ok {
			asked = append(asked, n)
			continue
		}
		if _, seen := back[id]; !seen {
			asked = append(asked, id)
		}
		back[id] = append(back[id], n)
	}
	return asked, back, nil
}

// listedBlobs is the blob ids of the clone's files at commit, by path,
// from the clone's kept listing (read now when not kept); ok false when
// the listing is too big to keep. The map is the kept one: never written.
func (b *Backend) listedBlobs(ctx context.Context, commit string) (map[string]string, bool, error) {
	cr := b.shared()
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.tooBig[commit] {
		return nil, false, nil
	}
	if cr.listAt != commit {
		if err := b.keepListing(ctx, cr, commit); err != nil {
			return nil, false, err
		}
		if cr.listAt != commit {
			return nil, false, nil
		}
	}
	return cr.blobs, true, nil
}

// isCloneTop reports whether b's folder is the top of its clone, where
// the kept listing's paths are the paths a "<commit>:<path>" name gives.
func (b *Backend) isCloneTop() bool {
	_, err := os.Lstat(filepath.Join(b.work, ".git"))
	return err == nil
}

// plainTreePath reports whether p names a file from the top of a tree as
// the listing prints it: not relative to the working folder ("./"), not
// empty, no line break.
func plainTreePath(p string) bool {
	return p != "" && !strings.HasPrefix(p, "./") && !strings.HasPrefix(p, "../") && !strings.ContainsAny(p, "\n\r")
}

// parseTreeEntries reads `git ls-tree -r -z` output: every path in git's
// order and, for a blob, its id; ok false for output it cannot read.
func parseTreeEntries(out []byte) (files []string, blobs map[string]string, ok bool) {
	blobs = make(map[string]string, bytes.Count(out, []byte{0}))
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		meta, p, cut := bytes.Cut(entry, []byte{'\t'})
		f := strings.Fields(string(meta))
		if !cut || len(f) != 3 || len(p) == 0 {
			return nil, nil, false
		}
		path := string(p)
		files = append(files, path)
		if f[1] == typeBlob {
			blobs[path] = f[2]
		}
	}
	return files, blobs, true
}
