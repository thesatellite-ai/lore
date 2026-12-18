package git

// statusstamp.go — a `git status` answer kept across commands while the
// files it looked at did not change (bug hunt H-215, devco:D-956). A
// long-lived process (the read server) runs one command after another
// over the same checkouts; every warm `lore ask` ran `git status` once in
// each store clone (the pick-up of hand edits, HandChanges) and once over
// the code repo's data folder (repoStatus): four git processes, ~7 ms each
// on a loaded box, a third of the call, to learn again that nothing
// changed. git answers status by comparing every file's stat with the
// index; lore makes the same comparison in-process (one lstat per file,
// no process) against the stat it took when git last ran, and reuses
// git's answer while every stat, the index file, HEAD and the ignore files
// are the same.
//
// Racy files: a file written in the same instant as the stat was taken
// could change again without changing its stat. A stamp holding any file
// changed in the last statusSettle is never reused (git runs every time
// while files are fresh), the same guard git keeps for racy index entries.

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/gob"
	"errors"
	"hash"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
)

// statusSettle is how old every file under a stamp must be before the
// stamp may stand in for git (see the file comment).
const statusSettle = 2 * time.Second

// treeStamp sums the stat of every file and folder a status reads.
type treeStamp struct {
	// tree sums the work tree's files, the ignore files and HEAD.
	tree uint64
	// index sums the index file, which git may rewrite while it answers.
	index uint64
	// settled is false when any file changed within statusSettle of the
	// stamp, a walk failed, or the index is unknown: such a stamp never
	// matches.
	settled bool
}

// stampInput is what one stamp covers.
type stampInput struct {
	// roots are walked whole (a ".git" folder in them is skipped).
	roots []string
	// files are stat-ed one by one (ignore files); a missing file counts
	// as missing, which is part of the sum too.
	files []string
	// index is the repository's index file ("" unknown: nothing is kept).
	index string
	// head is the commit HEAD names (status compares the index with it).
	head string
	// gen is rowfs.WriteGeneration: a row file this process wrote.
	gen uint64
}

// stampOf takes the stamp of in at now.
func stampOf(in stampInput, now time.Time) treeStamp {
	settled := in.index != ""
	tree, index := fnv.New64a(), fnv.New64a()
	if in.index != "" {
		if !stampAdd(index, in.index, lstatOrNil(in.index), now) {
			settled = false
		}
	}
	_, _ = tree.Write([]byte(in.head))
	stampNum(tree, int64(in.gen))
	for _, f := range in.files {
		if !stampAdd(tree, f, lstatOrNil(f), now) {
			settled = false
		}
	}
	for _, root := range in.roots {
		sum, ok := walkStamp(root, now)
		stampNum(tree, int64(sum))
		if !ok {
			settled = false
		}
	}
	return treeStamp{tree: tree.Sum64(), index: index.Sum64(), settled: settled}
}

// indexStampOf is the index part of stampOf alone: what statusKept needs
// after git ran (git may rewrite the index while it answers; the work
// tree's files were stamped before it ran). ok is false when the index is
// unknown or changed within statusSettle.
func indexStampOf(in stampInput, now time.Time) (sum uint64, ok bool) {
	if in.index == "" {
		return 0, false
	}
	index := fnv.New64a()
	ok = stampAdd(index, in.index, lstatOrNil(in.index), now)
	return index.Sum64(), ok
}

// stampNum adds v to h.
func stampNum(h hash.Hash64, v int64) {
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], uint64(v))
	_, _ = h.Write(buf[:])
}

// stampAdd adds one path and its stat (nil: missing) to h; false when the
// file changed within statusSettle of now.
func stampAdd(h hash.Hash64, p string, info fs.FileInfo, now time.Time) bool {
	_, _ = h.Write([]byte(p))
	_, _ = h.Write([]byte{0})
	if info == nil {
		stampNum(h, -1)
		return true
	}
	stampNum(h, int64(info.Mode()))
	stampNum(h, info.Size())
	stampNum(h, info.ModTime().UnixNano())
	return now.Sub(info.ModTime()) >= statusSettle
}

// lstatOrNil is os.Lstat, nil for a path it cannot stat.
func lstatOrNil(p string) fs.FileInfo {
	info, err := os.Lstat(p)
	if err != nil {
		return nil
	}
	return info
}

// stampWalkers is how many folders walkStamp reads at once.
const stampWalkers = 4

