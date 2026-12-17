package wire

// linkgate.go — may a commit link name a rewritten commit? Told before the
// post-rewrite hook runs link.remap (devco:D-1115, hunt H-379).
//
// Why: after every `git commit --amend` and `git rebase`, git's
// post-rewrite hook hands lore the old → new sha of each rewritten
// commit, and link.remap ran through the whole runner: every store
// opened and its commit links listed through the engine, which on a
// rebased feature branch built that branch's own combined read cache
// from nothing (2.5-3 s and a new ~30 MB cache file per branch on a store
// of the real shape, 1,000-2,400 git processes where git itself reads),
// almost always to find that no link names any of those commits.
//
// The gate asks the files the open would read, with no store opened and
// nothing kept:
//
//	the repo's own rows     its .lore/data commit_links files, read
//	each attached store     its clone, from the same list the open
//	                        attaches (the committed stores.yaml, the
//	                        org's stores, the personal ones, this App's
//	                        extra ones): one `git grep` of its
//	                        commit_links files in the work tree (hand
//	                        edits, untracked files), one `git
//	                        for-each-ref` for this repo's branch layers
//	                        (open or fetched) and one `git grep` over HEAD
//	                        and their tips
//
// It looks for the first seven characters of each rewritten sha, the
// shortest sha a link keeps: a link that names the commit (in full, or as
// a prefix either way, as link.remap matches) holds them. So "no" is
// exact, and a "yes" only means link.remap runs and decides, as before.
// Anything the gate cannot read (a store not cloned yet, a folder store,
// a partial clone with layers, a git that fails) is a "yes".

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/logic/branchlayer"
	"github.com/thesatellite-ai/lore/schema"
)

// linkGateProbeLen is how many leading hex characters of a rewritten sha
// the gate looks for: link.remap's shortest sha (minSHAHex in ops/link).
const linkGateProbeLen = 7

// linkGatePathspec are a store clone's commit_links row files, in any
// folder (<folder>/commit_links/<id>.json) or at the root.
var linkGatePathspec = ":(glob)**/" + schema.TableCommitLinks + "/**"

// CommitLinksMayName reports whether a commit link may name one of the
// commits olds (shas as git's post-rewrite hook lists them): false only
// when lore is sure none does, so the hook skips link.remap without
// opening a store. See the file comment.
func (a *App) CommitLinksMayName(ctx context.Context, olds []string) bool {
	probes, ok := linkGateProbes(olds)
	if !ok {
		return true
	}
	if len(probes) == 0 {
		return false
	}
	top := gitTopOf(a.projectDir())
	if top == "" {
		return true
	}
	if repoLinksName(top, probes) {
		return true
	}
	dirs, ok := a.linkGateClones(ctx, top)
	if !ok {
		return true
	}
	keys := repoLayerKeys(ctx, top)
	for _, dir := range dirs {
		if cloneLinksMayName(ctx, dir, probes, keys) {
			return true
		}
	}
	return false
}

// linkGateProbes are the lower-case leading hex characters of each sha;
// ok is false when one is no sha (the gate cannot match it).
func linkGateProbes(olds []string) ([]string, bool) {
	out := make([]string, 0, len(olds))
	for _, o := range olds {
		o = strings.ToLower(strings.TrimSpace(o))
		if len(o) < linkGateProbeLen || strings.Trim(o, "0123456789abcdef") != "" {
			return nil, false
		}
		out = append(out, o[:linkGateProbeLen])
	}
	return out, true
}

// repoLinksName reports whether a commit_links row file of the repo's own
// .lore/data may hold one of probes (any folder, read from disk; one that
// cannot be read counts as holding one).
func repoLinksName(top string, probes []string) bool {
	found := false
	root := filepath.Join(top, ".lore", "data")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error { // a missing folder holds no link
		if err != nil || found || d.IsDir() || filepath.Base(filepath.Dir(p)) != schema.TableCommitLinks {
			return nil
		}
		doc, rerr := os.ReadFile(p)
		found = rerr != nil || docHoldsProbe(doc, probes)
		return nil
	})
	return found
}

// docHoldsProbe reports whether doc holds one of probes, any case.
func docHoldsProbe(doc []byte, probes []string) bool {
	low := bytes.ToLower(doc)
	for _, p := range probes {
		if bytes.Contains(low, []byte(p)) {
			return true
		}
	}
	return false
}

