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

// placedStoreWideTables are the synced store-wide tables (no project_id)
// whose rows a write places itself, each with why. Every other one is a
// settings table a person writes with a default place and must be in
// routeSettingKinds (TestRouteSettingKindsCoverStoreWideTables).
var placedStoreWideTables = map[row.Table]string{
	schema.TableActors:           "identity: the actor row is written beside the row it signs",
	schema.TableProjects:         "written by init and link with the repo they bind",
	schema.TableMachines:         "identity: written by setup for this machine",
	schema.TableInvites:          "roster: member commands place it in the org folder",
	schema.TableTeamContacts:     "roster: team commands place it beside the team",
	schema.TableActorContacts:    "identity: written beside the actor",
	schema.TableActorPeriods:     "identity: written beside the actor",
	schema.TableRoles:            "roster: org commands place it in the org folder",
	schema.TableContactTypes:     "roster: org commands place it in the org folder",
	schema.TableKindFields:       "written beside its kind, wherever that lives",
	schema.TableMetaValues:       "written beside its key, wherever that lives",
	schema.TableScopes:           "follows the repo's identity rows (RepoHomeStore, devco D-736): repo_id names its repos row",
	schema.TableKnowledgeRefs:    "join rows written beside the row they belong to",
	schema.TableRuleVerifierRefs: "join rows written beside the rule they belong to",
}

// TestRouteSettingKindsCoverStoreWideTables (devco:D-1090, owner decision
// 17): a store-wide settings table left out of routeSettingKinds defaults
// to the code repo in a linked repo that ran lore init, as vars, policies,
// resource kinds, resources, metadata keys and secret rules did.
func TestRouteSettingKindsCoverStoreWideTables(t *testing.T) {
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
		_, note := routeKinds[d.Name]
		_, setting := routeSettingKinds[d.Name]
		_, placed := placedStoreWideTables[d.Name]
		if note && setting {
			t.Errorf("table %s is both a note kind and a settings kind", d.Name)
		}
		if !perProject && !note && !setting && !placed {
			t.Errorf("store-wide table %s is no routed settings kind: a write with no --to in a linked repo writes the code repo, not the linked folder (add it to routeSettingKinds, or to placedStoreWideTables with why)", d.Name)
		}
	}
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
	tables := []row.Table{schema.TableMemories, schema.TableTags, schema.TableCommitLinks, schema.TableTaskViews, schema.TableTaskTemplates}
	for t := range routeSettingKinds { // devco:D-1090: settings follow the link too
		tables = append(tables, t)
	}
	for _, table := range tables {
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

// TestDefaultTargetSettingsWithNoLinkKeepTheirPlace (devco:D-1090): a
// settings write follows a link that is there; where F14 refuses a note
// for want of one (a client repo with no linked project) the settings
// write keeps its place (this repo's home), as before settings were
// routed, and is never refused, nor is the repo write guard (notes only)
// run on it.
func TestDefaultTargetSettingsWithNoLinkKeepTheirPlace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	home, dir := orgTestRepo(t, "https://github.com/client/app", orgTestConfig)
	r := StandaloneOrgResolution(home, dir)
	if _, err := r.DefaultTarget(ctx, WriteQuery{Table: schema.TableMemories, Text: "a note"}); err == nil {
		t.Fatal("a memory in a client repo with no link was not refused")
	}
	for table := range routeSettingKinds {
		got, err := r.DefaultTarget(ctx, WriteQuery{Table: table, Text: "a setting"})
		if err != nil || got != "" {
			t.Errorf("%s in a client repo with no link: DefaultTarget = %q, %v; want \"\" (its place as before), no refusal", table, got, err)
		}
		if gerr := r.GuardRepoWrite(ctx, WriteQuery{Table: table, Text: "a setting"}, false); gerr != nil {
			t.Errorf("%s: the repo write guard refused a settings row: %v", table, gerr)
		}
	}
}
