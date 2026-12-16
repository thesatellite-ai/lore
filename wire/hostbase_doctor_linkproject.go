package wire

// hostbase_doctor_linkproject.go — `lore doctor` on an own repo linked to a
// store folder whose rows there carry the repo's own project id
// (devco:D-1091, hunt H-354). Such a repo's project is the linked folder's
// (ownLinkedFolderProject), the id the engine gives every row written
// there once the folder has its project row (placeFolderProject). A row an
// older lore wrote before the folder had that row kept the repo's own id
// (_meta.json project_id), so a list or a lookup by name that filters by
// this project (tag attach, tag list, task lists) misses it. Doctor names
// them; only --fix points them at the folder's project, one update per
// row (never a silent rewrite):
//
//	own linked repo with no notes left in .lore/data (else the D-729
//	warning moves them first), folder open, repo id ≠ folder project
//	  ─▶ each live row of the folder whose project_id is the repo's id
//	     (tables whose project_id names the row's project; the subject
//	     tables, which name the project a row is about, are left alone)
//	     plain doctor  ─▶ one warning with the count and `lore doctor --fix`
//	     --fix         ─▶ project_id := the folder's project

import (
	"context"
	"fmt"

	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// doctorLinkedProjectWarning is the plain doctor line: %[1]s counts the
// rows, %[2]s is the linked folder, %[3]s the repo's own project id and
// %[4]s the folder's.
const doctorLinkedProjectWarning = "%[2]s holds %[1]s with this repo's own project id %[3]s instead of the folder's project %[4]s (written before the folder had its project row), so lists and lookups here (tags, tasks, every list of this project) miss them; point them at the folder's project with: lore doctor --fix"

// linkedProjectSubjectTables name the project a row is about, chosen by
// the writer (the engine's projectSubjectTables): their project_id is
// never the place's project, so doctor never repoints them.
var linkedProjectSubjectTables = map[row.Table]bool{
	schema.TableProjects:       true,
	schema.TableProjectMembers: true,
	schema.TableRepos:          true,
	schema.TableTeams:          true,
}

// linkedProjectRows are the live rows of the folder to that carry repoPID
// as their project (see the file comment), in table order.
func linkedProjectRows(ctx context.Context, eng *engine.Engine, to store.Source, repoPID string) ([]engine.Ref, error) {
	var out []engine.Ref
	for _, def := range schema.Builtin() {
		f, ok := def.Field(repoProjectField)
		if !ok || f.RefTable != schema.TableProjects || linkedProjectSubjectTables[def.Name] {
			continue
		}
		rows, err := eng.List(ctx, to, def.Name)
		if err != nil {
			return nil, fmt.Errorf("list %s of %s: %w", def.Name, to, err)
		}
		for _, r := range rows {
			if !r.Deleted && fieldText(r, repoProjectField) == repoPID {
				out = append(out, engine.Ref{Store: to, Table: def.Name, ID: r.ID})
			}
		}
	}
	return out, nil
}

// doctorLinkedProject is the D-1091 check: warn (plain doctor) or repoint
// (--fix) the rows of the linked folder that carry the repo's own id.
func (a *App) doctorLinkedProject(ctx context.Context, fix bool, warn, fixed func(string)) {
	eng, err := a.Engine(ctx)
	if err != nil {
		return
	}
	top := a.ownLinkedTop(ctx)
	if top == "" || orgcfg.HoldsNotes(top, isLeftoverNote) {
		return // notes still in .lore/data: the D-729 warning moves them first
	}
	if a.mayBeClientRepo(ctx) {
		return // a client repo keeps some kinds under its own project (F14)
	}
	repoPID, ok := repoMetaProjectID(top)
	if !ok {
		return
	}
	name := a.linkedFolderTarget(ctx, top)
	to, open := a.linkedFolderSource(ctx, eng, name)
	if !open {
		return
	}
	st, err := a.state(ctx)
	if err != nil {
		return
	}
	folderPID, err := folderProjectIDOf(ctx, st, to)
	if err != nil || folderPID.IsZero() || folderPID.String() == repoPID {
		return
	}
	refs, err := linkedProjectRows(ctx, eng, to, repoPID)
	if err != nil {
		warn("could not read the rows of " + name + ": " + err.Error())
		return
	}
	if len(refs) == 0 {
		return
	}
	if !fix {
		warn(fmt.Sprintf(doctorLinkedProjectWarning, plural(len(refs), "row"), name, repoPID, folderPID.String()))
		return
	}
	n, err := a.fixLinkedProject(ctx, st, to, folderPID, refs)
	if err != nil {
		warn(fmt.Sprintf("lore doctor --fix pointed %s of %s at the folder's project, then stopped: %v; run lore doctor --fix again", plural(n, "row"), name, err))
		return
	}
	fixed(fmt.Sprintf("pointed %s of %s at the folder's project %s instead of this repo's own id %s; lore sync sends the change", plural(n, "row"), name, folderPID.String(), repoPID))
}

// fixLinkedProject makes sure the folder has its project row (rosterProject:
// the folder's natural id), then points each row at it. It returns how
// many rows it changed.
func (a *App) fixLinkedProject(ctx context.Context, st *state, to store.Source, folderPID ids.ID[ids.Project], refs []engine.Ref) (int, error) {
	if _, err := a.rosterProject(ctx, st, to, st.folders[to]); err != nil {
		return 0, fmt.Errorf("the project row of %s: %w", to, err)
	}
	ref, err := value.RefOf(folderPID.Any())
	if err != nil {
		return 0, err
	}
	for i, r := range refs {
		_, err := st.eng.Update(ctx, r, map[string]value.Value{repoProjectField: ref})
		a.wrote(err)
		if err != nil {
			return i, fmt.Errorf("%s/%s: %w", r.Table, r.ID, err)
		}
	}
	return len(refs), nil
}
