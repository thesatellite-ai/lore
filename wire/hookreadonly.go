package wire

// hookreadonly.go — a git hook's check opens the stores once, and only to
// read them (devco:D-1173, bug hunt H-434).
//
// Why: the first commit check after the leak index is emptied had no
// headroom on a laptop (2.6-3.5 s against a 3 s budget). Two of its costs
// were opens that a check, which never writes, did not need:
//
//	commit check ─▶ the secret rules ─▶ open #1 (the repo's stores)
//	             ─▶ the leak index   ─▶ open #2 (the same stores and the
//	                                    org's extra folders, withExtra)
//
//   - each open ran the write gates of a full open: the contact match
//     that picks the writing actor (canonicalActor), the left, contractor
//     and bot gates and the left hold, ~0.04 s of CPU per open. A hook's
//     row-only open now refuses every write in the engine
//     (engine.WithWritesRefused, E_STORE_READ_ONLY) and skips them: a
//     gate only ever refuses, restamps or holds a write, and no write can
//     go through this open. A full open (App.state) never reuses it: it
//     opens again with every gate.
//   - in a client repo the leak index set the open aside and opened the
//     stores again with the org's extra folders (~0.04 s). The check now
//     attaches those folders before its first open (withLeakExtras), so
//     the secret rules and the leak index read one open; the secret rules
//     leave the extra folders out (hookSecretStores), as they did when
//     they had an open of their own.

import (
	"context"
	"sync"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/store"
)

// readOnlyOpenKey marks the ctx of an open that refuses every write.
type readOnlyOpenKey struct{}

// withReadOnlyOpen marks ctx: the open it reaches builds a read-only
// state (state.readOnly). Only App.openState sets it, for a git hook's
// row-only open.
func withReadOnlyOpen(ctx context.Context) context.Context {
	return context.WithValue(ctx, readOnlyOpenKey{}, true)
}

// readOnlyOpen reports whether ctx is marked by withReadOnlyOpen.
func readOnlyOpen(ctx context.Context) bool {
	on, _ := ctx.Value(readOnlyOpenKey{}).(bool)
	return on
}

// hookReadOnlyOpen reports whether a row-only open under ctx is a git
// hook's (gitbackend.HookRead) and so opens read-only.
func hookReadOnlyOpen(ctx context.Context, rowsOnly bool) bool {
	return rowsOnly && gitbackend.HookRead(ctx)
}

// hookReadOnlyRefusal is what every write through a read-only open
// answers (engine.WithWritesRefused). It names no command to run: a write
// that reaches it is a bug in lore (a hook's check writes nothing).
func hookReadOnlyRefusal() error {
	return errs.Wrap(errs.StoreReadOnly, "this open of the stores is a git hook's check, which only reads, so lore writes nothing through it", store.ErrReadOnly).
		WithHint("this is a bug in lore: report it with the git command you ran")
}

// extraNamesOf is the set of names of extra (nil when none).
func extraNamesOf(extra []attach.Store) map[store.Source]bool {
	if len(extra) == 0 {
		return nil
	}
	out := make(map[store.Source]bool, len(extra))
	for _, x := range extra {
		out[x.Name] = true
	}
	return out
}

// hookSecretStores are the backends and folders of st whose secret rules
// and policies a commit or push check applies: every attached store but
// the ones attached for this command only (state.extraNames, the org
// folders the leak index reads). Why: they share one open with the leak
// index now (withLeakExtras), and a folder the repo does not attach never
// gave this repo's commits its rules.
func hookSecretStores(st *state) (map[store.Source]store.Backend, map[store.Source]string) {
	if len(st.extraNames) == 0 {
		return st.byName, st.folders
	}
	backends := make(map[store.Source]store.Backend, len(st.byName))
	folders := make(map[store.Source]string, len(st.folders))
	for name, b := range st.byName {
		if !st.extraNames[name] {
			backends[name], folders[name] = b, st.folders[name]
		}
	}
	return backends, folders
}

// hookSecretPolicyCtx is ctx for the policy read of the hook's secret
// scanner on st: the extra stores' policies left out, as their rules are
// (engine.WithoutSettingsOf).
func hookSecretPolicyCtx(ctx context.Context, st *state) context.Context {
	if len(st.extraNames) == 0 {
		return ctx
	}
	return engine.WithoutSettingsOf(ctx, st.extraNames)
}

// withLeakExtras runs fn, a check that reads the secret rules and then
// the leak index of the repo res resolves, with the org folders the leak
// index reads attached from the start (leakDocsExtra), so both read one
// open instead of the leak index opening the stores again. No extra
// folder (an own repo, no org, no project) runs fn as it is.
func (a *App) withLeakExtras(ctx context.Context, res *OrgResolution, fn func() error) error {
	return a.withExtra(a.leakDocsExtra(ctx, res), fn)
}

// checkStoresAtOnce has every store clone of the hook's open checked, side
// by side, before the first of them is read. Why (#102): the first read of
// a clone checks the store's whole history. For an agent the stores are
// read at once when its key is settled (agentKeyWidens); a person's first
// commit check read them one after the other (the secret rules, then the
// policies, then the leak index), one whole check after the other. The
// clones at snaps are looked at meanwhile (snapClone, kept for the hook's
// snapshot): git status reads every file of a fresh clone. A store that
// cannot be checked says so where it is read.
func (a *App) checkStoresAtOnce(ctx context.Context, snaps []string) {
	st, err := a.hookRowsState(ctx)
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	for _, dir := range snaps {
		wg.Go(func() { a.snapClone(ctx, dir) })
	}
	for _, group := range byClone(st.byName) {
		if gb := gitOf(group[0]); gb != nil && gb.CloneMode() {
			wg.Go(func() { gb.CheckHistory(ctx) })
		}
	}
	wg.Wait()
}

// HookSecretsThenLeaks is HookSecrets, then LeakCheckDocs when no secret
// was refused, on one open (withLeakExtras): the push hook's check of each
// set of pushed files, as the commit check runs them.
func (a *App) HookSecretsThenLeaks(ctx context.Context, res *OrgResolution, root, where string, docs map[string][]byte) error {
	return a.withLeakExtras(ctx, res, func() error {
		if err := a.HookSecrets(ctx, root, where, docs); err != nil {
			return err
		}
		return a.LeakCheckDocs(ctx, res, where, docs)
	})
}
