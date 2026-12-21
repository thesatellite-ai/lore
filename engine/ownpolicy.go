package engine

import (
	"context"
	"slices"

	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// OwnPolicy is the policy set the policies rows of src alone give: no
// other attached store and no machine entry (config.yaml policies:) take
// part, and a src that is not attached sets nothing.
//
// Why (devco:D-1175, bug hunt H-436): the settings that shape a repo's
// committed files (context.targets, context.profiles, the budgets of
// .lore/LORE.md) must read the same on every clone of a commit. A store
// folder a repo is linked to, an org folder and this machine's config.yaml
// are attached on some machines only, so a context.targets row in the
// linked folder made one laptop wire AGENTS.md, create .cursor/rules/ and
// delete a committed path rule file while a clean clone changed nothing.
// Policy (every store, stricter wins) stays the read of every other
// setting.
func (e *Engine) OwnPolicy(ctx context.Context, src store.Source) (policy.Set, error) {
	if !slices.Contains(e.order, src) {
		return policy.Resolve(nil)
	}
	rows, err := e.List(ctx, src, schema.TablePolicies)
	if err != nil {
		return policy.Set{}, errs.Prefix("read the "+string(schema.TablePolicies)+" rows of store "+string(src), err)
	}
	level := levelOf(e.stores[src])
	entries := make([]policy.Entry, 0, len(rows))
	for _, r := range rows {
		en, perr := policy.EntryFromRow(level, r)
		if perr != nil {
			return policy.Set{}, perr
		}
		entries = append(entries, en)
	}
	return policy.Resolve(entries)
}
