package git

// reffiles.go — resolve a ref from git's own files, without a git process
// (devco T-3: a store Get resolved HEAD with `git rev-parse` per row, ~20
// processes per imported task).
//
// A loose ref is a file holding the object id; a packed one is a line of
// packed-refs; HEAD is "ref: <name>" or an id. Anything else (a reftable
// repository, a linked worktree, a ref name with odd characters) answers
// ok=false and the caller asks git, as before. A loose ref git is writing
// is replaced by rename, so a read sees the old id or the new one whole.

import (
	"bufio"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// maxSymrefHops bounds HEAD -> branch symbolic ref chains.
const maxSymrefHops = 4

// RefFromFiles resolves ref ("HEAD" or a full refs/… name) in the clone at
// dir from its ref files. ok is false when the files cannot answer for
// sure; oid "" with ok true means the ref does not exist (an unborn branch).
func RefFromFiles(dir, ref string) (oid string, ok bool) {
	gitDir := filepath.Join(dir, ".git")
	if fi, err := os.Stat(gitDir); err != nil || !fi.IsDir() {
		if _, berr := os.Stat(filepath.Join(dir, "HEAD")); berr != nil {
			return "", false // not a plain clone (a linked worktree's .git is a file)
		}
		gitDir = dir // a bare clone
	}
	if _, err := os.Stat(filepath.Join(gitDir, "refs")); err != nil {
		return "", false
	}
	if _, err := os.Stat(filepath.Join(gitDir, "commondir")); err == nil {
		return "", false
	}
	for range maxSymrefHops {
		if ref != "HEAD" && !strings.HasPrefix(ref, "refs/") || strings.Contains(ref, "..") {
			return "", false
		}
		b, err := os.ReadFile(filepath.Join(gitDir, filepath.FromSlash(ref)))
		switch {
		case err == nil:
			s := strings.TrimSpace(string(b))
			if target, sym := strings.CutPrefix(s, "ref: "); sym {
				ref = strings.TrimSpace(target)
				continue
			}
			if isOID(s) {
				return s, true
			}
			return "", false
		case !os.IsNotExist(err):
			return "", false
		}
		if ref == "HEAD" {
			return "", false
		}
		return packedRef(gitDir, ref)
	}
	return "", false
}

// RefsUnderFromFiles lists the refs of the clone at dir under prefixes
// (each a full "refs/…/" name ending in a slash, as `git for-each-ref`
// matches it) from the clone's ref files, by name with the object id each
// names; a loose ref wins over its packed line. ok is false when the files
// cannot answer for sure (a reftable or linked worktree layout, a prefix it
// cannot match, a symbolic ref or an odd line): the caller asks git.
//
// Why (devco:D-1131, bug hunt H-393): every folder of a store clone listed
// its branch layer refs with a `git for-each-ref` of its own; where git
// itself reads, a code branch's first note started one per folder of every
// store (36 on a store of the measured shape A) on top of the reads it
// needs.
func RefsUnderFromFiles(dir string, prefixes ...string) (map[string]string, bool) {
	gitDir, ok := refFilesDir(dir)
	if !ok {
		return nil, false
	}
	for _, p := range prefixes {
		if !strings.HasPrefix(p, "refs/") || !strings.HasSuffix(p, "/") || strings.Contains(p, "..") || strings.ContainsAny(p, "*?[\\") {
			return nil, false
		}
	}
	under := func(name string) bool {
		return slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(name, p) })
	}
	out := map[string]string{}
	for _, p := range prefixes {
		top := filepath.Join(gitDir, filepath.FromSlash(strings.TrimSuffix(p, "/")))
		err := filepath.WalkDir(top, func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir():
				return nil
			case !d.Type().IsRegular():
				return errRefFiles // a symlink or other odd entry: git decides
			case strings.HasSuffix(d.Name(), ".lock"):
				return nil // a ref git is writing: its old value is the loose or packed one
			}
			rel, rerr := filepath.Rel(gitDir, path)
			if rerr != nil {
				return rerr
			}
			b, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			id := strings.TrimSpace(string(b))
			if !isOID(id) {
				return errRefFiles // a symbolic ref or a line git may read otherwise
			}
			out[filepath.ToSlash(rel)] = id
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, false
		}
	}
	b, err := os.ReadFile(filepath.Join(gitDir, "packed-refs"))
	if errors.Is(err, fs.ErrNotExist) {
		return out, true
	}
	if err != nil {
		return nil, false
	}
	for line := range strings.SplitSeq(string(b), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" || line[0] == '#' || line[0] == '^' {
			continue
		}
		id, name, found := strings.Cut(line, " ")
		if !found || !isOID(id) {
			return nil, false
		}
		if _, loose := out[name]; !loose && under(name) {
			out[name] = id
		}
	}
	return out, true
}

