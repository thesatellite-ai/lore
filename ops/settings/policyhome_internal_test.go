package settings

import (
	"context"
	"testing"

	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/store"
)

// committedHomeEnv is homeEnv in a linked repo whose rendered files are
// committed (a .lore folder): wire.App's HasCommittedRender upgrade.
type committedHomeEnv struct {
	homeEnv
	committed bool
}

func (e *committedHomeEnv) HasCommittedRender(context.Context) bool { return e.committed }

// TestPolicyHomeCommittedRenderD1175 (devco:D-1175, bug hunt H-436): in a
// linked repo, `lore policy set --key context.targets` with no --to wrote
// the row into the linked store folder, which only the machines that
// attach it read, so the printed `lore policy set ... --yes` fixes chose
// the committed targets on one laptop only. A key that shapes the
// committed render goes to the repo there; every other key, an explicit
// --to and a repo with no committed render keep the linked folder.
func TestPolicyHomeCommittedRenderD1175(t *testing.T) {
	t.Parallel()
	const folder store.Source = "acme/app"
	ctx := context.Background()
	cases := []struct {
		name      string
		committed bool
		to        string
		key       policy.Key
		want      store.Source
	}{
		{"targets, committed render", true, "", policy.KeyContextTargets, store.SourceRepo},
		{"profiles, committed render", true, "", policy.KeyContextProfiles, store.SourceRepo},
		{"LORE.md budget, committed render", true, "", policy.KeyContextBudgetCodex, store.SourceRepo},
		{"private budget stays in the folder", true, "", policy.KeyContextBudgetInternal, folder},
		{"other key stays in the folder", true, "", policy.KeyOnDetect, folder},
		{"explicit --to wins", true, "acme/org", policy.KeyContextTargets, "acme/org"},
		{"no committed render: the folder", false, "", policy.KeyContextTargets, folder},
	}
	for _, c := range cases {
		o := ops{env: &committedHomeEnv{homeEnv: homeEnv{home: folder}, committed: c.committed}}
		got, err := o.policyHome(ctx, c.to, c.key)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got != c.want {
			t.Errorf("%s: policy write of %s goes to %q, want %q", c.name, c.key, got, c.want)
		}
	}
}
