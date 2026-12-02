package app

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/wire"
)

// panicRun runs `lore version` with fault raised once the app is built
// and returns the exit status and what reached stderr.
func panicRun(t *testing.T, fault func(*wire.App)) (int, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	old := runFault
	runFault = fault
	t.Cleanup(func() { runFault = old; commandPanicked.Store(false) })
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = stderr }()
	got := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(r)
		got <- string(b)
	}()
	code := run(context.Background(), []string{"version"})
	_ = w.Close()
	return code, <-got
}

// devco:D-1060 (bug hunt H-323): a panic inside a command reached Go's
// own crash handler only after run's deferred Close, which could wait for
// ever. run reports it as E_INTERNAL with the stack and returns the
// error's exit status.
func TestRunPanicIsAnInternalError(t *testing.T) {
	code, stderr := panicRun(t, func(*wire.App) { panic("a fault made up for the test") })
	if want := errs.DefOf(errs.Internal).Exit; code != want || code == 0 {
		t.Errorf("exit %d, want %d (E_INTERNAL)", code, want)
	}
	for _, want := range []string{"ERROR: [E_INTERNAL] lore stopped on an internal fault: a fault made up for the test", "https://github.com/thesatellite-ai/lore/issues", "goroutine ", "panicexit_test.go"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	if !commandPanicked.Load() {
		t.Error("commandPanicked is not set: the read server would keep serving after a panic")
	}
}

// A command that does not panic is not touched by the boundary.
func TestRunWithoutPanicExitsZero(t *testing.T) {
	code, stderr := panicRun(t, func(*wire.App) {})
	if code != 0 || strings.Contains(stderr, "E_INTERNAL") {
		t.Errorf("exit %d, stderr:\n%s", code, stderr)
	}
	if commandPanicked.Load() {
		t.Error("commandPanicked is set after a clean run")
	}
}

// devco:D-1060: after a panic the App's Close may wait on a lock the
// panicking goroutine still holds. closeAfterPanic gives up on it after
// panicCloseWait, and survives a Close that panics in turn.
func TestCloseAfterPanicIsBounded(t *testing.T) {
	never := make(chan struct{})
	t.Cleanup(func() { close(never) })
	start := time.Now()
	closeAfterPanic(func() error { <-never; return nil })
	if took := time.Since(start); took < panicCloseWait || took > panicCloseWait+5*time.Second {
		t.Errorf("a Close that never returns: waited %v, want about %v", took, panicCloseWait)
	}
	start = time.Now()
	closeAfterPanic(func() error { panic("close panics too") })
	closeAfterPanic(func() error { return nil })
	if took := time.Since(start); took > time.Second {
		t.Errorf("a Close that returns or panics at once: waited %v", took)
	}
}
