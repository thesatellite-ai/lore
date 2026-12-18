package git

// clonereads.go — what one lore process has read of one store clone,
// shared by every folder backend of it (devco:D-1112, bug hunt H-376).
//
// Why: each folder of a store clone is its own Backend, and each asked git
// the same questions of the same clone at the same commit: origin's url
// and the checked-out branch at open, the commit its cache cursor names,
// the files changed since that cursor, and its tables listed one by one
// (the roster, secret rules and policies every command reads). Where
// gitfast answers from the clone's files that is a cheap walk; where every
// answer is a git process (LORE_GIT_FAST=0, a clone gitfast cannot read,
// and before this fix every clone a setup routes) a store of 22 folders
// started ~400 git processes for one `lore check leaks` with an empty leak
// index: 15.7 s on a laptop, where a process costs ~20-40 ms.
//
// Now, when the clone's reads cost a process (byProcess):
//
//	listing at a commit   ONE `git ls-tree -r <commit>`; every
//	                      listing of a folder or a table at that commit
//	                      is cut from it, in git's own order
//	diff between commits  ONE `git diff --name-status --no-renames <a> <b>`;
//	                      each folder's changed files are cut from it
//
// and in every mode a full commit id is resolved once, the marker file is
// read once per commit, the oldest unpushed commit once per HEAD and
// tracking tip (each folder's batch-push check asked it: 21 `git log` on
// a store of 21 folders, devco:D-1130, bug hunt H-392), origin's url is read once while .git/config is the
// same file, and the branch once while HEAD holds the same text. Listings
// and diffs are keyed by object ids, so a kept answer never goes stale; a
// listing past cloneListMax paths is not kept (bounded memory on a huge
// store: its folders list themselves as before).

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thesatellite-ai/lore/adapters/gitfast"
	"github.com/thesatellite-ai/lore/model/errs"
)

// cloneListMax is the most paths a kept listing holds; a bigger clone is
// listed per folder and table as before. A var: a test keeps a small one.
var cloneListMax = 1 << 18

// cloneReads is one clone's shared reads (see the file comment).
type cloneReads struct {
	mu sync.Mutex
	// listAt is the commit list was read at; list its files in git's
	// order and under, for every folder above a file, the positions in
	// list of the files below it ("a/b" -> files under a/b/).
	listAt string
	list   []string
	under  map[string][]int
	// blobs are the blob ids of list's files at listAt, by path (a
	// submodule or other non-blob entry has none): a bulk read of
	// "<listAt>:<path>" names asks git for these ids instead (blobids.go)
	blobs map[string]string
	// tooBig are commits whose listing was past cloneListMax.
	tooBig map[string]bool
	// diffFrom..diffTo is the commit pair diff (name-status fields) was
	// read between.
	diffFrom, diffTo string
	diff             []string
	// commits are full ids known to name a commit in this clone.
	commits map[string]bool
	// commitAsks are the commit ids a git is being asked about now
	// (askCommit): parallel readers of one store (lore doctor's checks)
	// asked the same `rev-parse <id>^{commit}` together, each missing
	// commits (bug hunt H-401).
	commitAsks map[string]chan struct{}
	// markerAt is the commit marker (the marker file's bytes, found
	// false when the commit holds none) was read at.
	markerAt    string
	marker      []byte
	markerFound bool
	// urlOf is the config file origin's url was read from (url, urlSet:
	// set at all).
	urlOf  os.FileInfo
	url    string
	urlSet bool
	// headText is HEAD's text branch was read under.
	headText string
	branch   string
	// batches are the clone's kept cat-file processes, by git binary and
	// arguments (catbatch.go).
	batches map[string]*keptBatch
	// oldestFor is the "<head> <tracking tip>" pair oldest (OldestUnpushed)
	// was read for: commits never change, so the pair names the answer.
	oldestFor string
	oldest    time.Time
	// layerMsgs are layer commits' messages (their facts and base), by
	// commit id (layerMessage).
	layerMsgs map[string]string
}

// cloneReadsByDir holds every clone's shared reads, by clean clone path.
var cloneReadsByDir sync.Map

// shared is the shared reads of b's clone.
func (b *Backend) shared() *cloneReads {
	dir := filepath.Clean(b.work)
	if v, ok := cloneReadsByDir.Load(dir); ok {
		return v.(*cloneReads) //nolint:forcetypeassert // only *cloneReads is stored
	}
	v, _ := cloneReadsByDir.LoadOrStore(dir, &cloneReads{})
	return v.(*cloneReads) //nolint:forcetypeassert // only *cloneReads is stored
}

