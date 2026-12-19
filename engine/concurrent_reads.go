package engine

// concurrent_reads.go — reads of several stores at once, after their
// first reads ran in order (devco:D-1156, bug hunt H-415).
//
// The first read of a store in a command may do work of its own before it
// reads: wire's store push fetches and merges the store clone (and prints
// what it pushed) once per command. Run at once, those first reads would
// merge clones in an order set by timing, so their lines and commits would
// change run to run (the reason parallel store syncs were taken back in
// devco:D-1151). So a reader that wants the stores read at once first
// prepares every store's read, one store after another in the stores'
// order (PrepareReads), and marks its context (WithConcurrentReads): only
// under that mark do List's reads of the other stores (hideMoveLeftovers)
// run at once. lore doctor's checks follow the same rule (open once, then
// read at once).
//
//	PrepareReads(ctx)            each store in order: every ReadPreparer
//	                             under its wrappers (the store's fetch and merge)
//	ctx = WithConcurrentReads(ctx)
//	List / readTableViews        the other stores' tables read at once

import "context"

// ReadPreparer is a store backend layer whose first read of a command does
// work of its own before the read (wire's store push: the store's fetch
// and merge). PrepareRead does that work now, as the first read would;
// calling it again in the command does nothing.
type ReadPreparer interface {
	PrepareRead(ctx context.Context)
}

// PrepareReads prepares the read of every attached store (and the machine
// store), one after another in the stores' order: each layer of its
// backend that is a ReadPreparer, outermost first.
func (e *Engine) PrepareReads(ctx context.Context) {
	for _, name := range e.allStores() {
		for b := e.stores[name].Backend; b != nil; {
			if p, ok := b.(ReadPreparer); ok {
				p.PrepareRead(ctx)
			}
			u, ok := b.(unwrapper)
			if !ok {
				break
			}
			b = u.Unwrap()
		}
	}
}

type concurrentReadsKey struct{}

// WithConcurrentReads marks ctx as a read after PrepareReads: List reads
// the other stores' tables at once (readTableViews).
func WithConcurrentReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, concurrentReadsKey{}, true)
}

// concurrentReads reports WithConcurrentReads.
func concurrentReads(ctx context.Context) bool {
	on, _ := ctx.Value(concurrentReadsKey{}).(bool)
	return on
}
