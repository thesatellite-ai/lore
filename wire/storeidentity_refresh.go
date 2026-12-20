package wire

// storeidentity_refresh.go — every store clone on this machine follows the
// identity set in lore's config (devco:D-1170, H-431). `lore identity set`
// wrote the new identity into config.yaml only: the personal store clone
// kept the address an older lore had made up from the OS user and the host
// name (alice@laptop.local) until a write to that store ran, and `lore fix`
// reached only the stores of the repo it ran in. Now both walk every clone
// under ~/.lore/stores with the one clone rule (git.EnsureCloneIdentity):
//
//	lore identity set ─▶ config.yaml ─▶ refreshCloneIdentities
//	lore fix (any repo) ─▶ "store clone identities" step ─▶ refreshCloneIdentities
//	   each whole clone lore made (never a person's own, `lore store use`)
//	   ─▶ the identity storeSigner.cloneIdentity gives its origin:
//	        org store       orgs.<org>.identity
//	        personal store  setups.<name>.identity of the setup that owns it,
//	                        else the top-level identity:
//	        other store     the identity set in lore's config
//	   ─▶ written when the clone has no user.email of its own, the one lore
//	      recorded writing, or a made-up user@host; any other user.email is
//	      the person's choice for that store and stays

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/git"
	opsdoctor "github.com/thesatellite-ai/lore/ops/doctor"
)

// refreshCloneIdentities gives every store clone lore made on this machine
// the identity lore signs its commits with, by the clone rule (see the file
// comment). It returns one line per clone written (or, dry, that would be),
// cloneIdentityLine without the command prefix. A clone that cannot be read
// is skipped: doctor's store_identity check names it.
func (a *App) refreshCloneIdentities(ctx context.Context, dry bool) ([]string, error) {
	found, err := git.ScanClones(a.opts.Home)
	if err != nil {
		return nil, err
	}
	who := storeIdentityFunc(a.opts)
	var out []string
	for _, f := range found {
		if f.Own || f.State != git.CloneWhole || strings.TrimSpace(f.Origin) == "" {
			continue
		}
		dir := f.Paths.Dir
		want := who.cloneIdentity(ctx, f.Origin)
		if want.IsZero() {
			continue
		}
		ensure := git.EnsureCloneIdentity
		if dry {
			ensure = git.CloneIdentityDue
		}
		id, set, eerr := ensure(ctx, dir, want)
		if eerr != nil || !set {
			continue
		}
		out = append(out, strings.TrimPrefix(cloneIdentityLine(ctx, dir, id), CommandPrefix(ctx)))
	}
	return out, nil
}

// fixCloneIdentities is lore fix's store clone identities step
// (refreshCloneIdentities): it runs in every repo, as the old clones step
// does, since the clones are the machine's, not the repo's.
func (a *App) fixCloneIdentities(ctx context.Context, dry bool) opsdoctor.FixStep {
	st := opsdoctor.FixStep{Step: opsdoctor.StepCloneIdentities, Where: filepath.Join(a.opts.Home, git.StoresDir), Result: opsdoctor.ResultCurrent}
	lines, err := a.refreshCloneIdentities(ctx, dry)
	if err != nil {
		st.Failed, st.Result = true, err.Error()
		return st
	}
	if len(lines) == 0 {
		return st
	}
	st.Changed, st.Detail = true, lines
	verb := "set"
	if dry {
		verb = "would set"
	}
	st.Result = verb + " the git user of " + plural(len(lines), "store clone") + " to the identity set in lore's config"
	return st
}

// withCloneIdentities appends the store clone identities step to steps
// when it has something to say (a machine whose clones are current prints
// no extra line).
func (a *App) withCloneIdentities(ctx context.Context, dry bool, steps []opsdoctor.FixStep) []opsdoctor.FixStep {
	if st := a.fixCloneIdentities(ctx, dry); st.Result != opsdoctor.ResultCurrent {
		steps = append(steps, st)
	}
	return steps
}
