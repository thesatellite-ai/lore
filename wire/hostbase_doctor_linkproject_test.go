package wire

import (
	"testing"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
)

// TestLinkedProjectRowsRepointed (devco:D-1091, hunt H-354): a row an
// older lore wrote into a linked folder before the folder had its project
// row kept the repo's own project id; once the folder is the project of
// the linked repo, lists and lookups there miss it. Doctor finds exactly
// those rows (a row of the folder's project, and a subject row naming the
// repo's project on purpose, are left alone) and --fix points them at the
// folder's project, after which none is left.
func TestLinkedProjectRowsRepointed(t *testing.T) {
	t.Parallel()
	ctx := background()
	a, st, web := actorLockApp(t)
	repoPID, err := a.Project(ctx)
	if err != nil {
		t.Fatal(err)
	}
	repoRef, err := value.RefOf(repoPID.Any())
	if err != nil {
		t.Fatal(err)
	}
	tag := func(name string, project value.Ref) map[string]value.Value {
		n, terr := value.TextOf(name)
		if terr != nil {
			t.Fatal(terr)
		}
		return map[string]value.Value{repoProjectField: project, "name": n}
	}
	// written before the folder has a project row: the repo's id stays
	old, err := st.eng.Create(ctx, web, schema.TableTags, tag("legacy", repoRef))
	if err != nil {
		t.Fatal(err)
	}
	folderRef, err := a.rosterProject(ctx, st, web, "web")
	if err != nil {
		t.Fatal(err)
	}
	if folderRef.String() == repoPID.String() {
		t.Fatalf("the folder's project is the repo's own id %s; the test needs two", repoPID)
	}
	// written after, with the folder's project (what placeFolderProject gives it)
	if _, err := st.eng.Create(ctx, web, schema.TableTags, tag("current", folderRef)); err != nil {
		t.Fatal(err)
	}

	got, err := linkedProjectRows(ctx, st.eng, web, repoPID.String())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != old.Row.ID || got[0].Table != schema.TableTags {
		t.Fatalf("[devco:D-1091] rows of %s with the repo's id = %+v; want only the legacy tag %s", web, got, old.Row.ID)
	}

	fpid, err := ids.Parse[ids.Project](folderRef.ID().String())
	if err != nil {
		t.Fatal(err)
	}
	n, err := a.fixLinkedProject(ctx, st, web, fpid, got)
	if err != nil || n != 1 {
		t.Fatalf("[devco:D-1091] fixLinkedProject = %d, %v; want 1 row pointed at the folder's project", n, err)
	}
	if left, lerr := linkedProjectRows(ctx, st.eng, web, repoPID.String()); lerr != nil || len(left) != 0 {
		t.Fatalf("[devco:D-1091] after --fix, rows with the repo's id: %+v, %v; want none", left, lerr)
	}
	_, r, err := st.eng.Get(ctx, engine.Ref{Store: web, Table: schema.TableTags, ID: old.Row.ID})
	if err != nil {
		t.Fatal(err)
	}
	if p := fieldText(r, repoProjectField); p != fpid.String() {
		t.Fatalf("[devco:D-1091] the legacy tag's project after --fix = %s; want the folder's %s", p, fpid)
	}
}
