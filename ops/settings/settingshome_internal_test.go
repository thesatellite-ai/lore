package settings

import (
	"context"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// settingsHomeEnv is a linked repo that ran `lore init` and still holds
// rows of its own: RepoHomeStore keeps the repo store (devco D-736 moves it
// only once .lore/data holds no project row), while the one default-target
// resolution (wire.App.SettingsHomeStore) routes a settings write to the
// linked folder.
type settingsHomeEnv struct {
	homeEnv
	asked []row.Table
}

func (e *settingsHomeEnv) RepoHomeStore(context.Context) (store.Source, bool, error) {
	return store.SourceRepo, false, nil
}

func (e *settingsHomeEnv) SettingsHomeStore(_ context.Context, table row.Table) (store.Source, error) {
	e.asked = append(e.asked, table)
	return "acme/demo-app", nil
}

// TestSettingsWritesFollowTheDefaultTarget (devco:D-1090, owner decision
// 17, hunt H-355): in a linked repo that still holds rows of its own, a
// settings write with no --to lands where the default-target resolution
// routes it (the linked folder), asked with the table it writes; --to
// still wins. Before, ops/settings asked only RepoHomeStore and wrote the
// code repo's .lore/data.
func TestSettingsWritesFollowTheDefaultTarget(t *testing.T) {
	ctx := context.Background()
	pid, err := ids.New[ids.Project]()
	if err != nil {
		t.Fatal(err)
	}
	env := &settingsHomeEnv{homeEnv: homeEnv{home: "acme/demo-app", project: pid}}
	o := ops{env: env}

	if _, err = o.allow(ctx, AllowIn{File: "config.yaml", Rule: "generic-password", Reason: "a fixture", MatchHash: "sha256:0123456789abcdef"}); err != nil {
		t.Fatalf("secrets allow --file: %v", err)
	}
	if _, err = o.ruleOff(ctx, RuleOffIn{RuleID: "generic-password", Reason: "too noisy"}); err != nil {
		t.Fatalf("secrets rule off: %v", err)
	}
	if len(env.created) != 2 || env.created[0] != "acme/demo-app" || env.created[1] != "acme/demo-app" {
		t.Fatalf("settings writes landed in %v, want the linked folder acme/demo-app twice", env.created)
	}
	if len(env.asked) != 2 || env.asked[0] != schema.TableSecretAllows || env.asked[1] != schema.TableSecretRules {
		t.Fatalf("SettingsHomeStore asked for %v, want secret_allows then secret_rules", env.asked)
	}
	for _, table := range []row.Table{schema.TableVars, schema.TablePolicies, schema.TableKinds, schema.TableResources, schema.TableMetaKeys} {
		if got, herr := o.home(ctx, "", table); herr != nil || got != "acme/demo-app" {
			t.Errorf("home(%s) = %q, %v; want the linked folder", table, got, herr)
		}
	}
	if got, herr := o.home(ctx, string(store.SourceRepo), schema.TableVars); herr != nil || got != store.SourceRepo {
		t.Fatalf("home(--to repo) = %q, %v; an explicit --to wins", got, herr)
	}
}
