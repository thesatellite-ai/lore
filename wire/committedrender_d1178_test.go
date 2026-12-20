package wire

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	opsstores "github.com/thesatellite-ai/lore/ops/stores"
	"github.com/thesatellite-ai/lore/schema"
)

// d1178Policy is a live policies row of key with a text value.
func d1178Policy(t *testing.T, key, val string) row.Row {
	t.Helper()
	id, err := ids.New[ids.Policy]()
	if err != nil {
		t.Fatal(err)
	}
	k, err := value.TextOf(key)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := value.TextOf("repo")
	if err != nil {
		t.Fatal(err)
	}
	v, err := value.TextOf(val)
	if err != nil {
		t.Fatal(err)
	}
	actor, err := ids.Parse[ids.Actor](testActor)
	if err != nil {
		t.Fatal(err)
	}
	return row.Row{Table: schema.TablePolicies, ID: id.Any(), HLC: hlc.Next(hlc.HLC{}, time.Now(), actor), Fields: map[string]value.Value{policyKeyField: k, policyScopeField: sc, policyValueField: v}}
}

// TestAdoptLeavesCommittedRenderPoliciesD1178 (devco:D-1178, bug hunt
// H-439): `lore store adopt` (and --move) copies every policy of the repo
// to the folder but the ones that shape the repo's committed files
// (context.targets, the LORE.md budgets): those stay in the repo, named
// with why, so the committed render reads the same rows on every clone.
func TestAdoptLeavesCommittedRenderPoliciesD1178(t *testing.T) {
	targets := d1178Policy(t, "context.targets", "codex")
	budget := d1178Policy(t, "context.budget.codex", "12000")
	retention := d1178Policy(t, "trash.retention_days", "365")
	gone := d1178Policy(t, "context.targets", "cursor")
	gone.Deleted = true
	for _, c := range []struct {
		r    row.Row
		want bool
	}{{targets, true}, {budget, true}, {retention, false}, {gone, false}} {
		if got := committedRenderPolicy(c.r); got != c.want {
			t.Errorf("committedRenderPolicy(%s) = %v, want %v", fieldText(c.r, policyKeyField), got, c.want)
		}
	}
	pid, err := ids.New[ids.Project]()
	if err != nil {
		t.Fatal(err)
	}
	var out opsstores.AdoptOut
	rows := []adoptRow{{r: targets, file: true}, {r: budget, file: true}, {r: retention, file: true}}
	changes, adopted, err := adoptChanges(context.Background(), rows, nil, pid, &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Row.ID != retention.ID {
		t.Errorf("adopt writes %d rows to the folder, want only the trash.retention_days policy", len(changes))
	}
	if len(adopted) != 1 || adopted[0].ID != retention.ID {
		t.Errorf("adopt --remove-source would remove %v, want only the trash.retention_days policy", adopted)
	}
	if left := strings.Join(out.Left, "\n"); !strings.Contains(left, "policies: 2 rows ("+adoptCommittedRenderWhy+")") {
		t.Errorf("adopt does not say the committed-render settings stay:\n%s", left)
	}
}

// TestHasCommittedRenderFollowsTheLoreFolderD1178 (devco:D-1178): a repo
// commits its rendered files while it has a .lore folder, whatever its
// .lore/data holds (only _meta.json and settings once its notes moved to
// a linked folder); a repo with no .lore folder renders privately.
func TestHasCommittedRenderFollowsTheLoreFolderD1178(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	a := newTestApp(t, dir)
	if a.HasCommittedRender(context.Background()) {
		t.Errorf("a repo with no .lore folder has a committed render")
	}
	if err := os.MkdirAll(filepath.Join(dir, ".lore", "data"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".lore", "data", "_meta.json"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !a.HasCommittedRender(context.Background()) {
		t.Errorf("a repo whose .lore folder holds only _meta.json (notes moved to a linked folder) has no committed render")
	}
}
