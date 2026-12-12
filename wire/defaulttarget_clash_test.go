package wire

import (
	"context"
	"testing"

	"github.com/thesatellite-ai/lore/logic/orgresolve"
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
