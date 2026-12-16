package wire

// leak_rowcache.go — the leak check's index rows, kept between commands
// (devco:D-1105, hunt H-369).
//
// Why: every `lore check leaks` (the pre-commit hook, and the commit-msg
// hook even for a one-line message) listed every core table of every
// internal store, which reads and decodes every row file of the store
// clones, and normalised every row's text again. In a client repo linked
// to a team store of ~10k rows that was minutes per call on a laptop, so
// every commit took two of them. The rows only change when a store does,
// so they are built once per store version and read back from one file.
//
// The key holds everything the rows are built from: lore's index format
// and binary, whether the repo is a client repo, the stores the check
// leaves out (shared, without metadata), and per attached store its name,
// id, folder, class and version. A store's version is its clone's HEAD
// commit plus every file `git status` lists in it with its size and
// modification time, so a row written, pulled, hand-edited or deleted
// rebuilds the rows. A store that is not a git clone, or a read that lays
// an open stage over the store, is never cached: it is read as before.
//
// The file is written through a temporary file and a rename, so two hooks
// running at once never read half a file; one that cannot be read or
// decoded is a miss, never an error.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/store"
)

// leakRowsCacheDir is the folder under the lore home's cache that holds
// the cached leak index rows, one file per scope: the repo checked, and
// the stores its check reads and how.
const leakRowsCacheDir = "leakindex"

// leakRowsKeep is how many scope files the folder keeps; writing one more
// removes the least recently written, so the folder never grows past it.
const leakRowsKeep = 16 // homelayout.go names the number

// leakRowsFormat is the layout of a cached file and of the rows in it;
// raise it whenever leakIndexRows, leakRosterRows or leakcheck.IndexRow
// change what they hold, so an old file is never read as a new one.
const leakRowsFormat = 1

// leakRowsFile is one cached file: the key it was built for and the rows.
type leakRowsFile struct {
	Format int
	Key    string
	Rows   []leakcheck.IndexRow
}

// leakRowsCached is leakRowsFrom read through the on-disk cache: the rows
// of the last call when no attached store changed since, else built again
// and kept for the next call.
func (a *App) leakRowsCached(ctx context.Context, client bool, expected []store.Source, shared, noMeta map[store.Source]bool) ([]leakcheck.IndexRow, error) {
	key, ok := a.leakRowsKey(ctx, client, expected, shared, noMeta)
	if !ok {
		return leakRowsFrom(ctx, a, client, expected, shared, noMeta)
	}
	path := a.leakRowsCachePath(key)
	if rows, hit := readLeakRowsFile(path, key.full); hit {
		return rows, nil
	}
	rows, err := leakRowsFrom(ctx, a, client, expected, shared, noMeta)
	if err != nil {
		return nil, err
	}
	leakcheck.PrepareWindows(rows) // kept with the rows: the next call never normalises their text again
	writeLeakRowsFile(path, key.full, rows)
	return rows, nil
}

// leakRowsKeyed is a cache key: scope names the file (the repo, its
// choices and the set of stores, without their versions; two repos never
// overwrite each other's file), full is checked against the file's own key
// (scope plus every store's version).
type leakRowsKeyed struct {
	scope string
	full  string
}

// leakRowsKey is the cache key of a leakRowsFrom call; ok is false when
// the call must not be cached (a store that is not a git clone, an
// expected store that is not attached, a read over an open stage, or a
// state that cannot be read).
func (a *App) leakRowsKey(ctx context.Context, client bool, expected []store.Source, shared, noMeta map[store.Source]bool) (leakRowsKeyed, bool) {
	if engine.ReadsStage(ctx) {
		return leakRowsKeyed{}, false
	}
	idents, err := a.StoreIdentities(ctx)
	if err != nil {
		return leakRowsKeyed{}, false
	}
	attached := make(map[store.Source]bool, len(idents))
	for _, si := range idents {
		attached[si.Name] = true
	}
	for _, name := range expected {
		if !attached[name] {
			return leakRowsKeyed{}, false // leakRowsFrom refuses it
		}
	}
	var scope strings.Builder
	scope.WriteString("repo " + a.projectDir() + "\nclient " + strconv.FormatBool(client) + "\n")
	versions := map[string]string{} // clone folder -> its version, read once per clone
	var full strings.Builder
	full.WriteString("format " + strconv.Itoa(leakRowsFormat) + "\nbinary " + a.opts.Version + " " + executableStamp() + "\n")
	for _, si := range idents {
		class, err := a.StoreClass(ctx, si.Name)
		if err != nil {
			return leakRowsKeyed{}, false
		}
		dir, branch, folder, isGit := a.storeClone(ctx, si.Name)
		if !isGit {
			return leakRowsKeyed{}, false
		}
		v, seen := versions[dir]
		if !seen {
			if v, ok := cloneVersion(ctx, dir); ok {
				versions[dir] = v
			} else {
				return leakRowsKeyed{}, false
			}
			v = versions[dir]
		}
		scope.WriteString("store " + string(si.Name) + " " + si.ID + " " + si.Folder + " " + strconv.FormatBool(si.Shareable) +
			" " + string(class) + " " + dir + " " + branch + " " + folder +
			" shared=" + strconv.FormatBool(shared[si.Name]) + " nometa=" + strconv.FormatBool(noMeta[si.Name]) + "\n")
		full.WriteString(dir + " " + v + "\n")
	}
	full.WriteString("repo " + repoDataStamp(a.projectDir()) + "\n")
	s := scope.String()
	return leakRowsKeyed{scope: hashHex(s), full: hashHex(s + full.String())}, true
}

