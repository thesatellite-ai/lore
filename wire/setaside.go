package wire

// setaside.go — an open state a running command may still hold is never
// closed under it (bug hunt H-443, devco:D-1182, issue #90).
//
//	batch apply (App.Run, depth 1)
//	  line 1 --to me/a ─▶ openStoreOnlyOn ─▶ state A ─▶ its rows wait in the stage (engine and backend of A)
//	  line 2 --to me/a ─▶ same open asked for ─▶ state A again
//	  line 3 --to me/b ─▶ state B; A is set aside, not closed
//	  flush            ─▶ A's rows through A, B's through B
//	the last Run of the App ends ─▶ every state set aside is closed
//
// Why: several places give the App another state in the middle of a run (a
// write naming its store outside a repo or in a store clone, a `--to
// <store>/<folder>` or a row id that attaches a folder) and each closed the
// state open before. A batch's earlier lines still held its engine and its
// git backend, so line 2 failed E_INTERNAL "git: closed" and nothing was
// written; so did a request of `lore api` that another request's new folder
// overtook. Closing now waits until no run of the App is left.

import (
	"context"
	"errors"
	"slices"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/store"
)

// storeOpen is what a store-only open was asked for (openStoreOnlyOn): two
// equal ones read and write the same places.
type storeOpen struct {
	one        attach.Store
	here       store.Source
	also       []attach.Store
	personOnly bool
}

// same reports whether o and p open the same places the same way.
func (o *storeOpen) same(p *storeOpen) bool {
	return o != nil && p != nil && sameAttach(o.one, p.one) && o.here == p.here && o.personOnly == p.personOnly && slices.EqualFunc(o.also, p.also, sameAttach)
}

// sameAttach reports whether x and y attach one place alike.
func sameAttach(x, y attach.Store) bool {
	return x.Name == y.Name && x.URL == y.URL && x.Folder == y.Folder && x.Branch == y.Branch && x.ReadOnly == y.ReadOnly && slices.Equal(x.Aliases, y.Aliases)
}

// beginRun counts a run of the App in (runs nest: each line of a batch is
// one inside the batch's) and returns the func that counts it out; the last
// one out closes the states set aside meanwhile.
func (a *App) beginRun() func() {
	a.mu.Lock()
	a.runs++
	a.mu.Unlock()
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.runs--; a.runs == 0 {
			_ = a.closeAsideLocked(a.st) // read or written already: a close error has nothing left to lose
		}
	}
}

// letGoLocked ends st's turn as the App's state, under a.mu: closed when no
// run is left that may hold it, else set aside until the last run ends.
func (a *App) letGoLocked(st *state) error {
	switch {
	case st == nil:
		return nil
	case a.runs == 0:
		return st.close()
	case !slices.Contains(a.aside, st):
		a.aside = append(a.aside, st)
	}
	return nil
}

// closeOwnLocked closes st, a state the caller opened for itself alone,
// under a.mu; one that is set aside belongs to an earlier step of the run
// too and stays open.
func (a *App) closeOwnLocked(st *state) {
	if st != nil && !slices.Contains(a.aside, st) {
		_ = st.close()
	}
}

// closeAsideLocked closes every state set aside but keep (one taken up
// again as the App's own), under a.mu.
func (a *App) closeAsideLocked(keep *state) error {
	var all []error
	for _, st := range a.aside {
		if st != keep {
			all = append(all, st.close())
		}
	}
	a.aside = nil
	return errors.Join(all...)
}

// stagedOpen is the state an earlier line of the running batch opened for
// want, nil when there is none or ctx carries no open stage. Why only in a
// stage: its lines are one write, checked against the stores as the batch
// found them, and opening the same folder again for every line cost each
// one a full open (its git processes) and kept them all to the end.
func (a *App) stagedOpen(ctx context.Context, want *storeOpen) *state {
	if !engine.InStage(ctx) {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.st != nil && a.st.asked.same(want) {
		return a.st
	}
	for _, st := range a.aside {
		if st.asked.same(want) {
			return st
		}
	}
	return nil
}
