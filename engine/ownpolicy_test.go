package engine

import (
	"context"
	"slices"
	"testing"

	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/store/memstore"
)

// TestOwnPolicyReadsOneStoreD1175 (devco:D-1175, bug hunt H-436, issue
// #79): the committed render read context.targets from every attached
// store and config.yaml, so a row in the store folder a repo is linked to
// (attached on one laptop only) made that laptop wire AGENTS.md, create
// .cursor/rules/ and delete a committed path rule file. OwnPolicy reads the
// rows of one store alone: no other store, no machine entry.
func TestOwnPolicyReadsOneStoreD1175(t *testing.T) {
	t.Parallel()
	const folder store.Source = "acme/app"
	targets := func(items ...string) []policy.Entry {
		vs := make([]value.Value, 0, len(items))
		for _, it := range items {
			vs = append(vs, txt(it))
		}
		v, err := value.ListOf(value.KindText, vs...)
		if err != nil {
			t.Fatal(err)
		}
		return []policy.Entry{{Level: policy.LevelMachine, Key: policy.KeyContextTargets, Value: v}}
	}
	f := setup(t,
		WithStore(Attached{Name: folder, Backend: memstore.NewData().Open(store.OpenOptions{}), Level: policy.LevelFolder}),
		WithMachinePolicy(targets("gemini_cli")))
	ctx := context.Background()
	row := func(items string) map[string]value.Value {
		v, err := value.JSONOf([]byte(items))
		if err != nil {
			t.Fatal(err)
		}
		return map[string]value.Value{"key": txt(string(policy.KeyContextTargets)), "scope": txt("repo"), "value": v}
	}
	if _, err := f.eng.Create(ctx, folder, schema.TablePolicies, row(`["codex","cursor"]`)); err != nil {
		t.Fatal(err)
	}
	all, err := f.eng.Policy(ctx, store.SourceRepo)
	if err != nil {
		t.Fatal(err)
	}
	if names, ok := all.ContextTargets(); !ok || !slices.Contains(names, "cursor") || !slices.Contains(names, "gemini_cli") {
		t.Fatalf("Policy (every store and the machine) = %v %v, want the folder's and the machine's targets", names, ok)
	}
	own, err := f.eng.OwnPolicy(ctx, store.SourceRepo)
	if err != nil {
		t.Fatal(err)
	}
	if names, ok := own.ContextTargets(); ok {
		t.Fatalf("OwnPolicy(repo) = %v: a store folder's or config.yaml's context.targets chose the repo's committed targets", names)
	}
	if _, err := f.eng.Create(ctx, store.SourceRepo, schema.TablePolicies, row(`["claude_code"]`)); err != nil {
		t.Fatal(err)
	}
	own, err = f.eng.OwnPolicy(ctx, store.SourceRepo)
	if err != nil {
		t.Fatal(err)
	}
	if names, ok := own.ContextTargets(); !ok || !slices.Equal(names, []string{"claude_code"}) {
		t.Fatalf("OwnPolicy(repo) = %v %v, want only the repo's own row [claude_code]", names, ok)
	}
	if set, err := f.eng.OwnPolicy(ctx, "not/attached"); err != nil {
		t.Fatal(err)
	} else if names, ok := set.ContextTargets(); ok {
		t.Fatalf("a store that is not attached set %v", names)
	}
}