// linkGateClones are the clone folders of every store the open would
// attach for the repo at top (open, openAttached): the committed
// stores.yaml's, the org's, the personal ones and this App's extra ones.
// ok is false when one cannot be told from files: the list cannot be
// read, a store is not cloned here (the open would clone it), or it is a
// folder store.
func (a *App) linkGateClones(ctx context.Context, top string) ([]string, bool) {
	cfg, err := readStoresFile(top)
	if err != nil {
		return nil, false
	}
	stores := slices.Clone(cfg.Stores)
	if a.opts.OrgStores != nil {
		org, oerr := a.opts.OrgStores(ctx)
		if oerr != nil {
			return nil, false
		}
		stores = append(stores, org...)
	}
	personal, err := localPersonalStores(ctx, a.opts)
	if err != nil {
		return nil, false
	}
	stores = append(stores, personal...)
	a.mu.Lock()
	stores = append(stores, a.extra...)
	a.mu.Unlock()
	seen := map[string]bool{}
	var dirs []string
	for _, s := range stores {
		if strings.HasPrefix(s.URL, folderURLScheme) {
			return nil, false // a folder store: read through its backend only
		}
		dir, _, derr := git.CloneDirOf(a.opts.Home, s.URL, s.Branch)
		if derr != nil || !exists(filepath.Join(dir, ".git")) {
			return nil, false
		}
		if !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	return dirs, true
}

// repoLayerKeys are the repo keys this checkout's branch layers live under
// (layerRepoKey: the origin with the ssh alias resolved, and the spelling
// kept before D-532); none when the checkout has no origin (no layer), ""
// (every layer) when the origin cannot be resolved.
func repoLayerKeys(ctx context.Context, top string) []string {
	out, err := liveGit(ctx, top, "config", "--get", "remote.origin.url")
	raw := strings.TrimSpace(string(out))
	if err != nil || raw == "" {
		return nil
	}
	norm, err := orgcfg.ResolveRemote(ctx, top, raw)
	if err != nil {
		return []string{""}
	}
	keys := []string{branchlayer.RepoKey(norm)}
	if plain := orgcfg.PlainRemote(raw, norm); plain != "" {
		keys = append(keys, branchlayer.RepoKey(plain))
	}
	return keys
}

// cloneLinksMayName reports whether a commit_links file of the store clone
// at dir may hold one of probes: in its work tree, at HEAD, or at the tip
// of a branch layer under one of keys. Any git failure is a yes.
func cloneLinksMayName(ctx context.Context, dir string, probes, keys []string) bool {
	pat := make([]string, 0, 2*len(probes))
	for _, p := range probes {
		pat = append(pat, "-e", p)
	}
	// the work tree: tracked files as they are on disk, and untracked ones
	if hit, ok := linkGrep(ctx, dir, []string{"grep", "-l", "-i", "-F", "--untracked"}, pat, nil); !ok || hit {
		return true
	}
	revs := []string{"HEAD"}
	if len(keys) > 0 {
		refs, err := gitRun{dir: dir, args: []string{"for-each-ref", "--format=%(objectname) %(refname)", branchlayer.RefPrefix, git.LayerTrackingPrefix}}.output(ctx)
		if err != nil {
			return true
		}
		for _, line := range strings.Split(strings.TrimSpace(string(refs)), "\n") {
			if oid, ref, ok := strings.Cut(line, " "); ok && layerRefOfKeys(ref, keys) {
				revs = append(revs, oid)
			}
		}
	}
	if len(revs) > 1 && git.IsPartialClone(dir) {
		return true // a layer's files may not be here: a hook never fetches
	}
	hit, ok := linkGrep(ctx, dir, []string{"grep", "-l", "-i", "-F"}, pat, revs)
	return !ok || hit
}

// layerRefOfKeys reports whether ref is a layer ref under one of keys
// (refs/lore/layer/<store branch>/<folder>/<repo key>/<branch>); ""
// matches any.
func layerRefOfKeys(ref string, keys []string) bool {
	for _, k := range keys {
		if k == "" || strings.Contains(ref, "/"+k+"/") {
			return true
		}
	}
	return false
}

// linkGrep runs `git <head…> <pat…> [revs…] -- <pathspec>` in dir: hit is
// true when a file matched, ok false when git failed (status 1 is no
// match). GIT_NO_LAZY_FETCH: a missing object fails, never fetched.
func linkGrep(ctx context.Context, dir string, head, pat, revs []string) (hit, ok bool) {
	args := make([]string, 0, len(head)+len(pat)+len(revs)+2)
	args = append(append(append(append(args, head...), pat...), revs...), "--", linkGatePathspec)
	_, err := gitRun{dir: dir, env: []string{"GIT_NO_LAZY_FETCH=1"}, args: args}.output(ctx)
	if err == nil {
		return true, true
	}
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) && coded.ExitCode() == 1 {
		return false, true
	}
	return false, false
}
