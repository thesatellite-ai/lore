package git

// writerscan.go — lore doctor's author_actor counts, kept between runs
// (bug hunt H-385, devco:D-1123).
//
// OrphanWriters needs two things of the clone's HEAD: which actors have a
// row (any folder) and which actors the other rows name as creator or
// last writer. Read whole, that is `git ls-tree -r` of every path and one
// `git grep` over every row file: at 1M commits (1.25M row files) ~25 s
// of every lore doctor and ~730 MB in git itself, though a doctor usually
// runs with a HEAD that moved by a few rows since the last one.
// OrphanWritersKept keeps, per clone, the HEAD it read with the count of
// row files naming each writer and of actor row files per actor:
//
//	HEAD == kept HEAD        ─▶ the kept counts, no git read
//	HEAD moved, few changes  ─▶ git diff-tree <kept> <HEAD>: each changed
//	                            row file's old version is taken off the
//	                            counts and its new version added
//	no kept file, a partial  ─▶ the whole read (ls-tree + grep), counts
//	clone, many changes or       written for the next run; what this
//	the kept HEAD is gone        process's full reads of folders at HEAD
//	                             already counted is not grepped again
//	                             (writertap.go, devco:D-1134)
//
// Exact by construction: a count is "row files at HEAD naming the writer",
// and every row file that differs between two trees is in their diff. The
// file is a cache: unreadable or of another format it is passed over and
// written again.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"

	"github.com/thesatellite-ai/lore/model/errs"
)

// WriterScanCacheDir is the folder under the lore home's cache that keeps
// one OrphanWritersKept file per store clone.
const WriterScanCacheDir = "writerscan"

// writerScanFormat is the layout and the rules of a writerScanFile (what a
// writer field is: writerGrep; what a row file is: isRowFile): bump it when
// either changes, so counts kept by old rules are passed over.
const writerScanFormat = 1

// writerScanMaxChanges is the most changed paths a kept count is brought
// up to date with; past it the whole HEAD is read again (one grep reads
// every row faster than a cat-file of that many old and new versions).
var writerScanMaxChanges = 50_000 // a var for the test of the fallback

// writerScanFile is what OrphanWritersKept keeps for one clone.
type writerScanFile struct {
	Format int
	// Commit is the HEAD the counts are of
	Commit string
	// Writers counts, per actor id, the row files (outside the actors
	// table) naming it as creator or last writer
	Writers map[string]int
	// Actors counts, per actor id, its actors row files (one per folder
	// that holds it)
	Actors map[string]int
}

// writerScanFull counts the whole reads of HEAD (ls-tree + grep), for the
// tests: a run with the kept HEAD current must not add one.
var writerScanFull atomic.Int64

// writerScanBlobs counts the row versions writerCountsMoved read, for the
// tests: a run with the kept HEAD current must read none.
var writerScanBlobs atomic.Int64

// writerRe is writerGrep for a row file's content in Go: POSIX
// leftmost-longest like git grep -E, never across a line (the pattern has
// no newline in it).
var writerRe = regexp.MustCompilePOSIX(writerGrep)

// WriterScanFile is where OrphanWritersKept keeps the counts of the clone
// dir under the lore home home ("" when home is ""): in the home's cache,
// never in the clone (devco:D-812).
func WriterScanFile(home, dir string) string {
	return keptFileFor(home, WriterScanCacheDir, dir)
}

// writerOfMatch is the actor id at the end of one writer-field match
// (`"created_by": "act_x"` ─▶ act_x), as OrphanWriters reads git grep's.
func writerOfMatch(match []byte) string {
	return strings.Trim(string(match[bytes.LastIndexByte(match, ':')+1:]), ` "`)
}

// writerMark is in every match of writerGrep (each field name ends in or
// holds "_by").
var writerMark = []byte("_by")

