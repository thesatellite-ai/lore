package wire

// branchlayer_doctor.go — `lore doctor` on branch layers (BRANCH_LAYERS
// 10, 12): one note naming the open layers of this repo's project folder
// (merged ones offered for landing, orphaned ones for land or drop), and
// a warning for a layer whose last write is older than 90 days. It reads
// only what the store clone already holds (no fetch, no write).

import (
	"context"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/logic/branchlayer"
	"github.com/thesatellite-ai/lore/model/errs"
	opsbranch "github.com/thesatellite-ai/lore/ops/branch"
	"github.com/thesatellite-ai/lore/store"
)

// DoctorCheckBranchLayers is the branch layer check's name.
const DoctorCheckBranchLayers DoctorCheck = "branch-layers"

// oldLayerDays is the age past which doctor warns about an open layer.
const oldLayerDays = 90

// DoctorBranchLayers is the branch layer check; fix (doctor --fix, lore
// fix) removes the stray layer caches it lists (devco:D-411).
func (a *App) DoctorBranchLayers(ctx context.Context, fix bool) ([]DoctorFinding, error) {
	_, lb, name, err := a.branchTarget(ctx)
	if err != nil || lb == nil {
		return nil, nil // no project folder in a git store: nothing to say
	}
	strays, err := a.doctorStrayLayerCaches(ctx, lb, name, fix)
	if err != nil {
		return nil, err
	}
	entries, err := lb.gb.LayerList(ctx, lb.key.RepoKey, false)
	if err != nil || len(entries) == 0 {
		return strays, err
	}
	now := a.opts.Wall()
	var parts []string
	var out []DoctorFinding
	for _, e := range entries {
		what := e.Layer.Key.Branch + ": " + opsbranch.RowsText(tableCounts(e.Counts))
		if st, _ := codeState(ctx, lb, e.Layer); st != "" {
			what += ", " + st
		}
		parts = append(parts, what)
		if f, ok := sharedBranchLayer(lb, name, e); ok {
			out = append(out, f)
		}
		if last, terr := lb.gb.LayerTipTime(ctx, e.Layer); terr == nil && now.Sub(last) > oldLayerDays*24*time.Hour {
			out = append(out, DoctorFinding{Check: DoctorCheckBranchLayers, Level: DoctorWarning, Store: name,
				Message: "the notes of " + e.Layer.Key.Branch + " in " + e.Layer.Key.Folder + " were last written " + strconv.Itoa(int(now.Sub(last).Hours()/24)) + " days ago",
				Fix:     "lore branch land --branch " + e.Layer.Key.Branch + " (merged) or lore branch drop --branch " + e.Layer.Key.Branch})
		}
	}
	note := DoctorFinding{Check: DoctorCheckBranchLayers, Level: DoctorNote, Store: name,
		Message: strconv.Itoa(len(entries)) + " branch layer(s) open in " + lb.key.Folder + " (" + strings.Join(parts, "; ") + ")",
		Fix:     "lore branch list"}
	if offer := a.ciOffer(ctx, lb); offer != "" {
		out = append(out, DoctorFinding{Check: DoctorCheckBranchLayers, Level: DoctorNote, Store: name, Message: offer, Fix: "lore branch install-action --dry-run"})
	}
	return append(append([]DoctorFinding{note}, out...), strays...), nil
}

// doctorStrayLayerCaches is one finding per stray layer cache
// (strayLayerCaches): a warning naming the branch and the folder, removed
// with fix.
func (a *App) doctorStrayLayerCaches(ctx context.Context, lb *layerBackend, name store.Source, fix bool) ([]DoctorFinding, error) {
	strays, err := strayLayerCaches(ctx, a.opts.Home, lb)
	if err != nil || len(strays) == 0 {
		return nil, err
	}
	out := make([]DoctorFinding, 0, len(strays))
	for _, b := range strays {
		dir := layerCacheFolder(a.opts.Home, lb, b)
		f := DoctorFinding{Check: DoctorCheckBranchLayers, Level: DoctorWarning, Store: name,
			Message: "stray layer cache of " + b + " (no open layer of an isolated branch reads it): " + dir,
			Fix:     "lore doctor --fix removes it (lore fix too, in a repo with notes of its own)"}
		if fix {
			if rerr := os.RemoveAll(dir); rerr != nil {
				return nil, errs.FileIO("remove a stray layer cache", dir, rerr)
			}
			f.Fixed = true
		}
		out = append(out, f)
	}
	return out, nil
}

// sharedBranchLayer is a warning for an open layer of this repo whose
// branch writes to the shared notes now (a long-lived name such as stag or
// production, the default branch, or lore branch share): its rows were
// written while the branch was isolated, and no read on that branch or on
// the default branch shows them any more. Doctor names the land line that
// moves them; it never moves them itself (devco:D-1053).
func sharedBranchLayer(lb *layerBackend, name store.Source, e git.LayerEntry) (DoctorFinding, bool) {
	b := e.Layer.Key.Branch
	if lb.decideErr != nil || e.Layer.Key.RepoKey != lb.key.RepoKey {
		return DoctorFinding{}, false // another repo of the folder: its default branch is not known here
	}
	d := branchMode(b, lb.code.Default, lb.settings)
	if d.Mode != branchlayer.Shared {
		return DoctorFinding{}, false
	}
	why := d.Reason().Label()
	if d.Rule != "" {
		why += " " + d.Rule
	}
	return DoctorFinding{Check: DoctorCheckBranchLayers, Level: DoctorWarning, Store: name,
		Message: b + " writes to the shared notes (" + why + "), but its branch layer in " + e.Layer.Key.Folder + " still holds " + opsbranch.RowsText(tableCounts(e.Counts)) + " written there earlier, hidden from every read on " + b + " and on " + lb.code.Default,
		Fix:     "lore branch land --branch " + b + " moves them to the shared notes (lore branch show --branch " + b + " lists them first)"}, true
}
