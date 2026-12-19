package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// TestProjectsBelowD1159: the lore projects below a folder of a work tree
// (devco:D-1159, public #53): untracked, committed and ignored ones, the
// folder's own project and the lore home never, a .lore/ with no data
// never, a folder below one of them only its own, and the walk's bounds.
func TestProjectsBelowD1159(t *testing.T) {
	ctx := context.Background()
	top := t.TempDir()
	if real, err := filepath.EvalSymlinks(top); err == nil {
		top = real
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = top
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	project := func(rel string) {
		t.Helper()
		d := filepath.Join(top, rel, ".lore", "data")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "_meta.json"), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	below := func(dir, home string) []string {
		t.Helper()
		got, err := ProjectsBelow(ctx, filepath.Join(top, dir), home)
		if err != nil {
			t.Fatalf("ProjectsBelow(%s): %v", dir, err)
		}
		for i := range got {
			rel, _ := filepath.Rel(top, got[i])
			got[i] = filepath.ToSlash(rel)
		}
		return got
	}
	want := func(dir, home string, w ...string) {
		t.Helper()
		if got := below(dir, home); !slices.Equal(got, w) {
			t.Fatalf("projects below %q: got %v, want %v", dir, got, w)
		}
	}

	want(".", "")          // none
	project("notes")       // untracked
	want(".", "", "notes") // the one below the top
	want("notes", "")      // a folder's own project is not below it
	git("add", "notes")    // committed
	git("commit", "-q", "-m", "notes")
	want(".", "", "notes")
	project("svc/api")                                                               // a second, two levels down
	want(".", "", "notes", "svc/api")                                                // sorted
	want("svc", "", "svc/api")                                                       // only the ones below the folder
	if err := os.MkdirAll(filepath.Join(top, "empty", ".lore"), 0o755); err != nil { // a .lore/ with no data
		t.Fatal(err)
	}
	want(".", "", "notes", "svc/api")
	project("private") // its .lore/ ignored by git
	if err := os.WriteFile(filepath.Join(top, ".gitignore"), []byte("private/.lore/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want(".", "", "notes", "private", "svc/api")
	project("home") // the lore home inside the work tree
	want(".", filepath.Join(top, "home", ".lore"), "notes", "private", "svc/api")
	if err := os.RemoveAll(filepath.Join(top, "notes")); err != nil { // committed, then deleted from the work tree
		t.Fatal(err)
	}
	want(".", filepath.Join(top, "home", ".lore"), "private", "svc/api")

	// the walk's bounds: four folders down, never into a dependency tree,
	// a hidden folder, a nested git repo or a project's own folders
	project("a/b/c/d")        // four down: found
	project("a/b/c/d2/e")     // five down: not
	project("node_modules/x") // dependencies
	project(".cache/x")       // hidden
	project("svc/api/inner")  // inside a project
	project("other/sub")      // inside a nested clone
	if err := os.MkdirAll(filepath.Join(top, "other", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(top, "home", ".lore")
	want(".", home, "a/b/c/d", "private", "svc/api")
	want("a", home, "a/b/c/d", "a/b/c/d2/e") // from a/, e is four down
}

// TestProjectsBelowStartsNoGitD1159: the walk starts no git process (a
// command in a repo with no project keeps its devco:D-418 git budget):
// with no git on PATH it still finds the project.
func TestProjectsBelowStartsNoGitD1159(t *testing.T) {
	top := t.TempDir()
	d := filepath.Join(top, "notes", ".lore", "data")
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(d, "_meta.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	got, err := ProjectsBelow(context.Background(), top, "")
	if err != nil || len(got) != 1 || filepath.Base(got[0]) != "notes" {
		t.Fatalf("ProjectsBelow with no git on PATH: %v %v, want [notes]", got, err)
	}
}
