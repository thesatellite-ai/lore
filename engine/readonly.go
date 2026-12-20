package engine

import (
	"context"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/store"
)

// ReadOnly reports whether the named store is attached read-only
// (`read_only: true` in stores.yaml, spec 7.1): a write to it is
// E_STORE_READ_ONLY (writable). Callers that pick a target on their own,
// such as the machine profile (OV59), skip such a store instead of
// failing on it. An unknown name is not read-only.
func (e *Engine) ReadOnly(name store.Source) bool { return e.stores[name].ReadOnly }

// WithWritesRefused makes every write of the engine answer err, whatever
// store it names: a row write, move, purge, trash or revert (writable and
// writeChanges) and a store sync (Sync, SyncRows), which merges into a
// clone and sends local commits. Reads keep working. A nil err refuses
// nothing.
//
// Why (devco:D-1173, bug hunt H-434): a git hook's check opens the stores
// only to read them, and skips the write gates of a full open (the
// contact match that picks the writing actor, the left, contractor and
// bot gates), ~0.04 s of CPU on every commit. Those gates only ever
// refuse or restamp writes, so the open that skips them is built with
// this option: no write can go through it, and the skipped gates can
// never be the ones that should have refused it.
func WithWritesRefused(err error) Option {
	return func(e *Engine) error { e.writesRefused = err; return nil }
}

// WritesRefused is the refusal every write of this engine gets
// (WithWritesRefused), nil when writes go through to the stores' own
// checks.
func (e *Engine) WritesRefused() error { return e.writesRefused }

// refuseAllWrites is WritesRefused as a write path checks it: the
// engine-wide refusal, wrapped so errs.Has(err, errs.StoreReadOnly) holds
// for it as for a read-only store.
func (e *Engine) refuseAllWrites(_ context.Context) error {
	if e.writesRefused == nil {
		return nil
	}
	if errs.Has(e.writesRefused, errs.StoreReadOnly) {
		return e.writesRefused
	}
	return errs.Wrap(errs.StoreReadOnly, e.writesRefused.Error(), e.writesRefused)
}
