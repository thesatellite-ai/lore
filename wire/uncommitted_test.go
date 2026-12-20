package wire

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/logic/gitenv"
)

// TestUncommittedInD1174: devco:D-1174 (bug hunt H-435). UncommittedIn says
// yes for every file only this clone has: one git ignores AND one git just
// does not track (a stray AGENTS.md a tool left behind), and no for a file
// in the index; outside a clone nothing is. TrackedIn is its mirror for a
// file that exists.
func TestUncommittedInD1174(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	gitInitIn(t, root)
	for rel, body := range map[string]string{".gitignore": "CLAUDE.md\n", "CLAUDE.md": "mine\n", "AGENTS.md": "left by a tool\n", "GEMINI.md": "committed\n", ".acme/rules/lore-path-src.md": "committed\n"} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	add := exec.Command("git", "add", "GEMINI.md", ".acme/rules/lore-path-src.md")
	add.Dir, add.Env = root, gitenv.Clean(os.Environ())
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	ctx := context.Background()
	local, tracked := UncommittedIn(ctx, root), TrackedIn(ctx, root)
	for rel, want := range map[string]bool{"CLAUDE.md": true, "AGENTS.md": true, "GEMINI.md": false, ".acme/rules/lore-path-src.md": false} {
		if got := local(rel); got != want {
			t.Errorf("UncommittedIn(%s) = %v, want %v", rel, got, want)
		}
		if got := tracked(rel); got == want {
			t.Errorf("TrackedIn(%s) = %v, want %v", rel, got, !want)
		}
	}
	if local("GEMINI-missing.md") {
		t.Error("a file that does not exist counted as this clone's own")
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "AGENTS.md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if UncommittedIn(ctx, outside)("AGENTS.md") || TrackedIn(ctx, outside)("AGENTS.md") {
		t.Error("outside a git clone a file counted as uncommitted or tracked")
	}
}
