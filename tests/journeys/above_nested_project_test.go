//go:build journeys && !windows

package journeys

// above_nested_project_test.go — commands run above the lore project of
// their repo (devco:D-1159, bug hunt H-420, public issue #53). A repo keeps
// its lore project in a subfolder (mono/notes/.lore). Run at the top of the
// repo, lore fix said "no lore data ... nothing to fix", reads said "lore
// isn't set up" and writes "this repository has no lore project", though
// the repo holds one. Now a command above a single project runs in it and
// says which; above several it names them and asks for a cd; the git hooks
// and the commands that set a project up keep the folder they run in.

import (
	"os"
	"path/filepath"
	"testing"
)

// exitRefusedJ is the exit status of E_AMBIGUOUS_PROJECT (class refused).
const exitRefusedJ = 23

func TestJourneyAboveNestedProjectD1159(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	ada := w.Persona("Ada Quill", "ada@acme.example")
	lap := ada.Laptop()
	mono := lap.Clone(w.Remote("github.com/acme-co/mono"), "mono")
	notes := filepath.Join(mono.Dir, "notes")
	svc := filepath.Join(mono.Dir, "svc")
	api := filepath.Join(svc, "api")
	for _, d := range []string{notes, api} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	w.Step("one-project-in-a-subfolder", func() {
		lap.Lore(notes, "init").OK(t)
		lap.Lore(notes, "memory", "add", "--body", "zebra crossing on the notes side").OK(t)
	})

	w.Step("the-repo-top-finds-the-one-project-below", func() {
		lap.Lore(mono.Dir, "fix").OK(t).Says(t, "using the one below it, notes").Never(t, "nothing to fix", "no lore data")
		lap.Lore(mono.Dir, "search", "--query", "zebra").OK(t).Says(t, "notes side", "using the one below it, notes")
		lap.Lore(mono.Dir, "memory", "list").OK(t).Says(t, "notes side")
		lap.Lore(mono.Dir, "doctor").Says(t, "using the one below it, notes").Never(t, "this repository has no lore project")
		lap.Lore(mono.Dir, "render").OK(t).Says(t, "notes")
		lap.Lore(mono.Dir, "memory", "add", "--body", "zebra written from the top").OK(t)
		// the write landed in the project below, none was made at the top
		if _, err := os.Stat(filepath.Join(mono.Dir, ".lore")); err == nil {
			t.Fatalf("a write at the top made %s/.lore", mono.Dir)
		}
		lap.Lore(notes, "search", "--query", "zebra").OK(t).Says(t, "written from the top").Never(t, "below it")
		// a folder above it on the way (svc holds no project below it) is untouched
		lap.Lore(svc, "search", "--query", "zebra").Never(t, "notes side", "below it")
	})

	w.Step("the-hooks-and-init-keep-the-top", func() {
		// a commit at the top runs lore's git hooks there; they pass and
		// print no line about the project below
		mono.Git("add", "-A")
		mono.TryGit("commit", "-q", "-m", "notes project").OK(t).Never(t, "using the one below it")
	})

	w.Step("a-second-project-makes-the-top-ask", func() {
		lap.Lore(api, "init").OK(t)
		lap.Lore(mono.Dir, "fix").Fails(t, exitRefusedJ, "2 below it: notes, svc/api", "cd notes or cd svc/api")
		lap.Lore(mono.Dir, "search", "--query", "zebra").Fails(t, exitRefusedJ, "2 below it").Never(t, "notes side")
		lap.Lore(mono.Dir, "memory", "add", "--body", "quokka never written").Fails(t, exitRefusedJ, "2 below it")
		// svc sits above one of them: it finds it
		lap.Lore(svc, "fix").OK(t).Says(t, "using the one below it, api")
		lap.Lore(notes, "memory", "list").OK(t).Never(t, "quokka")
		lap.Lore(api, "memory", "list").OK(t).Never(t, "quokka")
	})
}
