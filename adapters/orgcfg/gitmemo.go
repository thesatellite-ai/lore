package orgcfg

// gitmemo.go — answers this package's git reads give again without a git
// process (devco T-3).
//
// Every write in an org repo resolves the org's links (OrgResolution):
// for each store clone it resolved the branch tip, listed the tree and
// read every folder's _meta.json and lore-org.yaml at that tip, ~60 git
// processes per write. A task import of 650 rows ran them 650 times
// (over a minute of process starts). Two memos, both safe across a run:
//
//	immutable reads   `cat-file blob <commit>:<path>` and `ls-tree … <commit>`
//	                  name fixed content when <commit> is a full object id
//	branch tips       kept with what the local and tracking refs hold (read
//	                  from git's ref files): the tip, and the merge-base that
//	                  picks it, are a function of those two ids
//
// devco:D-1128 (bug hunt H-390): the org file and roster reads of every
// command (suggestionAt, the admin check's `git grep` of the roster) named
// fixed content too, `cat-file -e`, `cat-file blob <blob id>`, `rev-parse
// <commit>:<path>` and `grep … <commit> -- <paths>`, and ran ~7 git
// processes each time, 5 times in one lore sync. They are immutable reads
// now; a `git grep` that matched nothing (exit 1) is kept as that answer.

import (
	"errors"
	"os/exec"
	"slices"
	"strings"
	"sync"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/gitfast"
)

// gitMemoMaxBytes bounds the answer bytes runs keeps: every commit makes
// new immutable reads, so a long-lived process (the local read server,
// devco:D-845) would otherwise keep every answer it ever read. Past it the
// memo starts over (an import of a few hundred rows stays far below it).
const gitMemoMaxBytes = 8 << 20

// gitMemoMaxAnswer is the largest answer the memo keeps. Why (bug hunt
// H-277, devco:D-1015): the bound was checked before the answer went in,
// so an answer bigger than the whole bound (a recursive ls-tree of a
// 100k-commit store is 8.5 MB, ten times that at 1M) cleared the memo and
// then stayed in it for the rest of the run.
const gitMemoMaxAnswer = gitMemoMaxBytes / 4

// gitMemo holds the memoised answers of this process.
var gitMemo = struct {
	mu    sync.Mutex
	runs  map[string]string  // immutable read argv -> stdout
	bytes int                // key and answer bytes held in runs
	tips  map[string]tipMemo // dir NUL branch -> tip
	// none are immutable `git grep` reads that matched nothing (exit 1)
	none map[string]error
}{runs: map[string]string{}, tips: map[string]tipMemo{}, none: map[string]error{}}

// tipMemo is a branch tip with the ref-file fingerprint it was read under.
type tipMemo struct {
	fp, tip string
	ok      bool
}

// immutableRead reports whether args (as given to gitRun) only read
// content named by a full object id, so the answer can never change.
func immutableRead(args []string) bool {
	if len(args) < 4 || args[0] != "-C" {
		return false
	}
	cmd, rest := args[2], args[3:]
	last := rest[len(rest)-1]
	switch cmd {
	case "cat-file":
		// `cat-file blob <commit>:<path>` or `cat-file blob <blob id>`;
		// `cat-file -e <commit>:<path>` (kept when the file is there)
		if len(rest) != 2 || (rest[0] != "blob" && rest[0] != "-e") {
			return false
		}
		return fixedName(last, rest[0] == "blob")
	case "rev-parse":
		// `rev-parse [--verify --quiet] <commit>:<path>`
		if len(rest) != 1 && !(len(rest) == 3 && rest[0] == "--verify" && rest[1] == "--quiet") {
			return false
		}
		return fixedName(last, false)
	case "grep":
		// `grep <flags> <commit> -- <paths>`: no option reads a file of
		// the work tree or the index once a commit is named
		i := slices.Index(rest, "--")
		return i > 0 && fullOID(rest[i-1]) && !slices.Contains(rest[:i], "--untracked") && !slices.Contains(rest[:i], "--cached")
	case "ls-tree":
		// `ls-tree … <commit>`, or `ls-tree … <commit> -- <paths>` (the
		// folders' markers, listed by every links read: devco:D-1112)
		if i := slices.Index(rest, "--"); i > 0 {
			return fullOID(rest[i-1])
		}
		return fullOID(last)
	}
	return false
}

