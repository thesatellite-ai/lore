package wire

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/lorehome"
	"github.com/thesatellite-ai/lore/logic/gitenv"
)

// TestGitIgnoredInD1164: devco:D-1164. GitIgnoredIn says yes only for a
// file git ignores: a tracked file (even one an ignore line names) and an
// untracked file no line names are not ignored, and outside a clone nothing
// is. Git's answer is kept in the clone's memo, so a later process answers
// with no git at all (the D-418 git budgets of a write's render, render and
// doctor allow no extra git).
func TestGitIgnoredInD1164(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // the memo lives under the lore home
	root := t.TempDir()
	gitInitIn(t, root)
	// no repo cache yet (lore never opened the repo): git answers, nothing
	// is written under the lore home
	if GitIgnoredIn(context.Background(), root)("AGENTS.md") || toolIgnoreMemoFile(root) != "" {
		t.Fatal("a repo lore never opened got a memo path")
	}
	toolFileIgnoredSeen.Clear()
	h, err := lorehome.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	cache := RepoCachePath(h.Dir, root) // lore opened the repo: its cache exists
	if err := os.MkdirAll(filepath.Dir(cache), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	write := func(rel, body string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", "AGENTS.md\n")
	write("AGENTS.md", "local notes\n")
	write("GEMINI.md", "tracked notes\n")
	write("CLAUDE.md", "untracked, not ignored\n")
	write(".cursor/.gitignore", "rules/\n")
	write(".cursor/rules/lore.mdc", "nested ignore\n")
	add := exec.Command("git", "add", "GEMINI.md")
	add.Dir, add.Env = root, gitenv.Clean(os.Environ())
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	ctx := context.Background()
	path := os.Getenv("PATH")
	want := map[string]bool{"AGENTS.md": true, "GEMINI.md": false, "CLAUDE.md": false, ".cursor/rules/lore.mdc": true}
	ignored := GitIgnoredIn(ctx, root)
	for rel, w := range want {
		if got := ignored(rel); got != w {
			t.Errorf("ignored(%s) = %v, want %v", rel, got, w)
		}
	}
	if memo := toolIgnoreMemoFile(root); memo == "" {
		t.Fatal("no memo path under the lore home")
	} else if _, err := os.Stat(memo); err != nil {
		t.Fatalf("no memo after git answered: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".git", "lore")); err == nil {
		t.Errorf("the memo went into the repo's .git; it belongs under the lore home")
	}
	// a later process: nothing remembered in memory, and no git on PATH
	toolFileIgnoredSeen.Clear()
	t.Setenv("PATH", t.TempDir())
	ignored = GitIgnoredIn(ctx, root)
	for _, rel := range []string{"AGENTS.md", "CLAUDE.md", ".cursor/rules/lore.mdc"} {
		if got := ignored(rel); got != want[rel] {
			t.Errorf("from the memo: ignored(%s) = %v, want %v", rel, got, want[rel])
		}
	}
	// an ignore file changes (another size): the memo's answer no longer applies
	t.Setenv("PATH", path)
	write(".gitignore", "# nothing ignored here any more\n")
	toolFileIgnoredSeen.Clear()
	if GitIgnoredIn(ctx, root)("AGENTS.md") {
		t.Errorf("AGENTS.md still ignored after its ignore line went")
	}
	if outside := GitIgnoredIn(ctx, t.TempDir()); outside("AGENTS.md") {
		t.Errorf("outside a clone a file is ignored")
	}
}