// walkStamp sums the stat of root and of every file and folder under it
// (a ".git" folder skipped), each folder read by one of stampWalkers
// workers and the folders' sums combined in path order, so the sum does
// not depend on which worker read what. ok is false when a folder could
// not be read or a file changed within statusSettle of now. Why (bug hunt
// H-385, devco:D-1123): one walk stat-ed every file of a 1.25M-row store
// clone in turn, ~12 s of every command's pick-up of hand edits.
func walkStamp(root string, now time.Time) (sum uint64, ok bool) {
	h := fnv.New64a()
	info, err := os.Lstat(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			stampAdd(h, root, nil, now) // no folder yet: that too is part of the answer
			return h.Sum64(), true
		}
		return 0, false
	}
	ok = stampAdd(h, root, info, now)
	if !info.IsDir() {
		return h.Sum64(), ok
	}
	type dirSum struct {
		path string
		sum  uint64
	}
	var (
		mu      sync.Mutex
		sums    []dirSum
		failed  bool
		fresh   bool
		pending sync.WaitGroup
		queue   = make(chan string, stampWalkers)
	)
	var visit func(dir string)
	visit = func(dir string) {
		defer pending.Done()
		entries, rerr := os.ReadDir(dir)
		d := fnv.New64a()
		settled := rerr == nil
		var subs []string
		for _, e := range entries {
			if e.IsDir() && e.Name() == ".git" {
				continue
			}
			p := filepath.Join(dir, e.Name())
			fi, ierr := e.Info()
			if ierr != nil {
				settled = false
				continue
			}
			if !stampAdd(d, p, fi, now) {
				settled = false
			}
			if e.IsDir() {
				subs = append(subs, p)
			}
		}
		mu.Lock()
		sums = append(sums, dirSum{dir, d.Sum64()})
		if rerr != nil {
			failed = true
		} else if !settled {
			fresh = true
		}
		mu.Unlock()
		pending.Add(len(subs))
		for _, sub := range subs {
			select {
			case queue <- sub: // a free worker reads it
			default:
				visit(sub) // every worker busy: read it here
			}
		}
	}
	for range stampWalkers {
		go func() {
			for dir := range queue {
				visit(dir)
			}
		}()
	}
	pending.Add(1)
	visit(root)
	pending.Wait()
	close(queue)
	slices.SortFunc(sums, func(a, b dirSum) int { return strings.Compare(a.path, b.path) })
	for _, s := range sums {
		_, _ = h.Write([]byte(s.path))
		_, _ = h.Write([]byte{0})
		stampNum(h, int64(s.sum))
	}
	return h.Sum64(), ok && !failed && !fresh
}

// keptStatus is one status answer kept across commands.
type keptStatus struct {
	stamp treeStamp
	out   []byte
}

// keptStatuses are the kept answers by checkout and question.
var keptStatuses = struct {
	mu sync.Mutex
	by map[string]keptStatus
}{by: map[string]keptStatus{}}

// statusKept runs run (one `git status`) unless the answer kept under key
// was taken from the same stamp; before is the stamp taken before run, so
// a file changed while git ran makes the next call run git again. A
// failed run keeps nothing.
//
// disk ("" = memory only; statusFileFor, under the lore home) keeps the
// answer across processes too: a one-shot
// command (lore doctor) found nothing in memory and ran git status over the
// whole clone, ~3 s and ~260 MB in git at 1.25M row files, to learn again
// that nothing changed (bug hunt H-385, devco:D-1123). The file holds the
// stamp and the answer; it is read only when memory has none, and used
// only when its stamp is the one taken now, so it is exactly as safe as
// the answer kept in memory. A dry run's ctx (KeepInMemory) reads the
// file but writes none: its answer is kept in memory only (bug hunt H-407,
// devco:D-1144: a --dry-run wrote the file once the clone had settled).
func statusKept(ctx context.Context, key, disk string, in func() stampInput, run func() ([]byte, error)) ([]byte, error) {
	before := stampOf(in(), time.Now())
	keptStatuses.mu.Lock()
	k, ok := keptStatuses.by[key]
	keptStatuses.mu.Unlock()
	if !ok && before.settled {
		if d, found := readStatusFile(disk, key); found {
			k, ok = d, true
		}
	}
	if ok && before.settled && k.stamp == before {
		keptStatuses.mu.Lock()
		keptStatuses.by[key] = k
		keptStatuses.mu.Unlock()
		return k.out, nil
	}
	out, err := run()
	keptStatuses.mu.Lock()
	defer keptStatuses.mu.Unlock()
	delete(keptStatuses.by, key)
	if err != nil || !before.settled {
		return out, err
	}
	// git may refresh the index's stat data while it reads: the index is
	// stamped as status left it, the work tree as it was before git ran, so
	// a file changed while git ran misses next time (devco:D-418: keyed on
	// the index from before, every next call missed)
	if index, ok := indexStampOf(in(), time.Now()); ok {
		k := keptStatus{stamp: treeStamp{tree: before.tree, index: index, settled: true}, out: out}
		keptStatuses.by[key] = k
		if !KeepInMemory(ctx) {
			writeStatusFile(disk, key, k)
		}
	}
	return out, nil
}