// fixedName reports whether name names fixed content: "<commit>:<path>"
// with a full commit id, or (bare) a full object id itself.
func fixedName(name string, bare bool) bool {
	rev, p, ok := strings.Cut(name, ":")
	if !ok {
		return bare && fullOID(name)
	}
	return fullOID(rev) && p != ""
}

// fullOID reports whether s is a full sha1 or sha256 object id.
func fullOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	return strings.Trim(s, "0123456789abcdef") == ""
}

// memoKey is the memo key of argv.
func memoKey(args []string) string { return strings.Join(args, "\x00") }

// memoRun returns a memoised answer of args (ok=false: not held).
func memoRun(args []string) (string, bool) {
	gitMemo.mu.Lock()
	defer gitMemo.mu.Unlock()
	out, ok := gitMemo.runs[memoKey(args)]
	return out, ok
}

// keepRun memoises a successful immutable read.
func keepRun(args []string, out string) {
	gitMemo.mu.Lock()
	defer gitMemo.mu.Unlock()
	key := memoKey(args)
	if _, ok := gitMemo.runs[key]; ok {
		return
	}
	if len(key)+len(out) > gitMemoMaxAnswer {
		// one answer this big (a whole-store ls-tree -r) would be kept past
		// the bound, for the rest of the run (bug hunt H-277, devco:D-1015)
		return
	}
	if gitMemo.bytes+len(key)+len(out) > gitMemoMaxBytes {
		clear(gitMemo.runs)
		gitMemo.bytes = 0
	}
	gitMemo.runs[key] = out
	gitMemo.bytes += len(key) + len(out)
}

// refFingerprint is what branch's two refs (local and tracking) hold in
// the clone at dir, read from git's ref files (gitbackend.RefFromFiles):
// the tip is a pure function of them. "" when the files cannot answer
// (never memoised).
func refFingerprint(dir, branch string) string {
	local, ok := gitbackend.RefFromFiles(dir, "refs/heads/"+branch)
	if !ok {
		return ""
	}
	track, ok := gitbackend.RefFromFiles(dir, "refs/remotes/"+remoteName+"/"+branch)
	if !ok {
		return ""
	}
	return local + ":" + track
}

// memoTip returns the memoised tip of branch in dir while its ref files are
// unchanged.
func memoTip(dir, branch, fp string) (tipMemo, bool) {
	if fp == "" {
		return tipMemo{}, false
	}
	gitMemo.mu.Lock()
	defer gitMemo.mu.Unlock()
	t, ok := gitMemo.tips[dir+"\x00"+branch]
	return t, ok && t.fp == fp
}

// keepTip memoises branch's tip in dir under fingerprint fp.
func keepTip(dir, branch, fp, tip string, ok bool) {
	if fp == "" {
		return
	}
	gitMemo.mu.Lock()
	defer gitMemo.mu.Unlock()
	gitMemo.tips[dir+"\x00"+branch] = tipMemo{fp: fp, tip: tip, ok: ok}
}

// memoNone returns the kept "matched nothing" answer of an immutable
// `git grep` (ok=false: not held).
func memoNone(args []string) (error, bool) {
	gitMemo.mu.Lock()
	defer gitMemo.mu.Unlock()
	err, ok := gitMemo.none[memoKey(args)]
	return err, ok
}

// keepNone keeps err, the exit-1 "matched nothing" of an immutable `git
// grep`: the content it searched never changes. Bounded like runs.
func keepNone(args []string, err error) {
	if len(args) < 3 || args[2] != "grep" || !exitedWith(err, 1) {
		return
	}
	gitMemo.mu.Lock()
	defer gitMemo.mu.Unlock()
	if len(gitMemo.none) > gitMemoMaxBytes/1024 {
		clear(gitMemo.none)
	}
	gitMemo.none[memoKey(args)] = err
}

// exitedWith reports whether err is git's exit with status code, run as a
// process or answered by gitfast.
func exitedWith(err error, code int) bool {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode() == code
	}
	var fe *gitfast.ExitError
	return errors.As(err, &fe) && fe.Code == code
}
