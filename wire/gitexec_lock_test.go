package wire

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestGitRunTakesOverALeftIndexLock (bug hunt H-311): wire's git calls (the
// store commits of gitCommitFilesAs) get past a lock a killed git left in
// the clone, instead of failing E_INTERNAL "wire: commit …".
func TestGitRunTakesOverALeftIndexLock(t *testing.T) {
	dir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(lock, at, at); err != nil {
		t.Fatal(err)
	}
	if _, err := (gitRun{dir: dir, args: []string{"add", "--", "a.txt"}}).output(context.Background()); err != nil {
		t.Fatalf("git add past a left empty lock: %v", err)
	}
	if _, err := os.Stat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the left lock is still there: %v", err)
	}
}