// byProcess reports whether b's reads each start a git process: gitfast
// does not read this clone in process.
func (b *Backend) byProcess(ctx context.Context) bool {
	return !gitfast.InProcess(ctx, b.work)
}

// plainSpecs reports whether every pathspec names a path plainly (no
// magic, no wildcard, no relative step), so a kept listing answers it the
// way git matches it: the path itself and everything below it.
func plainSpecs(specs []string) bool {
	for _, s := range specs {
		if s == "" || s[0] == ':' || s[0] == '/' || strings.HasSuffix(s, "/") || strings.ContainsAny(s, "*?[]\\") {
			return false
		}
		for _, seg := range strings.Split(s, "/") {
			if seg == "" || seg == "." || seg == ".." {
				return false
			}
		}
	}
	return true
}

// listedUnder is the files at commit under specs, cut from the clone's
// one listing at commit (read now when not kept); ok false when it cannot
// answer (a listing too big to keep, or pathspecs it cannot match).
func (b *Backend) listedUnder(ctx context.Context, commit string, specs []string) ([]string, bool, error) {
	if !plainSpecs(specs) {
		return nil, false, nil
	}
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
	if len(specs) == 0 {
		return slices.Clone(cr.list), true, nil // no pathspec: every file, as git lists it
	}
	var at []int
	for _, s := range specs {
		at = append(at, cr.under[s]...)          // the files below a folder
		at = append(at, cr.under[fileKey(s)]...) // the file s itself
	}
	slices.Sort(at)
	at = slices.Compact(at)
	out := make([]string, len(at))
	for i, n := range at {
		out[i] = cr.list[n]
	}
	return out, true, nil
}

// fileKey is the key under which cloneReads.under holds the position of
// the file p itself (a NUL never starts a path).
func fileKey(p string) string { return "\x00" + p }

// keepListing reads the clone's whole listing at commit into cr (cr.mu
// held). A listing past cloneListMax marks the commit too big instead.
func (b *Backend) keepListing(ctx context.Context, cr *cloneReads, commit string) error {
	// with each file's object id (devco:D-1117): the same one listing
	// also turns a bulk read's paths into blob ids (blobids.go). Not read
	// at all for a clone whose index is past cloneListMax entries, and its
	// entries kept only up to cloneListMax (bug hunt H-385, devco:D-1123):
	// a store of 1.25M row files held its whole listing (~155 MB, then a
	// path and a blob id per file, ~440 MB in all) only to find it too big
	// to keep.
	if b.indexPastListMax(ctx) {
		// gitfast answers a listing whole, in process: a clone whose index
		// already holds more files than a kept listing may is not listed
		if cr.tooBig == nil {
			cr.tooBig = map[string]bool{}
		}
		cr.tooBig[commit] = true
		return nil
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"ls-tree", "-r", "-z", commit}})
	if err != nil {
		return errs.Wrap(errs.Internal, "git: list the clone's files", err)
	}
	var files []string
	blobs := map[string]string{}
	for entry := range bytes.SplitSeq(out, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		listingEntries.Add(1)
		path, blob, ok := parseTreeEntry(entry)
		if !ok {
			return errs.New(errs.Internal, "git: unexpected ls-tree output")
		}
		if len(files) >= cloneListMax {
			if cr.tooBig == nil {
				cr.tooBig = map[string]bool{}
			}
			cr.tooBig[commit] = true
			return nil
		}
		files = append(files, path)
		if blob != "" {
			blobs[path] = blob
		}
	}
	under := make(map[string][]int, len(files)/8+1)
	for i, p := range files {
		under[fileKey(p)] = append(under[fileKey(p)], i)
		for d := p; ; {
			j := strings.LastIndexByte(d, '/')
			if j <= 0 {
				break
			}
			d = d[:j]
			under[d] = append(under[d], i)
		}
	}
	cr.listAt, cr.list, cr.under, cr.blobs = commit, files, under, blobs
	return nil
}

// indexEntryMax is more than an index entry of a store's row file takes
// (62 bytes of stat data and id, the path, padding): an index of more
// than cloneListMax times this many bytes holds more files than a kept
// listing may.
const indexEntryMax = 256

