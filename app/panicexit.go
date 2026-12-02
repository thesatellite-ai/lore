package app

// panicexit.go — a command that panics ends at once with an error
// (devco:D-1060). run defers app.Close, and Close takes the App's locks:
// when the panic happened under one of them (the goroutine that panicked
// still holds it while its deferred calls run), Close waited for ever and
// the command hung without a word, through SIGTERM too (the first signal
// only cancels the context). run now recovers the panic at its boundary:
// it prints the fault as an E_INTERNAL error (the error envelope with
// --json) and the stack on stderr, gives Close a bounded time, and
// returns the error's exit status.

import (
	"os"
	"sync/atomic"
	"time"

	"github.com/thesatellite-ai/lore/model/errs"
)

const (
	// panicCloseWait is how long Close may take after a panic before run
	// gives up on it (it may wait on a lock the panic left held).
	panicCloseWait = 2 * time.Second
	// panicExitWait bounds everything else that still runs after a panic
	// (run's other deferred calls): past it the process exits anyway.
	panicExitWait = 5 * time.Second
	// panicHint is the hint of the error a panic is reported as.
	panicHint = "this is a fault in lore, not in what you ran: run `lore support-bundle` and file a bug report with it and the lines below, which say where it stopped (https://github.com/thesatellite-ai/lore/issues)"
)

// ownsProcess is true once Main runs: the process is lore's own, so a
// panic may end it (an importer calling Run keeps its process).
var ownsProcess atomic.Bool

// commandPanicked is true once a command of this process panicked. The
// read server stops after answering that call: what it keeps between
// calls may be half-changed.
var commandPanicked atomic.Bool

// runFault runs once the app is built, inside run's panic boundary: a
// test build panics there on request (panicseam_loretest.go) and a unit
// test puts its own fault in; a release build does nothing.
var runFault = testPanic

// panicExit reports a panic recovered at run's boundary and returns the
// exit status: the E_INTERNAL line (or envelope) naming what was raised,
// then the stack on stderr for the report. In lore's own process a timer
// ends the process after panicExitWait, whatever still blocks.
func panicExit(args []string, raised string, stack []byte) int {
	commandPanicked.Store(true)
	code := printHostError(errs.New(errs.Internal, "lore stopped on an internal fault: "+raised).WithHint(panicHint))
	_, _ = os.Stderr.Write(stack)
	if ownsProcess.Load() {
		if isSessionEndHook(args) {
			code = 0 // sessionend.go: that hook always exits 0
		}
		time.AfterFunc(panicExitWait, func() { os.Exit(code) })
	}
	return code
}

// closeAfterPanic runs closeApp (the App's Close) but waits at most panicCloseWait for it: the
// goroutine that panicked may still hold a lock Close needs. A Close that
// panics in turn (the state is half-changed) is not worth a second report.
func closeAfterPanic(closeApp func() error) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		_ = closeApp()
	}()
	select {
	case <-done:
	case <-time.After(panicCloseWait):
	}
}
