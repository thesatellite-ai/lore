package wire

import (
	"context"

	"github.com/thesatellite-ai/lore/op"
	opssettings "github.com/thesatellite-ai/lore/ops/settings"
)

// attachRefusalFolders attaches, for this one command, the store folder of
// every note the repo's last leak refusal names that this repo does not
// attach, before `lore leaks allow --from-refusal` reads them (#265). Why:
// the leak guard indexes every folder of the org's stores, so it refuses
// a passage of a note in a folder (or a second company store) the repo is
// not linked to; `lore show <id>` found that note by id (idfolder.go), but
// --from-refusal skipped it as "gone, nothing to allow", leaving
// `git commit --no-verify` as the only way through. Each note id goes
// through the same by-id lookup; a note no folder holds stays skipped as
// before. Any other operation: nothing.
func (a *App) attachRefusalFolders(ctx context.Context, e op.Entry, d op.Decoder) {
	if e.Spec().Name != opssettings.OpLeaksAllow {
		return
	}
	in, err := e.Decode(d)
	if err != nil {
		return
	}
	if from, _ := in.Bool("from_refusal"); !from {
		return // --note is arg 0: attachFolderOfID found it already
	}
	ref, ok, err := a.LastLeakRefusal(ctx)
	if err != nil || !ok {
		return // the operation reports a missing or damaged refusal itself
	}
	done := map[string]bool{}
	for _, p := range ref.Passages {
		if done[p.Note] {
			continue
		}
		done[p.Note] = true
		_, _ = a.attachFolderOfRow(ctx, p.Note) // found here already, or nowhere: nothing to attach
	}
}
