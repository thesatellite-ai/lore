package wire

// committedpolicy.go — devco:D-1175 (bug hunt H-436, issue #79): the
// settings that shape a repo's committed files are read from the repo's
// own committed rows only.
//
//	repo with a .lore folder (a committed .lore/LORE.md), linked or not,
//	also once its notes all moved to the linked folder (D-1178)
//	  context.targets, context.profiles, the LORE.md budgets
//	    ─▶ engine.OwnPolicy(repo): the rows in .lore/data, nothing else
//	       (a linked store folder, an org folder, config.yaml policies:
//	        exist on some machines only)
//	repo with no .lore folder (a linked repo: private render only)
//	    ─▶ engine.Policy: every attached store, as before

import (
	"context"
	"strings"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/store"
)

// HasCommittedRender reports whether this App's repo commits the files
// lore renders (.lore/LORE.md and its pointer and rule files), so the
// settings that shape them are its own committed rows: a .lore folder at
// its lore root, the one test render itself writes a LORE.md by
// (renderhost noRepoFileOf, UntouchedRepo). A linked repo with no .lore
// folder gets the private render only (D-429, D-481).
//
// Why (devco:D-1178, bug hunt H-439, owner rule "tracked outputs identical
// on every machine"): a linked repo whose notes all moved to its folder
// (`lore store adopt --move`, D-736) still renders a committed .lore/LORE.md
// while it has a .lore folder; reading its settings from the folder then
// made that committed file follow whatever the machine attached (the
// folder, an org folder, config.yaml policies:), so the settings that
// shape it stay in the repo, linked or not.
func (a *App) HasCommittedRender(_ context.Context) bool {
	if a == nil || a.opts.RepoDir == "" {
		return false
	}
	return loreFolderAt(a.loreRootFrom(a.opts.RepoDir))
}

// CommittedPolicy is the policy set the committed render reads from eng
// (this App's repo engine): the repo's own rows when the repo has a
// committed render (engine.OwnPolicy), else every attached store's
// (engine.Policy), so two clones of one commit render the same files
// whatever stores, links and config.yaml their machines have.
func (a *App) CommittedPolicy(ctx context.Context, eng *engine.Engine) (policy.Set, error) {
	if a.HasCommittedRender(ctx) {
		return eng.OwnPolicy(ctx, store.SourceRepo)
	}
	return eng.Policy(ctx, store.SourceRepo)
}

// StoreOnlyTargetsNote is the line render and directive install print in a
// repo with a committed render whose own rows set no context.targets while
// a store this machine attaches (the linked folder, the org folder) or
// this machine's config.yaml does: that value no longer chooses the
// committed targets (devco:D-1175), and the line says how to list the
// tools in the repo for every clone. "" when there is nothing to say.
func (a *App) StoreOnlyTargetsNote(ctx context.Context, eng *engine.Engine) string {
	if !a.HasCommittedRender(ctx) {
		return ""
	}
	own, err := eng.OwnPolicy(ctx, store.SourceRepo)
	if err != nil {
		return ""
	}
	if _, set := own.ContextTargets(); set {
		return ""
	}
	all, err := eng.Policy(ctx, store.SourceRepo)
	if err != nil {
		return ""
	}
	names, set := all.ContextTargets()
	if !set {
		return ""
	}
	where := "a store this machine reads"
	if e, ok := all.Get(policy.KeyContextTargets); ok && e.Level == policy.LevelMachine {
		where = "this machine's config.yaml"
	}
	key := string(policy.KeyContextTargets)
	return key + " = " + strings.Join(names, ", ") + " is set in " + where + ", not in the repo, so it does not choose the targets of the committed .lore/LORE.md (every clone of the repo must render it the same); list the tools for every clone with: lore render --add-target " + strings.Join(names, ",")
}
