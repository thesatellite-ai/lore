package wire

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/identity"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/logic/agentdetect"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestMoveCarriesItsWritersActorRows (devco:D-1099, bug hunt H-363): an
// agent session writes notes in the repo; the person then moves them to a
// store, one with `lore move --id` and one with the bulk move. Before, the
// store got the notes and the mover's actor row only, so every reader saw
// the agent's bare act_ id (and doctor warned author_actor with a repair
// nobody could run). Now the agent's actor row (and its owner's) travels
// with the notes (it is the person's own agent, so the mover may add it).
func TestMoveCarriesItsWritersActorRows(t *testing.T) {
	for _, n := range agentdetect.AllowedNames(nil) {
		t.Setenv(n, "")
	}
	t.Setenv("LORE_HUMAN", "")
	t.Setenv("CODEX_THREAD_ID", "t-1099")
	orgURL := folderStoreAt(t, orgStoreID, rowfs.VisibilityInternal)
	studioURL := folderStoreAt(t, "sto_01a1a5aca7f57659be7320c5f4b71099", rowfs.VisibilityInternal)
	worksURL := folderStoreAt(t, "sto_01a1a5aca7f57659be7320c5f4b71100", rowfs.VisibilityInternal)
	repo := gitRepo(t)
	home := srcHome(t, "identity:\n  key: "+testEmail+"\n  name: Alice\n")
	open := func() *App { // the identity chain from config.yaml, so a detected agent is the writer
		t.Helper()
		a, oerr := New(Options{RepoDir: repo, Home: home,
			OrgStores: func(context.Context) ([]attach.Store, error) {
				return []attach.Store{{Name: "agency", URL: orgURL, Folder: "acme"}, {Name: "studio", URL: studioURL, Folder: "acme"}, {Name: "works", URL: worksURL, Folder: "acme"}}, nil
			},
			RepoIsClient: func(context.Context) (bool, error) { return false, nil }})
		if oerr != nil {
			t.Fatal(oerr)
		}
		t.Cleanup(func() { _ = a.Close() })
		return a
	}
	agent := open()
	withProject(t, agent)
	one := idOf(t, mustRun(t, agent, opsmemory.OpAdd, `{"body":"widget note one"}`))
	two := idOf(t, mustRun(t, agent, opsmemory.OpAdd, `{"body":"widget note two"}`))
	ast, err := agent.state(background())
	if err != nil {
		t.Fatal(err)
	}
	if ast.who.Kind != identity.KindAgent {
		t.Fatalf("fixture: the notes' writer is not a detected agent: %+v", ast.who)
	}
	writer := ast.actor
	_ = agent.Close()

	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("LORE_HUMAN", "1")
	person := open()
	pst, err := person.state(background())
	if err != nil {
		t.Fatal(err)
	}
	if pst.actor == writer {
		t.Fatal("fixture: the mover writes as the agent")
	}
	held := func(in store.Source, id ids.ID[ids.Actor]) bool {
		t.Helper()
		_, r, gerr := pst.eng.Get(background(), engine.Ref{Store: in, Table: schema.TableActors, ID: id.Any()})
		if gerr != nil && !errs.Has(gerr, errs.NotFound) {
			t.Fatal(gerr)
		}
		return gerr == nil && !r.Deleted
	}

	if held("studio", writer) || held("works", writer) {
		t.Fatal("fixture: a target store already holds the agent's actor row")
	}
	if _, err = run(t, person, opsmemory.OpMove, `{"id":"`+one+`","to":"studio"}`, true); err != nil {
		t.Fatalf("move one note: %v", err)
	}
	if !held("studio", writer) {
		t.Fatalf("[D-1099] lore move --id: studio holds the agent's note but not its writer's actor row %s", writer)
	}

	// the bulk move, into another store that holds no actor row of the agent
	tid, err := ids.ParseAny(two)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = person.MoveMany(background(), []engine.Ref{{Store: store.SourceRepo, Table: schema.TableMemories, ID: tid}}, "works", engine.MoveOptions{}); err != nil {
		t.Fatalf("bulk move: %v", err)
	}
	if !held("works", writer) {
		t.Fatalf("[D-1099] lore move --from: works holds the agent's note but not its writer's actor row %s", writer)
	}
}

