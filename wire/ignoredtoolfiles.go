package wire

// ignoredtoolfiles.go — devco:D-1164 (bug hunt H-425): the tool files git
// ignores in a clone, for toolprofile.RepoTargetsIn.Local, so a file that
// exists on one machine only never chooses the targets of the committed
// render (render, directive install and the setup check share it).
//
// Cost (D-418 budgets: a write's render, render and doctor may not start
// another git): a file the index holds is tracked, so never ignored, and
// the index is read in process (gitfast ls-files). Only an untracked file
// asks `git check-ignore`, and git's answer is kept in a memo beside the
// repo's cache under the lore home (never in the repo or its .git), under the size and mtime of every ignore file git
// decides it from (LoreDirIgnoredMemo's key, D-511, plus the .gitignore of
// each folder on the file's own path): until one changes, no later command
// starts git for it.
//
// Flow:
//
//	in the index (gitfast) ─▶ not ignored, no git
//	else key = root + rel + stat of the ignore files
//	     ─▶ this process saw key / the memo holds key ─▶ that answer, no git
//	     ─▶ else git check-ignore; exit 0 or 1 is kept (process + memo)

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/gitfast"
	"github.com/thesatellite-ai/lore/adapters/lorehome"
)

// toolFileIgnoredSeen maps a toolIgnoreKey to whether git ignores the
// path (bool), for this process.
var toolFileIgnoredSeen sync.Map

// toolIgnoreMemo is the suffix of the memo file (beside the repo's cache
// under the lore home), and
// toolIgnoreMemoMax the most answers it keeps (the newest).
const (
	toolIgnoreMemo    = "tool-files-ignored"
	toolIgnoreMemoMax = 64
)

// GitIgnoredIn returns a check that reports whether git ignores rel (a
// slash path from root) in the clone at root. A file git tracks is not
// ignored, and outside a git clone nothing is.
func GitIgnoredIn(ctx context.Context, root string) func(rel string) bool {
	return func(rel string) bool { return toolFileIgnored(ctx, root, rel) }
}

// UncommittedIn returns a check that reports whether rel (a slash path
// from root) is a file only this clone has: git does not track it (it is
// ignored, or untracked). Outside a git clone nothing is.
//
// devco:D-1174 (bug hunt H-435, issue #72): the committed render's targets
// come from committed files only. An untracked AGENTS.md or .cursorrules
// that one machine's tools left in the working tree, not ignored by git,
// chose the targets there: that clone re-rendered .lore/LORE.md for
// another tool, wired AGENTS.md, created .cursor/rules/ and removed the
// committed path-rule files, while a clone without the stray file changed
// nothing. Shared target choices (render, directive install, the setup
// check) ask this instead of GitIgnoredIn.
//
// A file that does not exist is not one (a setup tool whose file the
// repo lacks is named as skipped, not as this clone's own).
func UncommittedIn(ctx context.Context, root string) func(rel string) bool {
	return func(rel string) bool {
		if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			return false
		}
		tracked, inClone := trackedIn(ctx, root, rel)
		return inClone && !tracked
	}
}

// TrackedIn returns a check that reports whether git tracks rel (a slash
// path from root) in the clone at root: a committed file, which render
// never deletes (devco:D-1174).
func TrackedIn(ctx context.Context, root string) func(rel string) bool {
	return func(rel string) bool {
		tracked, _ := trackedIn(ctx, root, rel)
		return tracked
	}
}

// trackedIn reports whether the index of the clone at root holds rel, and
// whether root is a git clone at all (the index read in process when it
// can be, else one git ls-files).
func trackedIn(ctx context.Context, root, rel string) (tracked, inClone bool) {
	args := []string{"ls-files", "-z", "--", rel}
	if rep, ok := gitfast.Try(ctx, root, args, nil, nil); ok {
		if rep.Code != 0 {
			return false, false
		}
		return len(rep.Out) > 0, true
	}
	out, err := gitRun{dir: root, args: []string{"ls-files", "-z", "--", filepath.FromSlash(rel)}}.output(ctx)
	if err != nil {
		return false, false
	}
	return len(out) > 0, true
}

// toolFileIgnored is GitIgnoredIn's answer for one path.
func toolFileIgnored(ctx context.Context, root, rel string) bool {
	if rep, ok := gitfast.Try(ctx, root, []string{"ls-files", "-z", "--", rel}, nil, nil); ok && rep.Code == 0 && len(rep.Out) > 0 {
		return false // in the index: tracked, a committed input
	}
	key := toolIgnoreKey(root, rel)
	if v, ok := toolFileIgnoredSeen.Load(key); ok {
		if ignored, isBool := v.(bool); isBool {
			return ignored
		}
	}
	memo := toolIgnoreMemoFile(root)
	answers := readToolIgnoreMemo(memo)
	if ans, ok := answers[key]; ok {
		ignored := ans == memoIgnored
		toolFileIgnoredSeen.Store(key, ignored)
		return ignored
	}
	_, err := gitRun{dir: root, args: []string{"check-ignore", "-q", "--", filepath.FromSlash(rel)}}.output(ctx)
	ignored := err == nil // exit 0: ignored; 1: not ignored; 128: not a checkout
	if err != nil && !gitSaidNo(err) {
		return ignored // a git that failed otherwise is asked again
	}
	toolFileIgnoredSeen.Store(key, ignored)
	if memo != "" && !git.KeepInMemory(ctx) { // a dry run writes no memo (devco:D-1144)
		writeToolIgnoreMemo(memo, key, ignored)
	}
	return ignored
}

