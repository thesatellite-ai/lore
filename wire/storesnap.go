package wire

// storesnap.go — what an answer built from the attached stores was built
// from, told again without opening a store (devco:D-1106, hunt H-370).
//
// Why: the commit hooks of a client repo (`lore check leaks`) keep what
// they read from the stores between commands (the leak index, the secret
// rules, the linked folder's allows). Checking whether a kept answer still
// holds opened the whole App to list the stores, which on a team store of
// the real shape (~10,600 commits, ~220 branch layers) read the layers'
// history and decoded rows on every commit, warm or not: seconds on a
// laptop for an answer that had not changed. A snapshot is told from
// files and one git process per store clone:
//
//	config  the lore home's files that decide which stores attach and how
//	        (config.yaml, the clone, trust and dropped-store records, the
//	        stores folder's clones), the repo's git config, its default
//	        branch and .lore files, the LORE_* variables that change what
//	        a read returns (snapReadEnv); never lore's binary (below)
//	branch  the code branch, only where it picks a branch layer
//	        (storesnap_branch.go): a switch between branches that read
//	        the same layers keeps the answer
//	clone   per store clone: `git status --porcelain=v2 --branch` (the HEAD
//	        commit and every changed, staged or untracked path with its
//	        size and modification time) and the clone's layer refs, read
//	        as files
//
// A kept answer whose config and clones are unchanged is used as it is. A
// changed config is a rebuild. A clone whose HEAD moved or whose files
// changed gives the paths that changed (`git diff --name-only` between the
// two HEADs, one process, plus what either status listed), so a caller can
// rebuild only what those paths touch.

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// storeSnap is what a kept answer was built from.
type storeSnap struct {
	// Config is configStamp when the answer was built.
	Config string
	// Clones are the store clones the answer read, by folder.
	Clones []cloneSnap
	// View is how the code branch picked the branch layers the answer
	// read (storesnap_branch.go); set by snapBuild.
	View branchView
}

// cloneSnap is one store clone at the time an answer was built.
type cloneSnap struct {
	Dir  string
	Head string // HEAD commit ("" before the first commit)
	// Dirty is every path `git status` listed (changed, staged or
	// untracked), sorted; Stamp hashes them with each file's size and
	// modification time, so a file edited twice without a commit between
	// still changes it.
	Dirty []string
	Stamp string
	// Refs stamps the clone's layer refs (refs/lore*, packed-refs): a
	// layer a read lays over the shared notes moves only there.
	Refs string
}

// snapDelta is a kept snapshot compared with the clones now.
type snapDelta struct {
	// Now is the snapshot of the same clones now.
	Now storeSnap
	// Same is true when nothing the answer was built from changed.
	Same bool
	// Paths are the clone paths that changed per clone folder: between the
	// two HEADs, and every path either status listed.
	Paths map[string][]string
	// RefsMoved names the clones whose layer refs moved.
	RefsMoved map[string]bool
}

// snapMemo keeps the config stamp and each clone's snapshot for the
// App's life: one command asks for them once (the secret rules and the
// leak index read the same clones).
type snapMemo struct {
	config string
	clones map[string]cloneSnap
	// branch is snapBranch's answer once branchRead.
	branch     string
	branchRead bool
}

// snapConfig is configStamp, once per App.
func (a *App) snapConfig() string {
	a.snapMu.Lock()
	defer a.snapMu.Unlock()
	if a.snaps.config == "" {
		a.snaps.config = a.configStamp()
	}
	return a.snaps.config
}

// snapClone is the snapshot of the clone at dir, once per App; ok is false
// when git cannot answer (the caller then rebuilds).
func (a *App) snapClone(ctx context.Context, dir string) (cloneSnap, bool) {
	a.snapMu.Lock()
	c, seen := a.snaps.clones[dir]
	a.snapMu.Unlock()
	if seen {
		return c, c.Stamp != ""
	}
	c, ok := readCloneSnap(ctx, dir)
	if !ok {
		c = cloneSnap{Dir: dir}
	}
	a.snapMu.Lock()
	if a.snaps.clones == nil {
		a.snaps.clones = map[string]cloneSnap{}
	}
	a.snaps.clones[dir] = c
	a.snapMu.Unlock()
	return c, ok
}

// snapOf is the snapshot of the clones at dirs now; ok is false when one
// cannot be read.
func (a *App) snapOf(ctx context.Context, dirs []string) (storeSnap, bool) {
	s := storeSnap{Config: a.snapConfig()}
	seen := map[string]bool{}
	for _, d := range dirs {
		if seen[d] {
			continue
		}
		seen[d] = true
		c, ok := a.snapClone(ctx, d)
		if !ok {
			return storeSnap{}, false
		}
		s.Clones = append(s.Clones, c)
	}
	sort.Slice(s.Clones, func(i, j int) bool { return s.Clones[i].Dir < s.Clones[j].Dir })
	return s, true
}

