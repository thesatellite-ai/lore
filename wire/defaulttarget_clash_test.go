package wire

import (
	"context"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/logic/orgresolve"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
	opsrule "github.com/thesatellite-ai/lore/ops/rule"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestDefaultTargetLinkedFolderBesideStoreRoot (devco:D-1086, hunt H-349):
// an own repo ran `lore store init --name acme` (its stores.yaml attaches
// the store root as acme) and was then linked to folder demo-app as its
// default. The open attaches the linked folder as acme/demo-app
// (renameOrgClashes), so a write with no --to must go there: "acme" is the
// store root, where the row was written while the output said it went to
// the linked folder, and a teammate whose clone keeps .lore/ (and so its
// stores.yaml) out of git never saw it.
func TestDefaultTargetLinkedFolderBesideStoreRoot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const remote = "github.com/acme/demo-app"
	config := "orgs:\n  - name: acme\n    identity: {key: human:a@acme.com, name: A, handle: a}\n    own: [\"github.com/acme/*\"]\n    stores:\n      - url: https://github.com/acme/notes\n        org_folder: org\n"
	home, dir := orgTestRepo(t, "https://"+remote, config)
	links := remoteLinks{orgresolve.StaticLinks{Status: orgresolve.LinkStatusKnown, All: map[string][]orgresolve.Link{
		"prj_1": {{Entry: "acme", StoreURL: "github.com/acme/notes", Folder: "demo-app", Remote: remote, Own: true, Default: true}},
	}}}
	q := WriteQuery{Table: schema.TableDecisions, Text: "a decision"}

	// no stores.yaml: the linked folder is attached under the bare org name
	if got, err := NewOrgResolution(home, dir, links).DefaultTarget(ctx, q); err != nil || got != store.Source("acme") {
		t.Fatalf("no stores.yaml: DefaultTarget = %q, %v; want acme", got, err)
	}

	// stores.yaml gives "acme" to the store root: the linked folder is acme/demo-app
	writeStoresYAML(t, dir, "stores:\n  - name: acme\n    url: https://github.com/acme/notes\n")
	r := NewOrgResolution(home, dir, links)
	got, err := r.DefaultTarget(ctx, q)
	if err != nil || got != store.Source("acme/demo-app") {
		t.Fatalf("store root attached as acme: DefaultTarget = %q, %v; want the linked folder acme/demo-app", got, err)
	}
	if r.Routed() == "" {
		t.Error("the routed write does not say why it went to the folder")
	}
}

// TestDoctorLinkedRootRows pins the doctor half of devco:D-1090: rows of
// this repo's project that an older lore filed in the root of the store
// stores.yaml attaches under the org's name are named, with the one move
// that puts them in the linked folder; a row in the linked folder, and a
// repo whose stores.yaml does not clash, give no finding.
func TestDoctorLinkedRootRows(t *testing.T) {
	t.Parallel()
	for _, clash := range []bool{false, true} {
		name := "linked only"
		if clash {
			name = "stores.yaml attaches the root too"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			orgURL := folderStoreAt(t, orgStoreID, rowfs.VisibilityInternal)
			repo := gitRepo(t)
			if clash {
				writeStoresYAML(t, repo, "stores:\n  - name: northwind\n    url: "+orgURL+"\n")
			}
			a := openWith(t, repo, Options{
				OrgStores: func(context.Context) ([]attach.Store, error) {
					return []attach.Store{{Name: "northwind", URL: orgURL, Folder: "acme"}, {Name: "northwind/org", URL: orgURL, Folder: "org"}}, nil
				},
				RepoIsClient: func(context.Context) (bool, error) { return false, nil },
			})
			withProject(t, a)
			pid, err := a.Project(background())
			if err != nil {
				t.Fatal(err)
			}
			// the folder row, and (with the clash) two rows where 0.1.91 filed them
			if _, err = run(t, a, opsmemory.OpAdd, `{"body":"in the linked folder","to":"northwind/acme"}`, true); err != nil {
				t.Fatal(err)
			}
			if clash {
				if _, err = run(t, a, opsmemory.OpAdd, `{"body":"filed in the root","to":"northwind/."}`, true); err != nil {
					t.Fatal(err)
				}
				if _, err = run(t, a, opsrule.OpAdd, `{"body":"a rule filed in the root","to":"northwind/."}`, true); err != nil {
					t.Fatal(err)
				}
			}
			got, err := a.DoctorLinkedRootRows(background())
			if err != nil {
				t.Fatal(err)
			}
			if !clash {
				if len(got) != 0 {
					t.Fatalf("no clash: got %+v, want no finding", got)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("got %d findings %+v, want 1", len(got), got)
			}
			f := got[0]
			wantFix := "lore move --from northwind/. --to northwind/acme --where project_id=" + pid.String() + " --dry-run"
			if f.Check != DoctorCheckLinkedRootRows || f.Level != DoctorWarning || !strings.HasPrefix(f.Fix, wantFix) ||
				!strings.Contains(f.Message, "2 row(s)") || !strings.Contains(f.Message, "memories 1, rules 1") {
				t.Fatalf("finding = %+v, want 2 rows (memories 1, rules 1) and fix %q", f, wantFix)
			}
		})
	}
}
