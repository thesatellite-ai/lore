package wire

// factelsewhere.go — stale-fact checks for a command that does not run in
// the code repo its rows are about (bug hunt H-327, devco:D-1064). A row
// of an org store folder names evidence in the repo that folder is linked
// to; asked from another folder, lore looks for that repo's clones on
// this machine instead of saying nothing:
//
//	place (<store>/<folder>) ─▶ <clone of the store>/<folder>/_meta.json links[].remote
//	known repos (known_repos rows, cache use records) whose remote is one of them
//	  one     ─▶ a checker on it (factstale.Elsewhere.Clone names it)
//	  several ─▶ none: they can be at different commits; --evidence-repo picks
//	  none    ─▶ nothing
//
// Nothing is fetched. The lookup runs only for an answer that holds a row
// with checkable evidence, once per store folder.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/cache/sqlite"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/logic/factstale"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/fspath"
	opscache "github.com/thesatellite-ai/lore/ops/cache"
	"github.com/thesatellite-ai/lore/store"
)

// EvidenceRepo is the git work tree --evidence-repo names (ops/ask
// FactElsewhereEnv): its top folder, or a refusal when path is in no git
// work tree, so a mistyped path never reads as "every fact is fresh".
func (a *App) EvidenceRepo(ctx context.Context, path string) (string, error) {
	abs := path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(a.projectDir(), abs)
	}
	top := gitTop(ctx, abs)
	if top == "" {
		return "", errs.New(errs.InvalidInput, factstale.EvidenceRepoFlag+" "+path+" is not a git repo").
			WithHint("name the folder of a clone of the code repo the rows are about: " + factstale.EvidenceRepoFlag + " <path>")
	}
	return fspath.Canonical(top), nil
}

// FactCheckerFor implements ops/ask.FactElsewhereEnv: how the rows of
// place are checked from outside their code repo. repo is the clone
// --evidence-repo named (already resolved by EvidenceRepo), "" to look
// the clones of place's linked repo up.
func (a *App) FactCheckerFor(ctx context.Context, place, repo string) factstale.Elsewhere {
	if repo != "" {
		return factstale.Elsewhere{Checker: a.factCheckerAt(ctx, repo), Clone: repo}
	}
	remotes := a.placeLinkRemotes(place)
	if len(remotes) == 0 {
		return factstale.Elsewhere{}
	}
	clones := a.clonesOf(ctx, remotes)
	switch len(clones) {
	case 0:
		return factstale.Elsewhere{}
	case 1:
		e := factstale.Elsewhere{Checker: a.factCheckerAt(ctx, clones[0]), Clone: clones[0], Remote: remotes[0]}
		if here := gitTop(ctx, a.opts.RepoDir); here != "" && fspath.Same(here, clones[0]) {
			e.Clone = "" // the repo the command runs in (a read routed by --store has no repo top): not named
		}
		return e
	}
	return factstale.Elsewhere{Clones: clones, Remote: remotes[0]}
}

// placeLinkRemotes is the remotes of the code repos linked to the store
// folder place names (<store>/<folder>, or an attached store with a
// folder), as the folder's _meta.json lists them; nil for the repo
// store, a store root, an unattached name or a folder with no link.
func (a *App) placeLinkRemotes(place string) []string {
	a.mu.Lock()
	st := a.st
	a.mu.Unlock()
	if st == nil || place == "" || place == string(store.SourceRepo) {
		return nil
	}
	src := store.Source(place)
	b, folder := st.byName[src], rootFolder(st.folders[src])
	if b == nil {
		base, f, ok := strings.Cut(place, "/")
		if !ok {
			return nil
		}
		b, folder = st.byName[store.Source(base)], f
		if b == nil { // only folders of the store are attached: any of them names its clone
			for name, nb := range st.byName {
				if strings.HasPrefix(string(name), base+"/") {
					b = nb
					break
				}
			}
		}
	} else if folder == "" {
		_, folder, _ = strings.Cut(place, "/")
	}
	if b == nil || folder == "" {
		return nil
	}
	db, ok := concrete(b).(dirOf)
	if !ok || db.Dir() == "" {
		return nil
	}
	raw, err := os.ReadFile(filepath.Join(db.Dir(), filepath.FromSlash(rowfs.LayoutStore.StorePath(folder, rowfs.MetaFileName))))
	if err != nil {
		return nil
	}
	var m folderLinks
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	var out []string
	for _, l := range m.Links {
		if l.Remote != "" && !slices.Contains(out, l.Remote) {
			out = append(out, l.Remote)
		}
	}
	return out
}

// clonesOf is the work trees on this machine lore ran in (known_repos
// rows and cache use records) that still exist and have one of remotes,
// by path. A linked worktree of a clone is its own entry: it can sit at
// another commit.
func (a *App) clonesOf(ctx context.Context, remotes []string) []string {
	var roots []string
	add := func(root string) {
		if root == "" {
			return
		}
		root = fspath.Canonical(root)
		if !slices.Contains(roots, root) && opscache.RepoAlive(root) {
			roots = append(roots, root)
		}
	}
	if known, err := a.KnownRepos(ctx); err == nil {
		for _, k := range known {
			add(k.Root)
		}
	}
	recs, _ := sqlite.ReadUses(filepath.Join(a.opts.Home, cacheDir)) // no records: the rows alone
	for _, rec := range recs {
		add(rec.Record.Repo)
	}
	var out []string
	for _, root := range roots {
		have, _ := orgcfg.Remotes(ctx, root)
		if slices.ContainsFunc(have, func(r string) bool { return slices.Contains(remotes, r) }) {
			out = append(out, root)
		}
	}
	slices.Sort(out)
	return out
}