// errRefFiles stops a ref file walk the files cannot answer.
var errRefFiles = errors.New("git: the ref files cannot answer")

// refFilesDir is the git folder of the clone at dir (a bare clone's is dir
// itself) when its refs are plain files: ok is false for a linked worktree
// (its .git is a file), a reftable repository or no repository.
func refFilesDir(dir string) (string, bool) {
	gitDir := filepath.Join(dir, ".git")
	if fi, err := os.Stat(gitDir); err != nil || !fi.IsDir() {
		if _, berr := os.Stat(filepath.Join(dir, "HEAD")); berr != nil {
			return "", false
		}
		gitDir = dir
	}
	if fi, err := os.Stat(filepath.Join(gitDir, "refs")); err != nil || !fi.IsDir() {
		return "", false
	}
	for _, other := range []string{"commondir", "reftable"} {
		if _, err := os.Stat(filepath.Join(gitDir, other)); err == nil {
			return "", false
		}
	}
	return gitDir, true
}

// packedRef looks ref up in packed-refs ("" with ok true: not there either).
func packedRef(gitDir, ref string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(gitDir, "packed-refs"))
	if os.IsNotExist(err) {
		return "", true
	}
	if err != nil {
		return "", false
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || line[0] == '#' || line[0] == '^' {
			continue
		}
		id, name, found := strings.Cut(line, " ")
		if found && name == ref {
			if !isOID(id) {
				return "", false
			}
			return id, true
		}
	}
	if sc.Err() != nil {
		return "", false
	}
	return "", true
}

// isOID reports whether s is a full sha1 or sha256 object id.
func isOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return strings.Trim(s, "0123456789abcdef") == ""
}

// NothingToPushFromFiles reports, from git's own files and without a git
// process, that the clone at dir holds no commit its remote lacks: HEAD
// names branch (the clone's checked-out branch when branch is "") and that
// branch's tip is the tip of its remote-tracking ref. false means "not
// known": the caller opens the clone and asks git (Backend.Unpushed), as
// it would without this check.
//
// Why: the post-commit and pre-push hooks push batch-mode stores that hold
// unpushed commits (wire App.FlushBatches). Opening every attached store
// folder to learn that nothing waits cost one full store open per folder
// on every commit: ~125 git processes on a store of 22 folders when git
// itself reads (devco:D-1113, bug hunt H-377).
func NothingToPushFromFiles(dir, branch string) bool {
	head, ok := headBranchFromFiles(dir)
	if !ok || head == "" || (branch != "" && head != branch) {
		return false
	}
	local, ok := RefFromFiles(dir, "refs/heads/"+head)
	if !ok || local == "" {
		return false
	}
	track, ok := RefFromFiles(dir, trackingRefNS+head)
	return ok && track == local
}

// headBranchFromFiles is the branch the clone at dir has checked out, read
// from its HEAD file; ok is false for a detached HEAD or a layout
// RefFromFiles does not read (a bare repo, a linked worktree).
func headBranchFromFiles(dir string) (string, bool) {
	gitDir := filepath.Join(dir, ".git")
	if fi, err := os.Stat(gitDir); err != nil || !fi.IsDir() {
		return "", false
	}
	if _, err := os.Stat(filepath.Join(gitDir, "commondir")); err == nil {
		return "", false
	}
	b, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return "", false
	}
	target, sym := strings.CutPrefix(strings.TrimSpace(string(b)), "ref: refs/heads/")
	if !sym || target == "" || strings.Contains(target, "..") {
		return "", false
	}
	return target, true
}
