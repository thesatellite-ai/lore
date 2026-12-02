package wire

// handask.go — what a run asked the pick-up of hand edits to do with the
// hand changes its guard would hold, and the list of the ones it held
// (bug hunt H-325, devco:D-1062; the guard is handedit_guard.go).
//
//	lore sync [--accept-hand | --drop-hand]
//	   host ─▶ WithHandAsk(ctx, accept, drop) rides the command's context
//	   open ─▶ pickUpCheckout ─▶ guardHandChanges reads the ask:
//	             none   ─▶ held changes are said and recorded here
//	             accept ─▶ no hold: every change goes through the engine
//	             drop   ─▶ edited and deleted row files put back from HEAD
//	   sync.run ─▶ HandHeld(ctx): what was held, for `lore sync --json`
//
// Only `lore sync` carries an ask; every other command holds (no context
// value reads as "none").

import (
	"context"
	"sync"

	opssync "github.com/thesatellite-ai/lore/ops/sync"
)

// The commands the held line names, as lore prints them.
const (
	// HandAcceptCommand adopts the held hand changes.
	HandAcceptCommand = "lore sync --accept-hand"
	// HandDropCommand puts the held row files back as HEAD holds them.
	HandDropCommand = "lore sync --drop-hand"
	// HandListCommand lists every held hand change.
	HandListCommand = "lore sync --json"
)

// handMode is what a run asked for.
type handMode int

const (
	handHold handMode = iota
	handAccept
	handDrop
)

// handAsk is one run's ask and the changes its pick-up held.
type handAsk struct {
	want handMode
	mu   sync.Mutex
	held []opssync.HandHeld
}

// handAskKey carries the run's *handAsk.
type handAskKey struct{}

// WithHandAsk returns ctx carrying what `lore sync` asked for the held
// hand changes: accept them, drop them, or neither (both set reads as
// neither; sync.run refuses that input itself). The pick-up of every store
// clone the run opens reads it, and records what it held.
func WithHandAsk(ctx context.Context, accept, drop bool) context.Context {
	a := &handAsk{}
	switch {
	case accept && !drop:
		a.want = handAccept
	case drop && !accept:
		a.want = handDrop
	}
	return context.WithValue(ctx, handAskKey{}, a)
}

// handAskOf is ctx's ask (nil: none, a command other than lore sync).
func handAskOf(ctx context.Context) *handAsk {
	a, _ := ctx.Value(handAskKey{}).(*handAsk)
	return a
}

// mode is what the run asked for (hold for a nil ask).
func (a *handAsk) mode() handMode {
	if a == nil {
		return handHold
	}
	return a.want
}

// hold records the changes held in the clone at dir.
func (a *handAsk) hold(dir string, held []handHeldChange) {
	if a == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, h := range held {
		a.held = append(a.held, opssync.HandHeld{Clone: dir, Path: h.c.Path, Table: string(h.c.Table), ID: h.c.ID.String(), Change: h.what(), Fields: h.fields, Own: h.own})
	}
}

// HandHeld is every hand change the pick-up of this run held (nil: none).
func HandHeld(ctx context.Context) []opssync.HandHeld {
	a := handAskOf(ctx)
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]opssync.HandHeld(nil), a.held...)
}
