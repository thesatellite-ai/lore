package wire

// batch_target.go — where a batch's writes go (devco:D-1052): `lore batch
// apply` and `lore docs import` name a code branch's notes (a branch
// layer) as their target before they write, with the --no-layer command
// that sends the same file to the shared notes; `lore batch undo` asks it
// to refuse putting a branch's rows back from another branch.

import (
	"context"

	opsbatch "github.com/thesatellite-ai/lore/ops/batch"
	"github.com/thesatellite-ai/lore/store"
)

// WriteTarget implements opsbatch.LayerTargeter: where a write with ctx
// to src goes, the test the layer wrapper's own Write makes (--no-layer,
// LORE_LAYER=off, the branch's mode). ok is false for a store with no
// branch layers (no layer wrapper) and on a detached HEAD, whose write is
// refused with its own hint.
func (a *App) WriteTarget(ctx context.Context, src store.Source) (opsbatch.Target, bool) {
	st, err := a.state(ctx)
	if err != nil {
		return opsbatch.Target{}, false
	}
	lb := layerOf(st.byName[src])
	if lb == nil {
		return opsbatch.Target{}, false
	}
	if !lb.writesToLayer(ctx) {
		return opsbatch.Target{}, true
	}
	if lb.code.Branch == "" {
		return opsbatch.Target{}, false
	}
	return opsbatch.Target{Layer: lb.code.Branch + " notes of " + lb.key.Folder, Branch: lb.code.Branch}, true
}

var _ opsbatch.LayerTargeter = (*App)(nil)
