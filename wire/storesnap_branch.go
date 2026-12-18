package wire

// storesnap_branch.go — the code branch in a kept answer's snapshot, only
// where it picks what a read returns (devco:D-1115, hunt H-379).
//
// Why: the snapshot's config stamp hashed the repo's .git/HEAD, so every
// `git checkout` or `git switch` threw the kept leak index and secret
// rules away and the next commit hook built them in full (~1 s, ~800 git
// processes where git itself reads, on a store of the real shape), though
// the branch changes nothing a read returns unless it reads a branch
// layer. A read of a project folder of a git store clone goes through a
// layer wrapper (branchlayer.go); the branch decides whether it lays a
// layer over the shared notes (branchlayer.Classify under the folder's
// branches.* policy) and which. The snapshot keeps that policy, the
// default branch and the code branches with an open layer of this repo,
// so a branch switch is told from files:
//
//	both branches read the shared notes alone      the answer holds
//	  (not isolated; or isolated with no layer of
//	  its own and no layered branch here to stack
//	  on, layerBackend.parentBranch)
//	one of them reads a layer (or may)             rebuilt
//	the policy could not be read                   rebuilt on every switch
//
// A layer moving on the same branch is the clone's layer refs
// (cloneSnap.Refs), as before.

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/logic/branchlayer"
)

// branchView is how the code branch picked the layers a kept answer read.
type branchView struct {
	// Wrapped: some store was read through a layer wrapper. False: the
	// branch picks nothing (no project folder of a git clone, no origin
	// remote, LORE_LAYER=off), and every branch reads the same.
	Wrapped bool
	// PolicyErr: the branches.* policy could not be read; every read on a
	// named branch then counts as reading its own layer.
	PolicyErr bool
	Settings  branchlayer.Settings
	Default   string // the default code branch
	// Branch is the code branch the answer was read on ("" detached).
	Branch string
	// LayerBranches are the code branches with an open layer of this repo
	// (local or fetched) in a wrapped store when the view was read;
	// LayerRefs are those clones' layer-ref stamps at that time (a layer
	// opened or dropped since moves them).
	LayerBranches []string
	LayerRefs     map[string]string
}

// isolated reports whether a read on branch lays a layer over the shared
// notes (the decision layerBackend.isolated makes).
func (v branchView) isolated(branch string) bool {
	if !v.Wrapped || branch == "" {
		return false
	}
	return v.PolicyErr || branchlayer.Classify(branch, v.Default, v.Settings).Mode == branchlayer.Isolated
}

// key names the layers a read on branch lays over the shared notes: ""
// for none. A branch with a layer of its own reads it (its parent is in
// its facts); an isolated branch with none reads the layer of the parent
// it stacks on, if any (parents, layerBackend.parentBranch), else the
// shared notes as they are.
func (v branchView) key(branch string, parents func(string) string) string {
	if !v.isolated(branch) {
		return ""
	}
	if v.PolicyErr || slices.Contains(v.LayerBranches, branch) {
		return "layer " + branch
	}
	if p := parents(branch); p != "" {
		return "on " + p
	}
	return ""
}

// after is v for a read on branch now, given the same clones now and the
// parents a branch with no layer of its own stacks on; ok is false when
// the branch now reads other layers than the answer did (rebuild).
func (v branchView) after(branch string, now []cloneSnap, parents func(string) string) (branchView, bool) {
	if branch == v.Branch {
		return v, true
	}
	if v.isolated(branch) || v.isolated(v.Branch) {
		// LayerBranches is only known while the layer refs it was read at hold
		for _, c := range now {
			if was, ok := v.LayerRefs[c.Dir]; ok && was != c.Refs {
				return branchView{}, false
			}
		}
	}
	if v.key(branch, parents) != v.key(v.Branch, parents) {
		return branchView{}, false
	}
	v.Branch = branch
	return v, true
}

// parents names the layered branches a read on branch (no layer of its
// own) stacks on, as layerBackend.parentBranch picks them: those whose
// code tip is a commit of branch that the default branch lacks. "" for
// none; a name no other branch's answer equals when it cannot be told.
// refs is the code repo's refs as files (codeRefsAt); one `git rev-list`
// of the branch's own commits, only when a layered branch has a code tip
// here and the branch holds commits the default branch lacks.
func (v branchView) parents(ctx context.Context, top, branch string, refs func(string) string) string {
	unsure := "? " + branch
	if refs == nil {
		return unsure
	}
	tip := refs("refs/heads/" + branch)
	if tip == "" {
		return unsure
	}
	mainTip := refs("refs/remotes/origin/" + v.Default)
	if mainTip == "" {
		mainTip = refs("refs/heads/" + v.Default)
	}
	byTip := map[string][]string{}
	for _, b := range v.LayerBranches {
		if b == branch {
			continue
		}
		t := refs("refs/heads/" + b)
		if t == "" {
			t = refs("refs/remotes/origin/" + b)
		}
		if t != "" {
			byTip[t] = append(byTip[t], b)
		}
	}
	if len(byTip) == 0 || tip == mainTip {
		return ""
	}
	args := []string{"rev-list", tip}
	if mainTip != "" {
		args = append(args, "^"+mainTip)
	}
	out, err := liveGit(ctx, top, args...)
	if err != nil {
		return unsure
	}
	var on []string
	for _, c := range strings.Fields(string(out)) {
		on = append(on, byTip[c]...)
	}
	slices.Sort(on)
	return strings.Join(on, ",")
}

