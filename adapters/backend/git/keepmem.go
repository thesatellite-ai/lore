package git

// keepmem.go — a dry run keeps its answers in memory only (bug hunt H-407,
// devco:D-1144). Reads keep what they learned across commands in files
// under the lore home or a clone's git folder: the git status answer
// (statusstamp.go), the authority replay and its views (authoritydisk.go),
// the held-change mark (heldRecheck), the writer and agent scans
// (writerscan.go, agentscan.go). A --dry-run writes nothing (H-96), so on
// a dry run's context none of them is written; the answer is still used,
// and kept in this process's memory as before.

import (
	"context"
	"sync/atomic"
)

// keepInMemoryKey marks a run whose kept answers stay in memory.
type keepInMemoryKey struct{}

// WithKeepInMemory returns ctx for a run that writes no file at all (any
// --dry-run): every answer a read keeps across commands (git status, the
// authority replay, the scans) stays in this process's memory, so the run
// leaves the lore home and every clone byte-identical. Why a ctx: `lore
// api` serves many requests from one process, and only the dry run's must
// write nothing.
func WithKeepInMemory(ctx context.Context) context.Context {
	return context.WithValue(ctx, keepInMemoryKey{}, true)
}

// KeepInMemory reports whether ctx keeps its answers in memory only
// (WithKeepInMemory), or the whole process does (KeepAnswersInMemory).
func KeepInMemory(ctx context.Context) bool {
	if ctx == nil {
		return keepInMemory.Load()
	}
	v, _ := ctx.Value(keepInMemoryKey{}).(bool)
	return v || keepInMemory.Load()
}

// keepInMemory is KeepAnswersInMemory's process-wide switch.
var keepInMemory atomic.Bool

// KeepAnswersInMemory makes every read of this process keep its answers
// in memory only (the CLI entry point of a --dry-run, one command per
// process): the org link lookups and doctor checks open stores on
// contexts of their own, which WithKeepInMemory cannot reach. It returns
// the func that lifts the switch again.
func KeepAnswersInMemory() func() {
	keepInMemory.Store(true)
	return func() { keepInMemory.Store(false) }
}
