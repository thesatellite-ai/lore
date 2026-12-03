package wire

// coord_store_inbox.go — `lore inbox` over an org setup's stores with no
// code repo (devco:D-1070), the place run of `lore inbox --everywhere`.
//
//	Inbox, no code repo here, --setup <setup> (an --everywhere place)
//	   ─▶ the setup's org folders, grouped by store (as task next ranks
//	      them, coord_store_queue.go)
//	   ─▶ per store: its coordination world (signals ref, org identity),
//	      the inbox items of its rows; seen-marker per store clone
//
// Why: the inbox lived only in a code repo, so `lore inbox --everywhere`
// had nothing to read in a store; the tasks assigned to a person, the
// handoffs and gates they owe and the claims that expired are in the org
// stores, where task next already reads them from the home folder.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/op"
	opscoord "github.com/thesatellite-ai/lore/ops/coord"
)

// storeInboxAsked reports whether the inbox runs over the setup's org
// stores: an --everywhere place's run (everywhereStoreRead) with no code
// repo here and a setup named.
func (h standaloneCoord) storeInboxAsked(ctx context.Context) bool {
	marked, _ := ctx.Value(everywherePlaceKey{}).(bool)
	return marked && op.SetupOf(ctx) != "" && !inCodeRepo(ctx, h.a.opts.RepoDir)
}

// storeInbox is the inbox over the setup's org stores (see the file
// comment): every store's items, each store's own seen-marker.
func (h standaloneCoord) storeInbox(ctx context.Context, in opscoord.InboxIn) (opscoord.InboxOut, error) {
	a := h.a
	fs := oneOrg(a.orgFolders(ctx).Folders)
	if len(fs) == 0 {
		return opscoord.InboxOut{}, errs.New(errs.NotFound, "setup "+op.SetupOf(ctx)+" has no org store folder on this machine").
			WithHint("`lore store list --setup " + op.SetupOf(ctx) + "` lists the setup's stores")
	}
	cfg, _, err := orgcfg.LoadConfig(a.opts.Home)
	if err != nil {
		return opscoord.InboxOut{}, errs.Wrap(errs.Internal, "read config.yaml", err)
	}
	org := cfg.FindOrg(fs[0].Org)
	if org == nil {
		return opscoord.InboxOut{}, errs.New(errs.NotFound, "no org entry of config.yaml owns the store of "+fs[0].Label).
			WithHint("`lore org list` lists the org entries")
	}
	byStore := map[string][]orgFolder{}
	var order []string
	for _, f := range fs {
		k := placeKey(f.URL, f.Branch)
		if _, seen := byStore[k]; !seen {
			order = append(order, k)
		}
		byStore[k] = append(byStore[k], f)
	}
	shown := []opscoord.InboxItem{}
	for _, k := range order {
		stores := make([]attach.Store, 0, len(byStore[k]))
		for _, f := range byStore[k] {
			stores = append(stores, a.orgFolderStore(ctx, f))
		}
		also := append(slices.Clone(stores[1:]), a.companyFolderOf(ctx, stores[0])...)
		w, werr := h.storeWorldOn(ctx, cfg, org, stores[0], also...)
		if werr != nil {
			return opscoord.InboxOut{}, werr
		}
		cv := &coordView{a: a, w: w, labels: map[string]string{}}
		if v, lerr := w.signalsStore(ctx).Local(ctx); lerr == nil {
			cv.board, cv.hasBoard = v, true
		}
		if cv.docs, err = (engineRows{a: a}).List(ctx); err != nil {
			return opscoord.InboxOut{}, err
		}
		shown = append(shown, cv.shownInbox(cv.inbox(ctx), in)...)
	}
	return opscoord.InboxOut{SchemaVersion: coordSchemaV, Kind: kindTaskList, Count: len(shown), Data: shown}, nil
}

// shownInbox is items cut to what the inbox shows (newer than the last
// --ack, or --since; the standing kinds always), marking them seen with
// --ack, on cv's world's own marker.
func (cv *coordView) shownInbox(items []opscoord.InboxItem, in opscoord.InboxIn) []opscoord.InboxItem {
	marker := filepath.Join(cv.w.stateDir, "inbox-"+cv.w.actorID+".json")
	var m inboxMarker
	if b, rerr := os.ReadFile(filepath.Clean(marker)); rerr == nil {
		_ = json.Unmarshal(b, &m) // a corrupt marker reads as never acked: the safe direction
	}
	cut := m.Acked
	if in.Since > 0 {
		cut = cv.now().Add(-in.Since)
	}
	shown := []opscoord.InboxItem{}
	for _, it := range items {
		if it.At.IsZero() || it.At.After(cut) || it.Kind == inboxExpired || it.Kind == inboxGate || it.Kind == inboxBlocked || it.Kind == inboxConflict || it.Kind == inboxReview {
			shown = append(shown, it)
		}
	}
	if in.Ack {
		// Best effort: a failed write only shows the same items next time.
		if b, merr := json.Marshal(inboxMarker{Acked: cv.now()}); merr == nil && os.MkdirAll(cv.w.stateDir, inboxDirMode) == nil {
			_ = os.WriteFile(marker, b, inboxFileMode)
		}
	}
	return shown
}
