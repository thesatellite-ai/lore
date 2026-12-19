//go:build journeys && !windows

package journeys

// subfolder_project_personal_test.go — a lore project whose .lore/ sits in
// a subfolder of its git repo, on a machine that sets up a personal store
// later (devco:D-1150, public issue #53). Writes there found the project
// (the nearest .lore/ from the folder up to the repo top), but once a
// personal store was set up every read counted the repo as having no
// project, because only the repo top was looked at: search said
// "searched: me" and "(no matches)", memory list "(no memories)", for
// rows the same folder had just written. Reads now find the project the
// way writes do, in the subfolder, below it, two levels down, and with two
// projects in one repo (the nearest one wins), with the personal store
// read beside it.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestJourneySubfolderProjectWithPersonalStore(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	ada := w.Persona("Ada Quill", "ada@acme.example")
	lap := ada.Laptop()
	personal := w.Remote("github.com/ada-quill/notes")
	mono := lap.Clone(w.Remote("github.com/acme-co/mono"), "mono")
	notes := filepath.Join(mono.Dir, "notes")
	deep := filepath.Join(mono.Dir, "svc", "api")
	inner := filepath.Join(notes, "inner")
	for _, d := range []string{notes, deep, inner} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	w.Step("projects-in-subfolders-before-a-personal-store", func() {
		lap.Lore(notes, "init").OK(t)
		lap.Lore(notes, "memory", "add", "--body", "zebra crossing on the notes side").OK(t)
		lap.Lore(deep, "init").OK(t)
		lap.Lore(deep, "memory", "add", "--body", "zebra stripes on the api side").OK(t)
		lap.Lore(notes, "search", "--query", "zebra").OK(t).Says(t, "notes side").Never(t, "api side")
	})

	w.Step("personal-store-set-up-later", func() {
		lap.Lore(notes, "store", "init", "--name", "me", "--url", personal.SSHURL(), "--yes").OK(t)
		lap.Lore(notes, "memory", "add", "--to", "me", "--body", "zebra fact kept for myself").OK(t)
	})

	w.Step("reads-find-the-subfolder-project-and-the-personal-store", func() {
		for _, dir := range []string{notes, inner} {
			lap.Lore(dir, "search", "--query", "zebra").OK(t).
				Says(t, "notes side", "kept for myself").Never(t, "api side")
			lap.Lore(dir, "memory", "list").OK(t).Says(t, "notes side").Never(t, "(no memories)", "api side")
			lap.Lore(dir, "ask", "--query", "zebra crossing").OK(t).Says(t, "notes side")
		}
		// two levels down, a second project of the same repo: its own rows
		lap.Lore(deep, "search", "--query", "zebra").OK(t).Says(t, "api side").Never(t, "notes side")
		lap.Lore(deep, "memory", "list").OK(t).Says(t, "api side").Never(t, "notes side")
		// an empty search names the project as read, not only the personal store
		lap.Lore(notes, "search", "--query", "qwertyuiop").OK(t).Says(t, "searched: repo, me")
	})

	// devco:D-1159 (#53, H-420): the repo top holds no project of its own
	// and two below it: lore names both and never guesses.
	w.Step("repo-top-above-two-projects-names-both", func() {
		lap.Lore(mono.Dir, "search", "--query", "zebra").Fails(t, exitRefusedJ, "2 below it: notes, svc/api", "cd notes or cd svc/api").
			Never(t, "notes side", "api side", "kept for myself")
		lap.Lore(mono.Dir, "fix").Fails(t, exitRefusedJ, "2 below it", "cd notes").Never(t, "nothing to fix")
		lap.Lore(mono.Dir, "doctor").Says(t, "2 below it: notes, svc/api").Never(t, "E_AMBIGUOUS_PROJECT")
	})

	w.Step("folder-with-no-project-up-or-down-reads-the-personal-store-alone", func() {
		docs := filepath.Join(mono.Dir, "docs")
		if err := os.MkdirAll(docs, 0o755); err != nil {
			t.Fatal(err)
		}
		lap.Lore(docs, "search", "--query", "zebra").OK(t).
			Says(t, "kept for myself").Never(t, "notes side", "api side", "below it")
	})
}