// indexPastListMax reports whether the clone's index file is bigger than
// cloneListMax entries could make it: its listing at any commit near HEAD
// is past cloneListMax, and is not read to find that out. A guess on the
// cheap side only: a clone whose index cannot be read is listed.
func (b *Backend) indexPastListMax(ctx context.Context) bool {
	files := b.statusFiles(ctx)
	if len(files) == 0 {
		return false
	}
	fi, err := os.Stat(files[0])
	return err == nil && fi.Size() > int64(cloneListMax)*indexEntryMax
}

// listingEntries counts the entries keepListing read, for the tests.
var listingEntries atomic.Int64

// treeFilesKept is TreeFiles from the clone's kept listing (read now when
// not kept); ok false when the listing is too big to keep.
func (b *Backend) treeFilesKept(ctx context.Context, commit string) ([]string, bool, error) {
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
	return slices.Clone(cr.list), true, nil
}

// diffUnder is `git diff --name-status` fields from..to under specs, cut
// from the clone's one whole diff of the pair (read now when not kept);
// ok false when it cannot answer.
func (b *Backend) diffUnder(ctx context.Context, from, to string, specs []string) ([]string, bool, error) {
	if !plainSpecs(specs) || !isOID(from) || !isOID(to) {
		return nil, false, nil
	}
	cr := b.shared()
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.diffFrom != from || cr.diffTo != to {
		out, err := b.git.run(ctx, call{dir: b.work, args: []string{"diff", "--name-status", "-z", "--no-renames", from, to}})
		if err != nil {
			return nil, false, errs.Wrap(errs.Internal, "git: diff row files", err)
		}
		fields := splitZ(out)
		if len(fields) > 2*cloneListMax {
			return nil, false, nil
		}
		cr.diffFrom, cr.diffTo, cr.diff = from, to, fields
	}
	var out []string
	for i := 0; i+1 < len(cr.diff); i += 2 {
		if pathUnder(cr.diff[i+1], specs) {
			out = append(out, cr.diff[i], cr.diff[i+1])
		}
	}
	return out, true, nil
}

// pathUnder reports whether p is one of specs or below one; no specs
// take every path, as git does.
func pathUnder(p string, specs []string) bool {
	if len(specs) == 0 {
		return true
	}
	for _, s := range specs {
		if p == s || (len(p) > len(s) && p[len(s)] == '/' && strings.HasPrefix(p, s)) {
			return true
		}
	}
	return false
}

// knownCommit reports whether id was found to name a commit of the clone.
func (b *Backend) knownCommit(id string) bool {
	cr := b.shared()
	cr.mu.Lock()
	defer cr.mu.Unlock()
	return cr.commits[id]
}

// askCommit starts asking git whether id names a commit of the clone. When
// another reader asks it now, wait is closed once that git answered (then
// knownCommit says whether it was one) and done is nil; otherwise wait is
// nil and the caller asks git, then calls done.
func (b *Backend) askCommit(id string) (wait <-chan struct{}, done func()) {
	cr := b.shared()
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if ch, ok := cr.commitAsks[id]; ok {
		return ch, nil
	}
	if cr.commitAsks == nil {
		cr.commitAsks = map[string]chan struct{}{}
	}
	ch := make(chan struct{})
	cr.commitAsks[id] = ch
	return nil, func() {
		cr.mu.Lock()
		delete(cr.commitAsks, id)
		cr.mu.Unlock()
		close(ch)
	}
}

// keepCommitID notes that id names a commit of the clone (an object never
// stops being one).
func (b *Backend) keepCommitID(id string) {
	cr := b.shared()
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.commits == nil {
		cr.commits = map[string]bool{}
	}
	if len(cr.commits) > cloneListMax {
		clear(cr.commits)
	}
	cr.commits[id] = true
}

// keptOldest is OldestUnpushed's answer for HEAD h and tracking tip
// remote, if kept.
func (b *Backend) keptOldest(h, remote string) (time.Time, bool) {
	cr := b.shared()
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.oldestFor == "" || cr.oldestFor != h+" "+remote {
		return time.Time{}, false
	}
	return cr.oldest, true
}

// keepOldest keeps OldestUnpushed's answer for HEAD h and tracking tip
// remote.
func (b *Backend) keepOldest(h, remote string, oldest time.Time) {
	cr := b.shared()
	cr.mu.Lock()
	defer cr.mu.Unlock()
	cr.oldestFor, cr.oldest = h+" "+remote, oldest
}