// snapBuild is snapOf for an answer about to be built from the open
// stores, with the branch view read from the layer wrappers.
func (a *App) snapBuild(ctx context.Context, dirs []string) (storeSnap, bool) {
	s, ok := a.snapOf(ctx, dirs)
	if !ok {
		return s, false
	}
	s.View = a.snapView(ctx)
	return s, true
}

// snapView reads the branch view from the open state's layer wrappers
// (they share one code repo and one policy read, wrapLayers).
func (a *App) snapView(ctx context.Context) branchView {
	v := branchView{Branch: a.snapBranch(ctx)}
	if off, err := envLayerSetting(); err == nil && off {
		return v
	} else if err != nil {
		v.PolicyErr = true
	}
	st, err := a.hookRowsState(ctx) // the layer wrappers only
	if err != nil {
		return branchView{Wrapped: true, PolicyErr: true, Branch: v.Branch}
	}
	type place struct{ dir, repoKey string }
	seen := map[place]bool{}
	for _, name := range st.eng.Stores() {
		lb := layerOf(st.byName[name])
		if lb == nil {
			continue
		}
		if !v.Wrapped {
			v.Wrapped, v.Settings, v.Default = true, lb.settings, lb.code.Default
			v.PolicyErr = v.PolicyErr || lb.decideErr != nil
			v.LayerRefs = map[string]string{}
		}
		at := place{lb.gb.Dir(), lb.key.RepoKey}
		if seen[at] {
			continue // another folder of the same clone: one listing
		}
		seen[at] = true
		c, ok := a.snapClone(ctx, at.dir)
		branches, lok := layerBranchesOf(ctx, at.dir, at.repoKey)
		if !ok || !lok {
			v.PolicyErr = true // refs unknown: every switch rebuilds
			continue
		}
		v.LayerRefs[at.dir] = c.Refs
		v.LayerBranches = append(v.LayerBranches, branches...)
	}
	slices.Sort(v.LayerBranches)
	v.LayerBranches = slices.Compact(v.LayerBranches)
	return v
}

// layerBranchesOf are the code branches with an open layer (local or
// fetched) under repoKey in the store clone at dir, every folder: one
// `git for-each-ref`.
func layerBranchesOf(ctx context.Context, dir, repoKey string) ([]string, bool) {
	out, err := gitRun{dir: dir, args: []string{"for-each-ref", "--format=%(refname)", branchlayer.RefPrefix, git.LayerTrackingPrefix}}.output(ctx)
	if err != nil {
		return nil, false
	}
	var branches []string
	for _, ref := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		k, ok := branchlayer.ParseRef(branchlayer.RefPrefix, ref)
		if !ok {
			k, ok = branchlayer.ParseRef(git.LayerTrackingPrefix, ref)
		}
		if ok && k.RepoKey == repoKey {
			branches = append(branches, k.Branch)
		}
	}
	return branches, true
}

// codeRefsAt reads the code repo at top's refs from its files (loose refs
// and packed-refs, read once): the commit a ref names, "" when none. nil
// when its refs are not files lore can read (a reftable repo).
func codeRefsAt(top string) func(string) string {
	gitDir, ok := repoGitDir(top)
	if !ok {
		return nil
	}
	common := gitCommonDir(gitDir)
	if exists(filepath.Join(common, "reftable")) {
		return nil
	}
	packed := map[string]string{}
	if b, err := os.ReadFile(filepath.Join(common, "packed-refs")); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if oid, name, ok := strings.Cut(line, " "); ok && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "^") {
				packed[strings.TrimSpace(name)] = oid
			}
		}
	}
	return func(ref string) string {
		if b, err := os.ReadFile(filepath.Join(common, filepath.FromSlash(ref))); err == nil {
			if oid := strings.TrimSpace(string(b)); !strings.HasPrefix(oid, "ref:") {
				return oid
			}
			return ""
		}
		return packed[ref]
	}
}

// snapBranch is the repo's code branch now ("" detached or not a git
// checkout), read from .git/HEAD; a HEAD git keeps elsewhere (a reftable
// repo) asks git once. Memoised per App.
func (a *App) snapBranch(ctx context.Context) string {
	a.snapMu.Lock()
	if a.snaps.branchRead {
		b := a.snaps.branch
		a.snapMu.Unlock()
		return b
	}
	a.snapMu.Unlock()
	b := readCodeBranchName(ctx, gitTopOf(a.projectDir()))
	a.snapMu.Lock()
	a.snaps.branch, a.snaps.branchRead = b, true
	a.snapMu.Unlock()
	return b
}

// readCodeBranchName is the branch checked out at top, as readCodeRepo
// names it ("" detached or no checkout).
func readCodeBranchName(ctx context.Context, top string) string {
	if top == "" {
		return ""
	}
	gitDir, ok := repoGitDir(top)
	if !ok {
		return ""
	}
	head, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	h := strings.TrimSpace(string(head))
	if ref, ok := strings.CutPrefix(h, "ref: "); ok {
		if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok && name != ".invalid" {
			return name
		}
	} else if !strings.HasPrefix(h, "ref:") {
		return "" // a commit id: detached
	}
	out, err := liveGit(ctx, top, "symbolic-ref", "--short", "--quiet", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// gitCommonDir is the git folder a linked worktree shares with its main
// clone (its config and refs live there); gitDir itself otherwise.
func gitCommonDir(gitDir string) string {
	c, err := os.ReadFile(filepath.Join(gitDir, "commondir"))
	if err != nil {
		return gitDir
	}
	d := strings.TrimSpace(string(c))
	if !filepath.IsAbs(d) {
		d = filepath.Join(gitDir, d)
	}
	return filepath.Clean(d)
}
