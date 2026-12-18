package wire

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/store"
)

// hookGitsRepo is a git repo with a commit, an origin url and
// origin/main; it returns the folder and a function running git there.
func hookGitsRepo(t *testing.T) (string, func(args ...string) string) {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q", "-b", "main")
	run("-c", "user.email=ada@example.com", "-c", "user.name=Ada", "commit", "-q", "--allow-empty", "-m", "one")
	run("remote", "add", "origin", "git@github.com:acme/widgets.git")
	run("update-ref", "refs/remotes/origin/main", "HEAD")
	return dir, run
}

// TestCodeRepoAskedOncePerCommand: inside one command (a store.ReadScope)
// the checkout is asked about once while its HEAD and origin/<default>
// read the same from the ref files; a moved HEAD, a fetched
// origin/<default> or another command asks again, and outside a command
// nothing is kept. Here a second ask with no git on PATH must come from
// what was kept. Break-verified: without codeRepoMemo the kept ask fails.
func TestCodeRepoAskedOncePerCommand(t *testing.T) {
	dir, git := hookGitsRepo(t)
	scope := store.WithReadScope(context.Background())
	first, ok := readCodeRepo(scope, dir)
	if !ok || first.Head == "" || first.Default != "main" || first.Split != first.Head {
		t.Fatalf("readCodeRepo = %+v, %v", first, ok)
	}
	path := os.Getenv("PATH")

	t.Setenv("PATH", "")
	if again, ok := readCodeRepo(scope, dir); !ok || again != first {
		t.Errorf("the same command asked git again: %+v, %v", again, ok)
	}
	if _, ok := readCodeRepo(store.WithReadScope(context.Background()), dir); ok {
		t.Error("another command took the earlier command's answer")
	}
	if _, ok := readCodeRepo(context.Background(), dir); ok {
		t.Error("a read outside any command took a kept answer")
	}

	t.Setenv("PATH", path)
	git("-c", "user.email=ada@example.com", "-c", "user.name=Ada", "commit", "-q", "--allow-empty", "-m", "two")
	moved, ok := readCodeRepo(scope, dir)
	if !ok || moved.Head == first.Head || moved.Split != first.Head {
		t.Errorf("after a commit readCodeRepo = %+v, %v; want the new HEAD (split still at origin/main)", moved, ok)
	}
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	if fetched, ok := readCodeRepo(scope, dir); !ok || fetched.Split != moved.Head {
		t.Errorf("after origin/main moved readCodeRepo = %+v, %v; want the split at the new origin/main", fetched, ok)
	}
}

// TestLocalTagsAskedOncePerCommand: the local tag listing a push's checks
// ask for three times is asked once per checkout in one command; another
// command asks again (here with no git on PATH, so it finds none).
func TestLocalTagsAskedOncePerCommand(t *testing.T) {
	dir, git := hookGitsRepo(t)
	git("tag", "v1")
	cmd := store.WithReadScope(context.Background())
	first := localTags(cmd, dir)
	if len(first) != 1 || first["v1"] == "" {
		t.Fatalf("localTags = %v", first)
	}
	t.Setenv("PATH", "")
	if again := localTags(cmd, dir); len(again) != 1 || again["v1"] != first["v1"] {
		t.Errorf("the same command asked git again: %v", again)
	}
	if other := localTags(store.WithReadScope(context.Background()), dir); len(other) != 0 {
		t.Errorf("another command took the earlier command's tags: %v", other)
	}
}
