package wire

import (
	"context"
	"os"
	"testing"

	"github.com/thesatellite-ai/lore/logic/orgresolve"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// unroutedProjectTables are the per-project tables (a project_id field)
// whose create with no --to stays out of F14 on purpose, each with why.
// Every other one must be a routed kind (TestRouteKindsCoverProjectRows).
var unroutedProjectTables = map[row.Table]string{
	schema.TableRepos:          "written by init and link with the project they bind, never by a plain add",
	schema.TableTeams:          "roster: team commands place it in the org folder themselves",
	schema.TableProjectMembers: "roster: member commands place it beside the project row themselves",
}

// TestRouteKindsCoverProjectRows (devco D-1085): a per-project row a person
// adds with no --to goes where the other notes go. In a linked repo that is
// the linked folder; a table left out of routeKinds wrote the code repo
// (refused E_STORE_READ_ONLY when the repo keeps no lore data), as
// `lore tag add` did while the memory it tags went to the folder.
func TestRouteKindsCoverProjectRows(t *testing.T) {
	t.Parallel()
	for _, d := range schema.Builtin() {
		if !d.Synced || d.MachineLocal || !d.Kind.IsZero() {
			continue
		}
		perProject := false
		for _, f := range d.Fields {
			if f.Name == "project_id" {
				perProject = true
			}
		}
		_, routed := routeKinds[d.Name]
		_, kept := unroutedProjectTables[d.Name]
		if perProject && !routed && !kept {
			t.Errorf("table %s carries project_id but is no routed kind: a create with no --to in a linked repo writes the code repo, not the linked folder (add it to routeKinds, or to unroutedProjectTables with why)", d.Name)
		}
	}
}

// TestDefaultTargetLinkedSettingsRows (devco D-1085): in an own repo linked
// by its remote, tags, commit links, task views and task templates with no
// --to go to the linked folder's store, as a memory does.
func TestDefaultTargetLinkedSettingsRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const remote = "github.com/acme/svc"
	config := "orgs:\n  - name: acme\n    identity: {key: human:a@acme.com, name: A, handle: a}\n    own: [\"github.com/acme/*\"]\n    stores:\n      - url: https://github.com/acme/notes\n"
	home, dir := orgTestRepo(t, "https://"+remote, config)
	if err := os.RemoveAll(dir + "/.lore"); err != nil { // a repo with no lore files
		t.Fatal(err)
	}
	pid, err := orgresolve.RemoteProjectID(remote)
	if err != nil {
		t.Fatal(err)
	}
	links := remoteLinks{orgresolve.StaticLinks{Status: orgresolve.LinkStatusKnown, All: map[string][]orgresolve.Link{
		pid: {{Entry: "acme", StoreURL: "github.com/acme/notes", Folder: "svc", Remote: remote, Own: true}},
	}}}
	for _, table := range []row.Table{schema.TableMemories, schema.TableTags, schema.TableCommitLinks, schema.TableTaskViews, schema.TableTaskTemplates} {
		r := NewOrgResolution(home, dir, links)
		got, err := r.DefaultTarget(ctx, WriteQuery{Table: table, Text: "checkout"})
		if err != nil {
			t.Fatalf("%s: %v", table, err)
		}
		if got != store.Source("acme") {
			t.Errorf("%s: DefaultTarget = %q, want the linked folder's store acme (as a memory)", table, got)
		}
	}
}