// statusFileFormat is the layout of a statusFile: bump it when it or the
// stamp's sum changes.
const statusFileFormat = 1

// statusFileMax is the largest answer kept on disk (a clone with a
// million changed files is not worth keeping).
const statusFileMax = 1 << 20

// statusFile is one kept status answer on disk.
type statusFile struct {
	Format      int
	Key         string
	Tree, Index uint64
	Out         []byte
}

// statusFileSuffix names the kept status beside the lore home's copy of a
// clone's saved replay: <home>/cache/authority/<clone>-<hash>.gob.status.
const statusFileSuffix = ".status"

// statusFileFor is where the clone at dir keeps its git status answer:
// under the lore home's cache for every clone, lore's own too, so a read
// never writes into a clone (the read guards compare every clone file);
// "" when the home is not known (the answer stays in memory).
func statusFileFor(dir, home string) string {
	if p := authorityFileFor(dir, home, true); p != "" {
		return p + statusFileSuffix
	}
	return ""
}

// statusFilePath is where HandChanges keeps this clone's status answer
// ("" = memory only).
func (b *Backend) statusFilePath() string { return b.statusAt }

// readStatusFile is the answer kept in p under key.
func readStatusFile(p, key string) (keptStatus, bool) {
	if p == "" {
		return keptStatus{}, false
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return keptStatus{}, false
	}
	var f statusFile
	if gob.NewDecoder(bytes.NewReader(raw)).Decode(&f) != nil || f.Format != statusFileFormat || f.Key != key {
		return keptStatus{}, false
	}
	return keptStatus{stamp: treeStamp{tree: f.Tree, index: f.Index, settled: true}, out: f.Out}, true
}

// writeStatusFile keeps k under key in p (written whole, then renamed; a
// failure only costs the next command a git status).
func writeStatusFile(p, key string, k keptStatus) {
	if p == "" || len(k.out) > statusFileMax {
		return
	}
	var buf bytes.Buffer
	if gob.NewEncoder(&buf).Encode(statusFile{Format: statusFileFormat, Key: key, Tree: k.stamp.tree, Index: k.stamp.index, Out: k.out}) != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(p), authorityDirMode) != nil {
		return
	}
	writeBytesAtomic(p, buf.Bytes())
}

// statusFiles are the single files a status of b depends on beside the
// walked folders: the index first, then the repository's info/exclude and
// the user's global ignore file (found once per Backend; none when git
// cannot say, and then nothing is kept).
func (b *Backend) statusFiles(ctx context.Context) []string {
	b.statusFilesOnce.Do(func() {
		out, err := b.git.run(ctx, call{dir: b.work, args: []string{"rev-parse", "--path-format=absolute", "--git-path", "index", "--git-path", "info/exclude"}})
		if err != nil {
			return
		}
		files := strings.Split(trimmed(out), "\n")
		if len(files) != 2 {
			return
		}
		if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
			files = append(files, filepath.Join(xdg, "git", "ignore"))
		} else if home, herr := os.UserHomeDir(); herr == nil {
			files = append(files, filepath.Join(home, ".config", "git", "ignore"))
		}
		b.statusFilesList = files
	})
	return b.statusFilesList
}

// cloneStatusStamp is the stamp input of a store clone's whole status
// (HandChanges): every file of the clone.
func (b *Backend) cloneStatusStamp(ctx context.Context) stampInput {
	in := b.statusStampInput(ctx)
	in.roots = []string{b.work}
	return in
}

// statusStampInput is the part of every status stamp: the index, the
// ignore files beside the work tree, HEAD and this process's writes.
func (b *Backend) statusStampInput(ctx context.Context) stampInput {
	in := stampInput{gen: rowfs.WriteGeneration()}
	if files := b.statusFiles(ctx); len(files) > 0 {
		in.index, in.files = files[0], slices.Clone(files[1:])
	}
	if head, err := b.head(ctx); err == nil {
		in.head = head
	} else {
		in.index = "" // HEAD unknown: nothing is kept
	}
	return in
}

// repoStatusStamp is the stamp input of the code repo's data folder status
// (repoStatus): the data folder, and the .gitignore of every folder from
// it up to the file system's root (git reads those up to the repo's top;
// one more above it only costs a stat).
func (b *Backend) repoStatusStamp(ctx context.Context) stampInput {
	in := b.statusStampInput(ctx)
	data := filepath.Join(b.work, filepath.FromSlash(b.folder.DataPath()))
	for d := data; ; d = filepath.Dir(d) {
		in.files = append(in.files, filepath.Join(d, ".gitignore"))
		if d == filepath.Dir(d) {
			break
		}
	}
	in.roots = []string{data}
	return in
}