// cloneVersion is the version of the git clone at dir: its HEAD commit and
// every path `git status` lists (changed, staged, untracked) with its size
// and modification time, hashed. ok is false when git cannot answer.
func cloneVersion(ctx context.Context, dir string) (string, bool) {
	head, err := gitRun{dir: dir, args: []string{"rev-parse", "--verify", "-q", "HEAD"}}.output(ctx)
	if err != nil {
		return "", false
	}
	st, err := gitRun{dir: dir, args: []string{"--no-optional-locks", "-c", "core.quotePath=false", "status", "--porcelain=v1", "-z",
		"--untracked-files=all", "--no-renames", "--ignore-submodules=all"}}.output(ctx)
	if err != nil {
		return "", false
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(string(head)) + "\n")
	for _, ent := range bytes.Split(st, []byte{0}) {
		if len(ent) < 4 {
			continue
		}
		p := string(ent[3:])
		b.WriteString(string(ent) + " " + fileStamp(filepath.Join(dir, filepath.FromSlash(p))) + "\n")
	}
	return hashHex(b.String()), true
}

// fileStamp is a file's size and modification time ("-" when it is gone),
// so a file edited twice without a commit between still changes the key.
func fileStamp(path string) string {
	fi, err := os.Lstat(path)
	if err != nil {
		return "-"
	}
	return strconv.FormatInt(fi.Size(), 10) + "@" + strconv.FormatInt(fi.ModTime().UnixNano(), 10)
}

// executableStamp names the running binary by size and modification time:
// a rebuilt development binary (whose version stays "dev") never reads
// rows an older build cached.
func executableStamp() string {
	exe, err := os.Executable()
	if err != nil {
		return "?"
	}
	return fileStamp(exe)
}

// hashHex is the hex sha256 of s.
func hashHex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// leakRowsCachePath is the cached file of a key's scope.
func (a *App) leakRowsCachePath(k leakRowsKeyed) string {
	return filepath.Join(a.opts.Home, cacheDir, leakRowsCacheDir, k.scope[:32]+".gob")
}

// readLeakRowsFile reads the rows cached at path for key; hit is false for
// a missing, unreadable, older or other-key file.
func readLeakRowsFile(path, key string) ([]leakcheck.IndexRow, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var f leakRowsFile
	if err := gob.NewDecoder(bytes.NewReader(b)).Decode(&f); err != nil || f.Format != leakRowsFormat || f.Key != key {
		return nil, false
	}
	return f.Rows, true
}

// writeLeakRowsFile keeps rows for key at path. Best effort: a cache that
// cannot be written only makes the next call build the rows again.
func writeLeakRowsFile(path, key string, rows []leakcheck.IndexRow) {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(leakRowsFile{Format: leakRowsFormat, Key: key, Rows: rows}); err != nil {
		return
	}
	if writeFileAtomic(path, buf.Bytes(), 0o600) == nil { // best effort, see above
		pruneLeakRowsFiles(filepath.Dir(path), leakRowsKeep)
	}
}

// pruneLeakRowsFiles removes the least recently written files of dir past
// keep (a scope no repo checks any more). Best effort.
func pruneLeakRowsFiles(dir string, keep int) {
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) <= keep {
		return
	}
	type aged struct {
		path string
		at   int64
	}
	var files []aged
	for _, e := range ents {
		fi, err := e.Info()
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if strings.HasPrefix(e.Name(), ".") {
			if time.Since(fi.ModTime()) > time.Hour {
				_ = os.Remove(filepath.Join(dir, e.Name())) // a temporary file a stopped lore left
			}
			continue // another lore may be writing it now
		}
		files = append(files, aged{filepath.Join(dir, e.Name()), fi.ModTime().UnixNano()})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].at > files[j].at })
	for _, f := range files[min(keep, len(files)):] {
		_ = os.Remove(f.path) // best effort: a file another lore holds open goes next time
	}
}

// repoDataStamp names every file of the repo's own .lore/data by path,
// size and modification time: a store's listing hides a row the repo holds
// a newer copy of (engine staleCopyOf), so a change there changes the key.
func repoDataStamp(top string) string {
	if top == "" {
		return ""
	}
	var lines []string
	root := filepath.Join(top, ".lore", "data")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error { // best effort: a missing folder stamps empty
		if err != nil || d.IsDir() {
			return nil
		}
		lines = append(lines, p+" "+fileStamp(p))
		return nil
	})
	sort.Strings(lines)
	return hashHex(strings.Join(lines, "\n"))
}
