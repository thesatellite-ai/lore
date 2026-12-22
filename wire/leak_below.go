package wire

// leak_below.go — the leak check run above the repo's lore project
// (devco:D-1180). A repo may keep its lore project in a subfolder
// (notes/journal/.lore). git runs the pre-push hook at the top of the
// repo, where there is no project, and the check read that as a repo lore
// is not set up in: every push of such a repo passed unchecked, while the
// commit hook, which changes into the project first, refused the same
// text.
//
//	project here (or named by a store link) ─▶ checked as that project
//	none here ─▶ the projects below (git.ProjectsBelow) ─▶ each checks the
//	             same docs with its own stores; the first refusal stands
//	none at all ─▶ nothing to check, as before

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/model/fspath"
)

// leakProject is one project below the folder this App runs in: an App and
// an org resolution of its own.
type leakProject struct {
	app *App
	res *OrgResolution
}

// leakCheckBelow is leakCheckDocsAllowed by every lore project below the
// folder this App runs in, when that folder has none itself (see the file
// comment). A project that cannot be opened refuses: fail closed.
func (a *App) leakCheckBelow(ctx context.Context, res *OrgResolution, where string, docs map[string][]byte, explain bool) ([]leakcheck.Finding, error) {
	s, err := res.Situation(ctx)
	if err != nil || s.ProjectID != "" {
		return nil, err // this folder's project answered: nothing to check in it
	}
	projects, err := a.leakProjectsBelow(ctx, res)
	if err != nil {
		return nil, err
	}
	var allowed []leakcheck.Finding
	for _, p := range projects {
		fs, err := p.app.leakCheckDocsAllowed(ctx, p.res, where, docs, explain)
		if err != nil {
			return nil, err
		}
		allowed = append(allowed, fs...)
	}
	return allowed, nil
}

// leakProjectsBelow finds and opens the projects once per App: a push asks
// for every set of file versions it sends.
func (a *App) leakProjectsBelow(ctx context.Context, res *OrgResolution) ([]leakProject, error) {
	a.leakBelowOnce.Do(func() {
		for _, dir := range a.leakDirsBelow(ctx) {
			opts, sub := StandaloneOptionsOrg(dir, a.opts.Home, dir, a.opts.Version)
			sub.LoreText, sub.Now = res.LoreText, res.Now
			app, nerr := New(opts)
			if nerr != nil {
				a.leakBelow, a.leakBelowErr = nil, leakCannotCheckErr("the lore project in "+dir, nerr)
				return
			}
			a.leakBelow = append(a.leakBelow, leakProject{app: app, res: sub})
		}
	})
	return a.leakBelow, a.leakBelowErr
}

// leakDirsBelow are the project folders of the repo: those a walk finds,
// and those git tracks, which the walk's bounds (ProjectsBelowDepth) may
// leave out: a guard must not miss a project for being deep. None outside a
// git work tree.
func (a *App) leakDirsBelow(ctx context.Context) []string {
	top := gitTop(ctx, a.opts.RepoDir)
	if top == "" {
		return nil
	}
	dirs, err := gitbackend.ProjectsBelow(ctx, top, a.opts.Home)
	if err != nil {
		dirs = nil // the tracked ones below still count
	}
	const meta = "/" + rowfs.RepoMetaPath
	out, err := gitRun{dir: top, args: []string{"ls-files", "-z", "--", ":(glob)**" + meta}}.output(ctx)
	if err != nil {
		return dirs
	}
	for _, p := range strings.Split(string(out), "\x00") {
		rel, ok := strings.CutSuffix(p, meta)
		if !ok {
			continue // the top's own project, which would have answered
		}
		dir := fspath.Canonical(filepath.Join(top, filepath.FromSlash(rel)))
		if _, serr := os.Stat(filepath.Join(dir, filepath.FromSlash(rowfs.RepoMetaPath))); serr == nil && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs
}