// writersIn is every distinct actor a row file's content names in a writer
// field. None for a file with a NUL byte: git grep reads it as binary and
// prints no match of it. The pattern runs only on the lines that hold
// writerMark: a match never spans a line, so it finds what one run over the
// whole content finds, about ten times faster (it runs on every row file
// of a store a cold lore doctor reads, devco:D-1134).
func writersIn(content []byte) []string {
	if bytes.IndexByte(content, 0) >= 0 {
		return nil
	}
	var ids []string
	for rest := content; ; {
		i := bytes.Index(rest, writerMark)
		if i < 0 {
			return ids
		}
		start := bytes.LastIndexByte(rest[:i], '\n') + 1
		end := len(rest)
		if n := bytes.IndexByte(rest[i:], '\n'); n >= 0 {
			end = i + n
		}
		for _, m := range writerRe.FindAll(rest[start:end], -1) {
			id := writerOfMatch(m)
			if !containsString(ids, id) {
				ids = append(ids, id)
			}
		}
		if end == len(rest) {
			return ids
		}
		rest = rest[end+1:]
	}
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// actorOfPath is the actor id of an actors row file path.
func actorOfPath(p string) string {
	return strings.TrimSuffix(p[strings.LastIndex(p, "/")+1:], ".json")
}

// writerCounts is the writer and actor counts of the clone at commit h,
// kept in the file keep ("" keeps nothing: the whole read).
func (b *Backend) writerCounts(ctx context.Context, h, keep string) (*writerScanFile, error) {
	k := readWriterScan(keep)
	if KeepInMemory(ctx) {
		keep = "" // a dry run reads the kept scan and writes none (devco:D-1144)
	}
	if k != nil && k.Commit == h {
		return k, nil
	}
	if k != nil && !partialCloneAt(b.work) { // a partial clone would fetch every old version it lacks
		if ok, err := b.writerCountsMoved(ctx, k, h); err != nil {
			return nil, err
		} else if ok {
			writeWriterScan(keep, k)
			return k, nil
		}
	}
	// the full reads this process made at h counted most rows already
	// (writertap.go, devco:D-1134)
	f, ok, err := b.writerCountsTapped(ctx, h)
	if err != nil {
		return nil, err
	}
	if !ok {
		if f, err = b.writerCountsWhole(ctx, h); err != nil {
			return nil, err
		}
	}
	writeWriterScan(keep, f)
	return f, nil
}

// writerCountsMoved brings k from k.Commit to h through their tree diff.
// false (and k untouched) when the diff cannot be read (the kept commit
// is gone: a rewrite, a reclone) or is too big to be worth it.
func (b *Backend) writerCountsMoved(ctx context.Context, k *writerScanFile, h string) (bool, error) {
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"diff-tree", "-r", "-z", "--no-renames", "--no-commit-id", k.Commit, h}})
	if err != nil {
		return false, nil
	}
	parts := splitZ(out)
	if len(parts)/2 > writerScanMaxChanges {
		return false, nil
	}
	type change struct{ path, old, new string }
	var rows []change
	var names []string
	actors := map[string]int{}
	for i := 0; i+1 < len(parts); i += 2 {
		// ":<mode> <mode> <old> <new> <status>" then the path
		f := strings.Fields(strings.TrimPrefix(parts[i], ":"))
		p := parts[i+1]
		if len(f) < 5 || !isRowFile(p) {
			continue
		}
		old, nw := f[2], f[3]
		if old == zeroOID || !strings.HasPrefix(f[0], "100") {
			old = "" // absent before, or not a file (a link, a submodule): git grep reads files only
		}
		if nw == zeroOID || !strings.HasPrefix(f[1], "100") {
			nw = ""
		}
		if tableOfPath(p) == actorsTable {
			id := actorOfPath(p)
			if old != "" {
				actors[id]--
			}
			if nw != "" {
				actors[id]++
			}
			continue
		}
		rows = append(rows, change{p, old, nw})
		for _, n := range []string{old, nw} {
			if n != "" {
				names = append(names, n)
			}
		}
	}
	blobs, err := b.readBlobs(ctx, names)
	if err != nil {
		return false, err
	}
	writerScanBlobs.Add(int64(len(names)))
	for _, c := range rows {
		if c.old != "" {
			for _, id := range writersIn(blobs[c.old]) {
				k.Writers[id]--
			}
		}
		if c.new != "" {
			for _, id := range writersIn(blobs[c.new]) {
				k.Writers[id]++
			}
		}
	}
	for id, d := range actors {
		k.Actors[id] += d
	}
	dropZero(k.Writers)
	dropZero(k.Actors)
	k.Commit = h
	return true, nil
}

// dropZero removes the ids no row names any more.
func dropZero(m map[string]int) {
	for id, n := range m {
		if n <= 0 {
			delete(m, id)
		}
	}
}

// writerCountsWhole reads every row file at h: its actors rows (ls-tree)
// and its writer fields (one git grep, read as a stream).
func (b *Backend) writerCountsWhole(ctx context.Context, h string) (*writerScanFile, error) {
	writerScanFull.Add(1)
	return b.writerCountsGrep(ctx, h, []string{"*.json"})
}

// writerGrepSpecs is how many pathspecs one git grep of
// writerCountsGrep takes (a store of many folders gives thousands).
const writerGrepSpecs = 1000

