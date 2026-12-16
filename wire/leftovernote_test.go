package wire

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/model/value"
	opsrow "github.com/thesatellite-ai/lore/ops/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestLeftoverNoteCountsOnlyWhatAMoveTakes (devco:D-1100, hunt H-364): a
// linked repo "still holds notes of its own" only for a live row of a
// kind the printed bulk move takes. A 0.1.17 tag the move leaves with its
// place (tags are routed, D-1085, but stay where they are on a move) kept
// the repo counted as holding notes: Project() answered the repo's own
// project while every write went to the folder, and `lore tag attach`
// missed the tag `lore tag add` had just written there. Every routed kind
// a bulk move leaves behind is checked, so a kind added to either list
// later cannot bring it back.
func TestLeftoverNoteCountsOnlyWhatAMoveTakes(t *testing.T) {
	t.Parallel()
	if isLeftoverNote(string(schema.TableTags)) {
		t.Fatal("[devco:D-1100] a tag counts as a note left in a linked repo; a bulk move leaves it with its place")
	}
	for table := range routeKinds {
		if got, want := isLeftoverNote(string(table)), opsrow.MovesInBulk(table); got != want {
			t.Errorf("[devco:D-1100] isLeftoverNote(%s) = %v; want %v (what lore row move --from does with it)", table, got, want)
		}
	}

	top := t.TempDir()
	write := func(table, id, body string) {
		t.Helper()
		dir := filepath.Join(top, ".lore", "data", table)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("projects", "prj_01999d119be87001ae3779b97f4a7c15", `{"_table":"projects","id":"prj_01999d119be87001ae3779b97f4a7c15","name":"demo-app"}`)
	write("tags", "tag_01999d119be87001ae3779b97f4a7c15", `{"_table":"tags","id":"tag_01999d119be87001ae3779b97f4a7c15","name":"legacy"}`)
	write("memories", "mem_01999d119be87001ae3779b97f4a7c16", `{"_table":"memories","id":"mem_01999d119be87001ae3779b97f4a7c16","_deleted":true}`)
	if orgcfg.HoldsNotes(top, isLeftoverNote) {
		t.Fatal("[devco:D-1100] a repo whose notes all moved (a tombstone, its project and a tag left) counts as holding notes")
	}
	if !orgcfg.HoldsNotes(top, isRoutedTable) {
		t.Fatal("the fixture's tag is no routed row; the test checks nothing")
	}
	write("memories", "mem_01999d119be87001ae3779b97f4a7c17", `{"_table":"memories","id":"mem_01999d119be87001ae3779b97f4a7c17","body":"still here"}`)
	if !orgcfg.HoldsNotes(top, isLeftoverNote) {
		t.Fatal("[devco:D-1100] a live memory in .lore/data no longer counts as a note left in the repo")
	}
}

// TestPlanLinkedRowsLeftTag (devco:D-1100): a tag a bulk move left in the
// repo, whose name the linked folder holds (the moved rows point at that
// one), goes with doctor --fix; moving it by id would make a second tag of
// the name. A tag the folder has no tag of its name stays, named with the
// move that takes it.
func TestPlanLinkedRowsLeftTag(t *testing.T) {
	t.Parallel()
	const (
		prj    = "prj_01a1f7820f317ea88e77193a2f5a98df"
		target = "acme/demo-app"
		named  = "tag_01a1af108f8670868b2d8157445678e1"
		alone  = "tag_01a1af108f8670868b2d8157445678e2"
	)
	k := func(id string) store.Key {
		t.Helper()
		return store.Key{Table: schema.TableTags, ID: mustAnyID(t, id)}
	}
	facts := linkedRowFacts{
		Holds:        func(store.Key, bool) bool { return false },
		FolderPolicy: func(string, string) (value.Value, bool) { return nil, false },
		FolderTag:    func(name string) bool { return name == "legacy" },
	}
	p := planLinkedRows([]linkedRowFile{{Key: k(named), TagName: "legacy"}, {Key: k(alone), TagName: "billing"}}, prj, "", target, facts)
	if len(p.Remove) != 1 || p.Remove[0].ID.String() != named {
		t.Errorf("[devco:D-1100] Remove = %v; want only %s (the folder holds a tag named legacy)", p.Remove, named)
	}
	if len(p.Kept) != 1 || !strings.Contains(p.Kept[0], "lore move --id "+alone+" --to "+target+" --yes") {
		t.Errorf("[devco:D-1100] Kept = %q; want %s named with the move that takes it", p.Kept, alone)
	}
	if strings.Contains(strings.Join(p.Kept, "\n"), named) {
		t.Errorf("[devco:D-1100] the tag the folder holds by name is offered a move that would make a second one: %q", p.Kept)
	}
}