// keptMarker is the marker file read at commit h, if kept.
func (b *Backend) keptMarker(h string) (raw []byte, found, ok bool) {
	cr := b.shared()
	cr.mu.Lock()
	defer cr.mu.Unlock()
	if cr.markerAt != h || h == "" {
		return nil, false, false
	}
	return slices.Clone(cr.marker), cr.markerFound, true
}

// keepMarker keeps the marker file as read at commit h.
func (b *Backend) keepMarker(h string, raw []byte, found bool) {
	cr := b.shared()
	cr.mu.Lock()
	defer cr.mu.Unlock()
	cr.markerAt, cr.marker, cr.markerFound = h, slices.Clone(raw), found
}

// originURL is `git config --get remote.origin.url` of the clone, read
// once while .git/config is the same file (git rewrites it through a new
// file, so any change makes another one). set is false when origin has
// no url.
func (b *Backend) originURL(ctx context.Context) (url string, set bool, err error) {
	cfgPath := filepath.Join(b.work, gitDirName, gitConfigFile)
	fi, serr := os.Stat(cfgPath)
	cr := b.shared()
	if serr == nil {
		cr.mu.Lock()
		if cr.urlOf != nil && os.SameFile(cr.urlOf, fi) && cr.urlOf.Size() == fi.Size() && cr.urlOf.ModTime().Equal(fi.ModTime()) {
			url, set = cr.url, cr.urlSet
			cr.mu.Unlock()
			return url, set, nil
		}
		cr.mu.Unlock()
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"config", "--get", "remote." + RemoteName + ".url"}})
	if err != nil {
		if _, ran := exitCode(err); !ran {
			return "", false, err
		}
	} else {
		url, set = trimmed(out), true
	}
	if serr == nil {
		if again, aerr := os.Stat(cfgPath); aerr == nil && os.SameFile(again, fi) && again.ModTime().Equal(fi.ModTime()) {
			cr.mu.Lock()
			cr.urlOf, cr.url, cr.urlSet = fi, url, set
			cr.mu.Unlock()
		}
	}
	return url, set, nil
}

// forgetOriginURL drops the kept url (this process changed origin).
func (b *Backend) forgetOriginURL() {
	cr := b.shared()
	cr.mu.Lock()
	cr.urlOf = nil
	cr.mu.Unlock()
}

// headBranch is `git symbolic-ref --short HEAD` of the clone, read once
// while HEAD holds the same text.
func (b *Backend) headBranch(ctx context.Context) (string, error) {
	headPath := filepath.Join(b.work, gitDirName, headFileName)
	raw, rerr := os.ReadFile(headPath)
	cr := b.shared()
	if rerr == nil {
		cr.mu.Lock()
		if cr.headText != "" && cr.headText == string(raw) {
			br := cr.branch
			cr.mu.Unlock()
			return br, nil
		}
		cr.mu.Unlock()
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"symbolic-ref", "--short", "HEAD"}})
	if err != nil {
		return "", err
	}
	br := trimmed(out)
	if rerr == nil && strings.HasPrefix(string(raw), "ref: ") {
		cr.mu.Lock()
		cr.headText, cr.branch = string(raw), br
		cr.mu.Unlock()
	}
	return br, nil
}

// cloneLayerMsgsMax bounds the kept layer commit messages of a clone (a
// message is a few hundred bytes; a store has a layer ref per open code
// branch and folder).
const cloneLayerMsgsMax = 1 << 14

// layerMessage is the message of layer commit id, read once per clone and
// commit: a commit's message never changes.
//
// Why (devco:D-1131, bug hunt H-393): every folder backend of a clone
// opened the same layer tips again (LayerOpen per read, per listing, per
// parent guess), each a `git log -1` where git itself reads.
func (b *Backend) layerMessage(ctx context.Context, id string) (string, error) {
	cr := b.shared()
	cr.mu.Lock()
	msg, ok := cr.layerMsgs[id]
	cr.mu.Unlock()
	if ok {
		return msg, nil
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"log", "-1", "--format=%B", id}})
	if err != nil {
		return "", err
	}
	msg = string(out)
	if isOID(id) {
		cr.mu.Lock()
		if cr.layerMsgs == nil || len(cr.layerMsgs) >= cloneLayerMsgsMax {
			cr.layerMsgs = map[string]string{}
		}
		cr.layerMsgs[id] = msg
		cr.mu.Unlock()
	}
	return msg, nil
}