// toolIgnoreKey hashes rel with ignoreInputsKey over the ignore files git
// reads for it: the clone's (localIgnoreInputs) and the .gitignore of each
// folder between root and rel.
func toolIgnoreKey(root, rel string) string {
	inputs := localIgnoreInputs(root)
	for dir := path.Dir(rel); dir != "." && dir != "/"; dir = path.Dir(dir) {
		inputs = append(inputs, filepath.Join(root, filepath.FromSlash(dir), ".gitignore"))
	}
	sum := sha256.Sum256([]byte(ignoreInputsKey(root, inputs) + "\x00" + rel))
	return hex.EncodeToString(sum[:])
}

// toolIgnoreMemoFile is the memo's path for the clone at root: beside the
// repo's cache under the lore home, never in the repo or its .git (a repo
// with no lore files that a store link names is left alone,
// TestJourneyNoLoreRepoUntouched; a read writes nothing into a repo, as
// privateMemoPath in wire/host). Only where that cache already exists: a
// check from code that never opened the repo through lore (a unit test, a
// helper) creates nothing in a lore home (the gate's home guard fails a
// step that changed the account's own ~/.lore). "" otherwise: nothing is
// kept and git answers each process once.
func toolIgnoreMemoFile(root string) string {
	h, err := lorehome.Resolve()
	if err != nil || h.Dir == "" {
		return ""
	}
	cache := RepoCachePath(h.Dir, root)
	if _, err := os.Stat(cache); err != nil {
		return ""
	}
	return cache + "." + toolIgnoreMemo
}

// readToolIgnoreMemo reads the memo's "<key> <answer>" lines, oldest
// first; a missing or unreadable memo is empty (git is asked again).
func readToolIgnoreMemo(file string) map[string]string {
	out := map[string]string{}
	if file == "" {
		return out
	}
	f, err := os.Open(filepath.Clean(file))
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if k, ans, ok := strings.Cut(sc.Text(), " "); ok {
			out[k] = ans
		}
	}
	return out
}

// writeToolIgnoreMemo adds key's answer to the memo, keeping the newest
// toolIgnoreMemoMax lines. A lost write only means git is asked again.
func writeToolIgnoreMemo(file, key string, ignored bool) {
	var lines []string
	if b, err := os.ReadFile(filepath.Clean(file)); err == nil {
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if l != "" && !strings.HasPrefix(l, key+" ") {
				lines = append(lines, l)
			}
		}
	}
	ans := memoNotIgnored
	if ignored {
		ans = memoIgnored
	}
	lines = append(lines, key+" "+ans)
	if len(lines) > toolIgnoreMemoMax {
		lines = lines[len(lines)-toolIgnoreMemoMax:]
	}
	_ = os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), memoFileMode) // a lost memo only means git is asked again
}

// committedLoreFiles are the files a repo set up with lore commits: the
// rendered .lore/LORE.md and LORE.full.md and the rows' format marker
// (lore init writes it).
var committedLoreFiles = []string{".lore/LORE.md", ".lore/LORE.full.md", ".lore/data/_meta.json"}

// commitsLoreSeen maps a commitsLoreKey to CommitsLoreFilesIn's answer, for
// this process: one git question per clone and index state, however many
// target choices a command makes (TestJourneyRealShapeAsksEachGitQuestionOnce).
var commitsLoreSeen sync.Map

// CommitsLoreFilesIn reports whether git tracks one of the files a repo set
// up with lore commits (committedLoreFiles) in the clone at root.
//
// devco:D-1179 (bug hunt H-440, issues #79 #81): such a repo chose its tool
// targets when it was set up, so with no context.targets row a hand-written
// tool file found now (a tracked AGENTS.md or .cursorrules, the only wired
// file being a CLAUDE.md git ignores) is named, never wired
// (toolprofile.RepoTargetsIn.Rendered). A committed input, so every clone
// answers the same.
func CommitsLoreFilesIn(ctx context.Context, root string) bool {
	key, keyed := commitsLoreKey(root)
	if keyed {
		if v, ok := commitsLoreSeen.Load(key); ok {
			if b, isBool := v.(bool); isBool {
				return b
			}
		}
	}
	args := append([]string{"ls-files", "-z", "--"}, committedLoreFiles...)
	var out []byte
	if rep, ok := gitfast.Try(ctx, root, args, nil, nil); ok {
		if rep.Code != 0 {
			return false
		}
		out = rep.Out
	} else {
		o, err := gitRun{dir: root, args: args}.output(ctx)
		if err != nil {
			return false // not a clone, or git failed: asked again next time
		}
		out = o
	}
	got := len(out) > 0
	if keyed {
		commitsLoreSeen.Store(key, got)
	}
	return got
}

// CommitsLoreFilesFunc is CommitsLoreFilesIn as the lazy question
// toolprofile.RepoTargetsIn.Rendered takes: git is asked only when a target
// choice needs the answer.
func CommitsLoreFilesFunc(ctx context.Context, root string) func() bool {
	return func() bool { return CommitsLoreFilesIn(ctx, root) }
}

// commitsLoreKey is root and the state of its git index (size and modified
// time), so a commit or `git add` in the same process asks again; ok false
// when the index cannot be found (nothing is kept then).
func commitsLoreKey(root string) (string, bool) {
	gitDir := filepath.Join(root, ".git")
	fi, err := os.Stat(gitDir)
	if err != nil {
		return "", false
	}
	if !fi.IsDir() { // a worktree or submodule: .git names its git folder
		b, rerr := os.ReadFile(gitDir) //nolint:gosec // the clone's own .git file
		if rerr != nil {
			return "", false
		}
		d, found := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir: ")
		if !found {
			return "", false
		}
		if !filepath.IsAbs(d) {
			d = filepath.Join(root, d)
		}
		gitDir = d
	}
	ix, err := os.Stat(filepath.Join(gitDir, "index"))
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("%s\x00%d\x00%d", root, ix.Size(), ix.ModTime().UnixNano()), true
}