// Why a kept snapshot no longer holds (snapCompareWhy), as LORE_TRACE
// prints it (devco:D-1126: each kind named, so a full build on a laptop
// says which it met).
const (
	snapWhyConfig  = "lore's setup changed"
	snapWhyClone   = "a store clone could not be read"
	snapWhyBranch  = "the code branch reads other branch layers"
	snapWhyHistory = "a store's history was rewritten"
)

// snapCompareWhy compares a kept snapshot with its clones now. why is
// set (snapWhy*) when the answer must be rebuilt whole: the config changed,
// a clone cannot be read, the branch reads other layers, or the paths
// between two HEADs cannot be listed (a rewritten history); "" when the
// delta holds.
func (a *App) snapCompareWhy(ctx context.Context, kept storeSnap) (snapDelta, string) {
	if kept.Config == "" || kept.Config != a.snapConfig() {
		return snapDelta{}, snapWhyConfig
	}
	dirs := make([]string, 0, len(kept.Clones))
	for _, c := range kept.Clones {
		dirs = append(dirs, c.Dir)
	}
	now, ok := a.snapOf(ctx, dirs)
	if !ok {
		return snapDelta{}, snapWhyClone
	}
	top := gitTopOf(a.projectDir())
	var refs func(string) string
	refsRead := false
	parents := func(branch string) string { // the code refs read only when a switch asks
		if !refsRead {
			refs, refsRead = codeRefsAt(top), true // nil: unreadable, parents is unsure
		}
		return kept.View.parents(ctx, top, branch, refs)
	}
	if now.View, ok = kept.View.after(a.snapBranch(ctx), now.Clones, parents); !ok {
		return snapDelta{}, snapWhyBranch // the branch now reads other layers (a branch's first note makes its layer)
	}
	d := snapDelta{Now: now, Same: true, Paths: map[string][]string{}, RefsMoved: map[string]bool{}}
	for i, was := range kept.Clones {
		cur := now.Clones[i]
		if cur.Refs != was.Refs {
			d.RefsMoved[cur.Dir] = true
			d.Same = false
		}
		if cur.Head == was.Head && cur.Stamp == was.Stamp {
			continue
		}
		d.Same = false
		var paths []string
		if cur.Head != was.Head {
			if was.Head == "" || cur.Head == "" {
				return snapDelta{}, snapWhyHistory
			}
			out, err := gitRun{dir: cur.Dir, args: []string{"-c", "core.quotePath=false", "diff", "--name-only", "-z", "--no-renames", was.Head, cur.Head}}.output(ctx)
			if err != nil {
				return snapDelta{}, snapWhyHistory // the old commit is gone (a compacted history): rebuild
			}
			paths = splitNUL(out)
		}
		paths = append(paths, was.Dirty...)
		paths = append(paths, cur.Dirty...)
		slices.Sort(paths)
		d.Paths[cur.Dir] = slices.Compact(paths)
	}
	return d, ""
}

// readCloneSnap reads one clone's snapshot with one git process.
func readCloneSnap(ctx context.Context, dir string) (cloneSnap, bool) {
	out, err := gitRun{dir: dir, args: []string{"--no-optional-locks", "-c", "core.quotePath=false", "status", "--porcelain=v2", "-z", "--branch",
		"--untracked-files=all", "--no-renames", "--ignore-submodules=all"}}.output(ctx)
	if err != nil {
		return cloneSnap{}, false
	}
	c := cloneSnap{Dir: dir}
	var stamp strings.Builder
	for _, ent := range bytes.Split(out, []byte{0}) {
		e := string(ent)
		switch {
		case e == "":
			continue
		case strings.HasPrefix(e, "# branch.oid "):
			if oid := strings.TrimPrefix(e, "# branch.oid "); oid != "(initial)" {
				c.Head = oid
			}
			continue
		case strings.HasPrefix(e, "#"):
			continue // other headers: branch name, upstream
		}
		p, ok := statusV2Path(e)
		if !ok {
			return cloneSnap{}, false // an entry this reader does not know: never guess
		}
		c.Dirty = append(c.Dirty, p)
		stamp.WriteString(e + " " + fileStamp(filepath.Join(dir, filepath.FromSlash(p))) + "\n")
	}
	sort.Strings(c.Dirty)
	c.Stamp = hashHex(c.Head + "\n" + stamp.String())
	c.Refs = layerRefsStamp(dir)
	return c, true
}

// statusV2Path is the path of one `git status --porcelain=v2 -z` entry
// (renames are off, so no entry carries a second path).
func statusV2Path(e string) (string, bool) {
	fields := map[byte]int{'1': 9, 'u': 11}
	switch e[0] {
	case '?', '!':
		return strings.TrimPrefix(e[1:], " "), len(e) > 2
	case '1', 'u':
		parts := strings.SplitN(e, " ", fields[e[0]])
		if len(parts) != fields[e[0]] {
			return "", false
		}
		return parts[len(parts)-1], true
	}
	return "", false
}

