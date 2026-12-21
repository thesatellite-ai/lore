package wire

// toolprofiles_shared.go — devco:D-1168 (bug hunt H-429): the tool profiles
// a repo's committed context.profiles setting defines take part in every
// registry that picks the repo's tracked tool files (render, directive
// install, policy set context.targets), so two clones whose config.yaml
// define a profile differently still wire the same files
// (logic/toolprofile/shared.go).

import (
	"context"
	"strings"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/logic/toolprofile"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/store"
)

// SharedToolProfiles reads the effective context.profiles setting of eng's
// repo as profile definitions. A broken item, or one profile defined twice
// differently, fails closed (E_CONFIG_INVALID): which files a profile
// writes must never depend on which item is read.
func SharedToolProfiles(ctx context.Context, eng *engine.Engine) ([]toolprofile.Profile, error) {
	set, err := eng.Policy(ctx, store.SourceRepo)
	if err != nil {
		return nil, err
	}
	return sharedProfilesOf(set)
}

// CommittedToolProfiles is SharedToolProfiles read from the repo's own
// committed rows when the repo has a committed render (CommittedPolicy,
// devco:D-1175): a context.profiles row in a linked store folder exists on
// the machines that attach it only.
func (a *App) CommittedToolProfiles(ctx context.Context, eng *engine.Engine) ([]toolprofile.Profile, error) {
	set, err := a.CommittedPolicy(ctx, eng)
	if err != nil {
		return nil, err
	}
	return sharedProfilesOf(set)
}

// sharedProfilesOf parses set's context.profiles items.
func sharedProfilesOf(set policy.Set) ([]toolprofile.Profile, error) {
	shared, err := toolprofile.ParseShared(set.Strings(policy.KeyContextProfiles))
	if err != nil {
		key := string(policy.KeyContextProfiles)
		return nil, errs.Wrap(errs.ConfigInvalid, "the repo's "+key+" setting: "+strings.ReplaceAll(err.Error(), "\n", "; "), err).
			WithHint("see it with: lore policy show --id " + key + "; set it again with: lore policy set --key " + key + " --value '<name>;pointer_file=<file>;import=<at|read|mdc|none>' --yes")
	}
	return shared, nil
}

// ToolProfilesOfRepo is ToolProfiles with the repo's committed definitions
// laid over them (toolprofile.WithShared). eng is the repo's open engine;
// nil (no repo to read) gives the user's own profiles alone.
func (a *App) ToolProfilesOfRepo(ctx context.Context, eng *engine.Engine) ([]toolprofile.Profile, error) {
	user, err := a.ToolProfiles(ctx)
	if err != nil || eng == nil {
		return user, err
	}
	shared, err := a.CommittedToolProfiles(ctx, eng)
	if err != nil {
		return nil, err
	}
	return toolprofile.WithShared(user, shared), nil
}

// RepoToolProfiles implements settings.RepoToolProfiler: ToolProfilesOfRepo
// over this App's repo, or the user's own profiles alone when the repo
// store does not open (a broken setting fails closed).
func (a *App) RepoToolProfiles(ctx context.Context) ([]toolprofile.Profile, error) {
	eng, err := a.Engine(ctx)
	if err != nil {
		if errs.Has(err, errs.ConfigInvalid) {
			return nil, err
		}
		eng = nil
	}
	return a.ToolProfilesOfRepo(ctx, eng)
}
