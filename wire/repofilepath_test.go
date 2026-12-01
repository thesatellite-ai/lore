package wire

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/gitenv"
)

// TestRepoFilePathTakesTheRefusalsPath (H-310, #231, devco:D-1047): a
// refused commit names its file from the repo top. With the lore project
// in a subfolder of the repo, the printed `--file docs/prompts.md` run in
// that subfolder was read from the working directory and stored as
// journal/docs/prompts.md, so the allow never matched and the commit was
// refused again. A relative path names the file where it exists (here
// first, else from the repo top); ./ and ../ keep their usual meaning, and
// a path that names a file in both places is refused with both spellings.
func TestRepoFilePathTakesTheRefusalsPath(t *testing.T) {
	top := t.TempDir()
	gitInitIn(t, top)
	sub := filepath.Join(top, "journal")
	for _, d := range []string{filepath.Join(top, "docs"), filepath.Join(sub, "notes")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(rel string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(top, filepath.FromSlash(rel)), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("docs/prompts.md")
	write("journal/notes/here.md")
	a := &App{opts: Options{RepoDir: sub}}
	ctx := context.Background()
	t.Chdir(sub)

	cases := []struct{ in, want string }{
		{"docs/prompts.md", "docs/prompts.md"},                        // the refusal's path, from a subfolder
		{"notes/here.md", "journal/notes/here.md"},                    // a file of this folder
		{"./notes/here.md", "journal/notes/here.md"},                  // explicit ./
		{"../docs/prompts.md", "docs/prompts.md"},                     // explicit ../
		{filepath.Join(top, "docs", "prompts.md"), "docs/prompts.md"}, // absolute
		{"new/file.md", "journal/new/file.md"},                        // no file anywhere: from here, as before
	}
	for _, c := range cases {
		got, err := a.RepoFilePath(ctx, c.in)
		if err != nil || got != c.want {
			t.Errorf("RepoFilePath(%q) = %q, %v; want %q", c.in, got, err, c.want)
		}
	}

	// Staged but gone from disk: still the refusal's file.
	write("docs/staged.md")
	git := exec.Command("git", "add", "docs/staged.md")
	git.Dir, git.Env = top, gitenv.Clean(os.Environ())
	if out, err := git.CombinedOutput(); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	if err := os.Remove(filepath.Join(top, "docs", "staged.md")); err != nil {
		t.Fatal(err)
	}
	if got, err := a.RepoFilePath(ctx, "docs/staged.md"); err != nil || got != "docs/staged.md" {
		t.Errorf("staged file gone from disk: got %q, %v; want docs/staged.md", got, err)
	}

	// The same relative path names a file here and one from the top.
	if err := os.MkdirAll(filepath.Join(sub, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	write("journal/docs/prompts.md")
	_, err := a.RepoFilePath(ctx, "docs/prompts.md")
	if err == nil || !strings.Contains(err.Error(), "names two files") {
		t.Fatalf("a path naming two files was not refused: %v", err)
	}
	for _, w := range []string{"--file ./docs/prompts.md", "--file ../docs/prompts.md"} {
		if !strings.Contains(hintText(err), w) {
			t.Errorf("the refusal does not offer %q: %v / %s", w, err, hintText(err))
		}
	}
}