// layerRefsStamp stamps a clone's layer refs from its files: every loose
// ref under refs/lore and refs/lore-remote, packed-refs and a reftable
// folder, by size and modification time. A clone whose git folder cannot
// be found stamps "?" (never equal to a readable one's).
func layerRefsStamp(dir string) string {
	gitDir, ok := repoGitDir(dir)
	if !ok {
		return "?"
	}
	var lines []string
	add := func(p string) { lines = append(lines, p+" "+fileStamp(p)) }
	add(filepath.Join(gitDir, "packed-refs"))
	for _, sub := range []string{filepath.Join("refs", "lore"), filepath.Join("refs", "lore-remote"), "reftable"} {
		_ = filepath.WalkDir(filepath.Join(gitDir, sub), func(p string, d fs.DirEntry, err error) error { // best effort: a missing folder adds nothing
			if err == nil && !d.IsDir() {
				add(p)
			}
			return nil
		})
	}
	sort.Strings(lines)
	return hashHex(strings.Join(lines, "\n"))
}

// splitNUL splits git's -z output into its non-empty entries.
func splitNUL(b []byte) []string {
	var out []string
	for _, p := range bytes.Split(b, []byte{0}) {
		if len(p) > 0 {
			out = append(out, string(p))
		}
	}
	return out
}

// snapHomeFiles are the lore home's files that decide which stores a repo
// attaches and where their clones are (homelayout.go names each).
var snapHomeFiles = []string{
	"config.yaml",
	filepath.Join("state", "store-clones.json"),
	filepath.Join("state", "trusted-stores.json"),
	filepath.Join("state", droppedStoresFile),
	filepath.Join("state", "store-addresses.json"),
}

// configStamp hashes everything besides the store clones that decides
// what the attached stores are for this App: the lore home and the repo, the LORE_* variables a read depends on (snapReadEnv), the
// home's config files and the clones it holds, and the repo's git config
// (its link and remote), default branch (it decides which branches take
// a layer) and .lore files. The code branch is not in it: where it picks
// a layer, the snapshot's View keys on that (storesnap_branch.go), so a
// branch switch keeps every answer a layer does not change (devco:D-1115).
//
// lore's binary is not in it (devco:D-1126, hunt H-388): an upgrade
// changes no store and no setup, and naming the binary built the whole
// leak index again on the first commit after every upgrade (7.7 s on a
// laptop). What a kept answer holds is versioned by its own format
// (leakRowsFormat, hookSecretsFormat), and TestLeakKeptAnswersArePinned
// fails a change to the code that makes it until the format is bumped.
func (a *App) configStamp() string {
	return hashHex(a.configStampText())
}

// configStampText is what configStamp hashes.
func (a *App) configStampText() string {
	var b strings.Builder
	b.WriteString("home " + a.opts.Home + "\nrepo " + a.projectDir() + "\n")
	var env []string
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); snapEnvStamped(name) {
			env = append(env, kv)
		}
	}
	sort.Strings(env)
	b.WriteString("env " + strings.Join(env, "\x00") + "\n")
	for _, f := range snapHomeFiles {
		p := filepath.Join(a.opts.Home, f)
		b.WriteString(p + " " + fileStamp(p) + "\n")
	}
	// the clones the stores folder holds (a store cloned for the first
	// time attaches where it was left out): <owner>/<repo>, two levels
	stores := filepath.Join(a.opts.Home, "stores")
	owners, _ := os.ReadDir(stores) // best effort: no folder lists nothing
	for _, o := range owners {
		if !o.IsDir() {
			continue
		}
		repos, _ := os.ReadDir(filepath.Join(stores, o.Name())) // best effort, as above
		for _, r := range repos {
			b.WriteString("clone " + o.Name() + "/" + r.Name() + "\n")
		}
	}
	if top := gitTopOf(a.projectDir()); top != "" {
		if gitDir, ok := repoGitDir(top); ok {
			// origin/HEAD names the default branch (readCodeRepo); a loose
			// symref file, read as one (best effort: missing stamps empty)
			originHead, _ := os.ReadFile(filepath.Join(gitCommonDir(gitDir), "refs", "remotes", "origin", "HEAD"))
			b.WriteString("originhead " + strings.TrimSpace(string(originHead)) + "\n")
			cfg := filepath.Join(gitCommonDir(gitDir), "config")
			b.WriteString("gitconfig " + fileStamp(cfg) + "\n")
		}
		lore := filepath.Join(top, ".lore")
		ents, _ := os.ReadDir(lore) // best effort: a client repo has none
		for _, e := range ents {
			if !e.IsDir() {
				p := filepath.Join(lore, e.Name())
				b.WriteString(p + " " + fileStamp(p) + "\n")
			}
		}
		b.WriteString("data " + repoDataStamp(top) + "\n")
	}
	return b.String()
}