// TestMoveNamesTheMoverInTheSourceStore (devco:D-1103, bug hunt H-365): a
// teammate writes notes in one store; the person, who never wrote there,
// moves them to another store, one with `lore move --id` and one with the bulk
// move. The move leaves deletion records in the source store naming the
// person as their writer; before, the source store got no actor row of the
// person, so its readers saw a bare act_ id (doctor's author_actor). Now
// the mover's own actor row is written there too, as a delete does.
func TestMoveNamesTheMoverInTheSourceStore(t *testing.T) {
	for _, n := range agentdetect.AllowedNames(nil) {
		t.Setenv(n, "")
	}
	t.Setenv("LORE_HUMAN", "1")
	orgURL := folderStoreAt(t, orgStoreID, rowfs.VisibilityInternal)
	opsURL := folderStoreAt(t, "sto_01a1a5aca7f57659be7320c5f4b71103", rowfs.VisibilityInternal)
	worksURL := folderStoreAt(t, "sto_01a1a5aca7f57659be7320c5f4b71104", rowfs.VisibilityInternal)
	labURL := folderStoreAt(t, "sto_01a1a5aca7f57659be7320c5f4b71105", rowfs.VisibilityInternal)
	repo := gitRepo(t)
	home := srcHome(t, "identity:\n  key: bob@example.com\n  name: Bob\n")
	open := func() *App {
		t.Helper()
		a, oerr := New(Options{RepoDir: repo, Home: home,
			OrgStores: func(context.Context) ([]attach.Store, error) {
				return []attach.Store{{Name: "agency", URL: orgURL, Folder: "acme"}, {Name: "ops", URL: opsURL, Folder: "acme"}, {Name: "works", URL: worksURL, Folder: "acme"}, {Name: "lab", URL: labURL, Folder: "acme"}}, nil
			},
			RepoIsClient: func(context.Context) (bool, error) { return false, nil }})
		if oerr != nil {
			t.Fatal(oerr)
		}
		t.Cleanup(func() { _ = a.Close() })
		return a
	}
	teammate := open()
	withProject(t, teammate)
	one := idOf(t, mustRun(t, teammate, opsmemory.OpAdd, `{"body":"gadget note one","to":"ops"}`))
	two := idOf(t, mustRun(t, teammate, opsmemory.OpAdd, `{"body":"gadget note two","to":"lab"}`))
	_ = teammate.Close()

	// the person on the same machine's clones (the teammate's rows not yet
	// pushed make no difference to the move)
	if err := os.WriteFile(filepath.Join(home, ConfigFile), []byte("identity:\n  key: "+testEmail+"\n  name: Alice\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	person := open()
	pst, err := person.state(background())
	if err != nil {
		t.Fatal(err)
	}
	held := func(in store.Source, id ids.ID[ids.Actor]) bool {
		t.Helper()
		_, r, gerr := pst.eng.Get(background(), engine.Ref{Store: in, Table: schema.TableActors, ID: id.Any()})
		if gerr != nil && !errs.Has(gerr, errs.NotFound) {
			t.Fatal(gerr)
		}
		return gerr == nil && !r.Deleted
	}
	if held("ops", pst.actor) {
		t.Fatal("fixture: the source store already holds the mover's actor row")
	}
	if _, err = run(t, person, opsmemory.OpMove, `{"id":"`+one+`","to":"works"}`, true); err != nil {
		t.Fatalf("move one note: %v", err)
	}
	if !held("ops", pst.actor) {
		t.Fatalf("[D-1103] lore move --id: the deletion record in ops names the mover %s, and ops holds no actor row for them", pst.actor)
	}

	// the bulk move, out of another store the person never wrote in
	tid, err := ids.ParseAny(two)
	if err != nil {
		t.Fatal(err)
	}
	if held("lab", pst.actor) {
		t.Fatal("fixture: lab already holds the mover's actor row")
	}
	if _, err = person.MoveMany(background(), []engine.Ref{{Store: "lab", Table: schema.TableMemories, ID: tid}}, "works", engine.MoveOptions{}); err != nil {
		t.Fatalf("bulk move: %v", err)
	}
	if !held("lab", pst.actor) {
		t.Fatalf("[D-1103] lore move --from: the deletion record in lab names the mover %s, and lab holds no actor row for them", pst.actor)
	}
}
