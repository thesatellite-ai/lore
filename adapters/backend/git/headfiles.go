package git

// headfiles.go — every file of a store clone at one commit, read in bulk
// (devco:D-1110, hunt H-374).
//
// Why: the leak check's index (wire leak_rowcache.go) is built from the
// text of every note of every folder a client repo's check reads. Built
// through Read, each folder and each of its ~40 tables was its own
// listing and blob read: ~900 reads and ~1,400 git processes for one
// build on a store of 22 folders, which took 66 s on a laptop the first
// time the check ran after an upgrade. The clone is one tree: listed once
// and read in a few bulk blob reads, every folder's row files come from
// it, and each folder backend says which of them are its own (FolderRel).
//
// These read the committed files only: no roster replay (a change held
// back is read as the clone holds it) and no history.

import (
	"context"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/gitfast"
	"github.com/thesatellite-ai/lore/model/errs"
)

// headFilesChunk is how many files one `git cat-file --batch` reads, so
// one read of a huge store never holds the whole clone's output at once;
// a store of ~10,000 notes is one process (devco:D-1117: 4096 started
// three, each a process start on a laptop). A var: a test keeps a small
// one.
var headFilesChunk = 16384

// TreeFiles lists every file of the clone at commit (one `git ls-tree
// -r`), slash paths from the clone's top.
func (b *Backend) TreeFiles(ctx context.Context, commit string) ([]string, error) {
	if err := b.usable(ctx); err != nil {
		return nil, err
	}
	if !commitIDPattern.MatchString(commit) {
		return nil, errs.New(errs.InvalidInput, "git: list files: "+quoteArg(commit)+" is not a commit id")
	}
	if b.byProcess(ctx) {
		// the listing the clone's folders cut theirs from (clonereads.go)
		if files, ok, err := b.treeFilesKept(ctx, commit); err != nil || ok {
			return files, err
		}
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"ls-tree", "-r", "-z", "--name-only", commit}})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: list the clone's files", err)
	}
	return splitZ(out), nil
}

// FolderRel is p's path in this backend's data folder ("memories/<id>.json"),
// ok false when p is not one of the folder's row files.
func (b *Backend) FolderRel(p string) (string, bool) {
	if b.folder == nil {
		return "", false
	}
	return b.folder.FileRel(p)
}

// FilesAt reads paths at commit in bulk, keyed by path: in process on a
// few goroutines where gitfast reads the clone (filesInProcess), else a
// few `git cat-file --batch` by blob id (blobids.go). A path the commit
// does not hold is left out; a blobless clone fetches the blobs it lacks
// in one request per chunk (readBlobsBy).
func (b *Backend) FilesAt(ctx context.Context, commit string, paths []string) (map[string][]byte, error) {
	if err := b.usable(ctx); err != nil {
		return nil, err
	}
	if !commitIDPattern.MatchString(commit) {
		return nil, errs.New(errs.InvalidInput, "git: read files: "+quoteArg(commit)+" is not a commit id")
	}
	if docs, ok := b.filesInProcess(ctx, commit, paths); ok {
		return docs, nil
	}
	out := make(map[string][]byte, len(paths))
	for start := 0; start < len(paths); start += headFilesChunk {
		part := paths[start:min(start+headFilesChunk, len(paths))]
		names := make([]string, len(part))
		for i, p := range part {
			names[i] = commit + ":" + p
		}
		blobs, err := b.readBlobsBy(ctx, names, len(names) >= bulkBlobs)
		if err != nil {
			return nil, err
		}
		for i, n := range names {
			if doc, ok := blobs[n]; ok {
				out[part[i]] = doc
			}
		}
	}
	return out, nil
}

// filesInProcess is FilesAt read by gitfast's parallel reader
// (gitfast.ReadBlobs), ok false when it cannot give exactly what the git
// read would. Why (devco:D-1173, bug hunt H-434): a bulk read went to the
// clone's kept cat-file process, one git process per cold commit check
// that read ~10,000 row files one after another (~0.18 s); read in process
// on a few goroutines it starts no git and takes ~0.135 s. Only a bulk
// read (bulkBlobs names or more) of a full, plain clone whose one listing
// at commit holds every path is read here: a smaller read is gitfast's
// already (catBatch), and a blobless clone, a path the listing does not
// hold or an object the reader cannot give is left to git, so every
// answer and every error stays git's.
func (b *Backend) filesInProcess(ctx context.Context, commit string, paths []string) (map[string][]byte, bool) {
	if len(paths) < bulkBlobs || b.byProcess(ctx) || partialCloneAt(b.work) || !b.isCloneTop() {
		return nil, false
	}
	listed, ok, err := b.listedBlobs(ctx, commit)
	if err != nil || !ok {
		return nil, false
	}
	ids := make([]string, 0, len(paths))
	seen := make(map[string]bool, len(paths))
	for _, p := range paths {
		id, held := listed[p]
		if !plainTreePath(p) || !held {
			return nil, false
		}
		if !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	blobs, ok := gitfast.ReadBlobs(ctx, b.work, ids)
	if !ok {
		return nil, false
	}
	out := make(map[string][]byte, len(paths))
	for _, p := range paths {
		out[p] = blobs[listed[p]]
	}
	return out, true
}

// quoteArg quotes s for an error line.
func quoteArg(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }
