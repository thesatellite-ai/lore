package stores

import (
	"context"
	"strings"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/store"
)

// syncResult is one store's sync: its report or its error.
type syncResult struct {
	rep store.SyncReport
	err error
}

// syncEach runs s.Sync for every name of todo, one after another in todo's
// order, and keeps going after a store that fails (devco:D-1151: the first
// failure stopped every store after it, though `lore sync` says a store
// that fails does not stop the others). The stores are not synced at once:
// each store's sync prints its push lines as it goes and stamps its
// commits from the command's clock, so the lines and, under a fixed clock,
// the commit ids would depend on which store finished first (the docs
// transcripts showed it); their fetches already run at once before
// (StartStoreFetches, devco:D-1149).
func syncEach(ctx context.Context, s Syncer, todo []store.Source) []syncResult {
	out := make([]syncResult, len(todo))
	for i, n := range todo {
		out[i].rep, out[i].err = s.Sync(ctx, n)
	}
	return out
}

// joinStoreErrors is the error of a sync in which the stores of failed
// failed (each already prefixed "sync: <store>"), in the stores' order:
// nil for none, the one error for one, else the first one's code and
// hint with every store's reason in the message, so no store's failure
// hides behind another's.
func joinStoreErrors(failed []*errs.Error) error {
	switch len(failed) {
	case 0:
		return nil
	case 1:
		return failed[0]
	}
	msgs := make([]string, 0, len(failed))
	for _, e := range failed {
		msgs = append(msgs, e.Message)
	}
	c := *failed[0]
	c.Message = strings.Join(msgs, "; ")
	return &c
}