// writerCountsGrep is the actors rows of h and the writer fields of its
// row files under pathspecs (none: no grep), which name each row file at
// most once (writerCountsTapped's entries beside its taps).
func (b *Backend) writerCountsGrep(ctx context.Context, h string, pathspecs []string) (*writerScanFile, error) {
	f := &writerScanFile{Format: writerScanFormat, Commit: h, Writers: map[string]int{}}
	actors, err := b.actorFilesAt(ctx, h)
	if err != nil {
		return nil, err
	}
	f.Actors = actors
	// each match is "<commit>:<path>\0<match>", one per line; a row names
	// a writer in up to four fields, counted once (a row's matches are
	// printed together)
	last, seen := "", []string{}
	for len(pathspecs) > 0 {
		n := min(len(pathspecs), writerGrepSpecs)
		if err := b.writerGrepRun(ctx, h, pathspecs[:n], f, &last, &seen); err != nil {
			return nil, err
		}
		pathspecs = pathspecs[n:]
	}
	return f, nil
}

// writerGrepRun is one git grep of writerCountsGrep, counted into f.
func (b *Backend) writerGrepRun(ctx context.Context, h string, pathspecs []string, f *writerScanFile, lastp *string, seenp *[]string) error {
	last, seen := *lastp, *seenp
	defer func() { *lastp, *seenp = last, seen }()
	args := append([]string{"grep", "-z", "-o", "-E", "-e", writerGrep, h, "--"}, pathspecs...)
	err := b.git.stream(ctx, call{dir: b.work, args: args}, '\n', func(line []byte) error {
		name, match, ok := bytes.Cut(line, []byte{0})
		p := strings.TrimPrefix(string(name), h+":")
		if !ok || !isRowFile(p) || tableOfPath(p) == actorsTable {
			return nil
		}
		if p != last {
			last, seen = p, seen[:0]
		}
		id := writerOfMatch(match)
		if !containsString(seen, id) {
			seen = append(seen, id)
			f.Writers[id]++
		}
		return nil
	})
	if err != nil {
		if code, ran := exitCode(err); !ran || code != 1 { // 1: git grep found no match
			return errs.Wrap(errs.Internal, "git: read the store's writers", err)
		}
	}
	return nil
}

// actorFilesAt counts, per actor id, the actors row files in commit's
// tree (one per folder that holds it). Only the actors folders are listed:
// the folders first (ls-tree -d prints no row path), then their files
// (ls-tree takes no glob). Why (bug hunt H-385, devco:D-1123): a recursive
// ls-tree printed every row path of the store, ~100 MB held at 1.25M rows.
func (b *Backend) actorFilesAt(ctx context.Context, commit string) (map[string]int, error) {
	files := map[string]int{}
	var dirs []string
	err := b.git.stream(ctx, call{dir: b.work, args: []string{"ls-tree", "-r", "-d", "-z", "--name-only", commit}}, 0, func(p []byte) error {
		if s := string(p); path.Base(s) == actorsTable && strings.Contains(s, "/") {
			dirs = append(dirs, s+"/")
		}
		return nil
	})
	if err == nil && len(dirs) > 0 {
		err = b.git.stream(ctx, call{dir: b.work, args: append([]string{"ls-tree", "-z", "--name-only", commit, "--"}, dirs...)}, 0, func(p []byte) error {
			if s := string(p); isRowFile(s) && tableOfPath(s) == actorsTable {
				files[actorOfPath(s)]++
			}
			return nil
		})
	}
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: list the store's actors", err)
	}
	return files, nil
}

// readWriterScan is the kept counts in p (nil: none, unreadable or of
// another format).
func readWriterScan(p string) *writerScanFile {
	if p == "" {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var f writerScanFile
	if gob.NewDecoder(bytes.NewReader(raw)).Decode(&f) != nil || f.Format != writerScanFormat || f.Commit == "" {
		return nil
	}
	if f.Writers == nil {
		f.Writers = map[string]int{}
	}
	if f.Actors == nil {
		f.Actors = map[string]int{}
	}
	return &f
}

// writeWriterScan keeps f in the file p (written whole, then renamed; a
// failure only costs the next run the whole read).
func writeWriterScan(p string, f *writerScanFile) {
	if p == "" {
		return
	}
	var buf bytes.Buffer
	if gob.NewEncoder(&buf).Encode(f) != nil {
		return
	}
	writeKeptFile(p, buf.Bytes())
}

// keptFileFor is the file under <home>/cache/<sub> that keeps a doctor
// count for the git directory dir ("" when home is ""):
// <folder>-<hash of its path>.gob.
func keptFileFor(home, sub, dir string) string {
	if home == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	return filepath.Join(home, homeCacheDir, sub, filepath.Base(abs)+"-"+hex.EncodeToString(sum[:authorityHashLen])+".gob")
}

// writeKeptFile writes raw to p through a temp file and a rename, so a
// concurrent reader sees the old file or the new one, never a part.
func writeKeptFile(p string, raw []byte) {
	if os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), filepath.Base(p)+".tmp-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(raw)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), p) != nil {
		_ = os.Remove(tmp.Name()) // the temp file only: the kept file stays as it was
	}
}
