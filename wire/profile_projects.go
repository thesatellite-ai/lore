package wire

import (
	"context"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	opsmember "github.com/thesatellite-ai/lore/ops/member"
	"github.com/thesatellite-ai/lore/ops/profilestore"
	"github.com/thesatellite-ai/lore/schema"
)

// FindProject resolves a <project> reference of the member ops
// (TEAM_PROFILES 3.5) across every store the App can read: a project row
// lives in its own folder or repo, which the roster store does not hold
// (project_members.project_id is AllowDangling, 2.6), so the roster alone
// cannot resolve a name.
//
// Which App: the roster's (rosterApp), so outside a repo the store-only
// App answers with the org store it opened, and inside a repo the full
// App answers with every attached store. A prj_ id matches by id, anything
// else by exact name; copies of one row in several stores count once. With
// no row matching, a folder of any of the org's stores (orgFolders: names
// are unique across them, the id is the folder's _meta.json one) is the
// project, so a folder name works before the folder has a row. No match
// is E_NOT_FOUND naming the stores searched; a name two different projects share is
// E_PROJECT_NAME_COLLISION (fail closed: a membership never lands on a
// guessed project).
var _ opsmember.ProjectFinder = (*App)(nil)

// FindProject implements opsmember.ProjectFinder.
func (a *App) FindProject(ctx context.Context, ref string) (opsmember.Project, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return opsmember.Project{}, errs.New(errs.InvalidInput, "no project").WithHint("give a project name or prj_ id")
	}
	r, err := a.repoRoster(ctx)
	if err != nil {
		return opsmember.Project{}, err
	}
	x, done, err := a.rosterApp(ctx, r)
	if err != nil {
		return opsmember.Project{}, err
	}
	defer done()
	st, err := x.hookRowsState(ctx) // eng.List reads the row files (devco:D-1145: lore sync's private render check)
	if err != nil {
		return opsmember.Project{}, err
	}
	byID := strings.HasPrefix(ref, string(ids.PrefixProject)+actorIDSep)
	hits := map[ids.AnyID]row.Row{}
	for _, src := range st.eng.Stores() {
		rows, lerr := st.eng.List(ctx, src, schema.TableProjects)
		if lerr != nil {
			return opsmember.Project{}, lerr
		}
		for _, p := range rows {
			if p.Deleted {
				continue
			}
			if (byID && p.ID.String() == ref) || (!byID && fieldText(p, rosterFieldName) == ref) {
				hits[p.ID] = p
			}
		}
	}
	if len(hits) == 0 {
		// A folder of any store of the org is a project, row or not
		// (orgfolders.go): outside a repo the roster App attaches only the
		// org folder, in a linked repo only its own folder too.
		scan := x.orgFolders(ctx)
		if f, ok := scan.match(ref, byID); ok {
			return opsmember.Project{ID: f.ID, Name: f.Folder}, nil
		}
		return opsmember.Project{}, projectMissError(ref, scan.missDetail(), insideWorkTree(ctx, a.opts.RepoDir))
	}
	switch len(hits) {
	case 1:
		for _, p := range hits {
			id, perr := ids.As[ids.Project](p.ID)
			if perr != nil {
				return opsmember.Project{}, errs.Wrap(errs.Internal, "project id "+p.ID.String(), perr)
			}
			return opsmember.Project{ID: id, Name: fieldText(p, rosterFieldName)}, nil
		}
	}
	names := make([]string, 0, len(hits))
	for id := range hits {
		names = append(names, id.String())
	}
	slices.Sort(names)
	return opsmember.Project{}, errs.New(errs.ProjectNameCollision, "several projects are named "+ref+": "+strings.Join(names, ", ")).
		WithHint("name it by its prj_ id")
}

// ProjectName implements profilestore.ProjectNamer for the previews that
// list memberships (offboard, rejoin, actor show): FindProject by prj_ id,
// so the name comes from whichever attached store holds the project row.
// Anything that is not a prj_ id, or that FindProject cannot answer
// (no such row here, a store that cannot be read), is not found and the
// caller shows the id.
var _ profilestore.ProjectNamer = (*App)(nil)

// ProjectName implements profilestore.ProjectNamer.
func (a *App) ProjectName(ctx context.Context, id string) (string, bool) {
	if !strings.HasPrefix(id, string(ids.PrefixProject)+actorIDSep) {
		return "", false // FindProject would match a name; a label asks by id only
	}
	p, err := a.FindProject(ctx, id)
	if err != nil || p.Name == "" {
		return "", false
	}
	return p.Name, true
}

// projectMissError is FindProject's E_NOT_FOUND. A project lore init made
// lives in its repo's .lore/data, which only a command run inside that repo
// reads; outside a repo the old hint sent the admin to lore project list
// (which needs a repo) and to lore store folder add, which made a second,
// unrelated project of the same name (devco:J-10). So outside a repo the
// way on is to run the command again inside the project's repo, and the
// store folders are listed with lore store folder list.
func projectMissError(ref, searched string, inRepo bool) error {
	msg := "no project or store folder " + ref + " in the stores this command reads" + searched
	if inRepo {
		return errs.New(errs.NotFound, msg).
			WithHint("lore project list shows the projects and folders of the org; name one by its name or prj_ id, or make a store folder for it: lore store folder add --store <store> --folder " + ref)
	}
	return errs.New(errs.NotFound, msg+"; a project kept in a repo (the one lore init made) is read only from inside that repo").
		WithHint("run the same command again from inside the repo of " + ref + " (cd <repo>); lore store folder list shows the store folders that work from anywhere")
}
