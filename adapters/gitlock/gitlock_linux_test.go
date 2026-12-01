//go:build linux

package gitlock

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

// TestHandleLeavesTheLockOfAGitLoreRunsUnder: a git whose hook runs this
// lore holds the index for its own commit; lore neither waits for it nor
// names it as in the way, and git's own error stands.
func TestHandleLeavesTheLockOfAGitLoreRunsUnder(t *testing.T) {
	if !ancestor(os.Getppid()) || ancestor(1<<30) {
		t.Fatalf("ancestor(parent) = %v", ancestor(os.Getppid()))
	}
	dir := t.TempDir()
	p := lockIn(t, dir, "", 10*time.Minute)
	// a "git" child is not an ancestor: only the parent chain counts
	bin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	cmd := &exec.Cmd{Path: bin, Args: []string{bin, "hash-object", "--stdin"}, Dir: dir}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = cmd.Wait() })
	if ancestor(cmd.Process.Pid) {
		t.Fatal("a child counts as an ancestor")
	}
	old := Wait
	Wait = 100 * time.Millisecond
	t.Cleanup(func() { Wait = old })
	retry, herr := Handle(context.Background(), dir, stderrFor(p), errors.New("x"))
	if retry || herr == nil {
		t.Fatalf("a lock a running child git holds: Handle = %v, %v; want E_STORE_LOCKED", retry, herr)
	}
}
