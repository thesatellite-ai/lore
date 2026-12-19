//go:build journeys && !windows

package journeys

// personal_folder_retire_test.go — a personal store folder emptied by
// `lore move --from me/<folder> --to me` (devco:D-1160, hunt H-421).
// The folder keeps the tombstones and bookkeeping rows the move leaves;
// lore doctor kept warning that it "holds notes ... load in no repo", and
// `lore store folder remove` refused it as holding rows, printing a
// --purge that needs --confirm. Now doctor names it once as a note with
// the command that retires it, and that command, run exactly as printed,
// removes it; doctor is then silent about it.

import "testing"

func TestJourneyPersonalFolderRetireAfterMove(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	ada := w.Persona("Ada Quill", "ada@acme.example")
	lap := ada.Laptop()
	personal := w.Remote("github.com/ada-quill/notes")
	app := lap.Clone(w.Remote("github.com/acme-co/app"), "app")

	w.Step("a-folder-made-on-purpose-is-no-doctor-warning", func() {
		lap.LoreIn(app, "init").OK(t)
		lap.LoreIn(app, "store", "init", "--name", "me", "--url", personal.SSHURL(), "--yes").OK(t)
		for _, body := range []string{"feed reader needs a proxy", "feed list is sorted by date", "old feeds are archived monthly"} {
			lap.LoreIn(app, "memory", "add", "--body", body, "--to", "me/feeds", "--create").OK(t)
		}
		// D-769: me/feeds is read with --store me/feeds; not a lost 0.1.17 note
		lap.LoreIn(app, "doctor").Never(t, "filed for org feeds", "load in no repo", "holds no note any more")
	})

	w.Step("emptied-by-move-doctor-names-the-retire-command", func() {
		lap.LoreIn(app, "move", "--from", "me/feeds", "--to", "me", "--yes").OK(t).Says(t, "moved 3 row(s)")
		lap.LoreIn(app, "move", "--from", "me/feeds", "--to", "me", "--dry-run").OK(t).Says(t, "nothing to move")
		lap.LoreIn(app, "doctor").
			Says(t, "holds no note any more", "lore store folder remove --store me --folder feeds").
			Never(t, "filed for org feeds", "load in no repo")
		lap.LoreIn(app, "store", "folder", "list", "--store", "me").OK(t).Says(t, "feeds")
	})

	w.Step("the-printed-retire-command-removes-it", func() {
		lap.LoreIn(app, "store", "folder", "remove", "--store", "me", "--folder", "feeds", "--yes").OK(t).
			Says(t, "removed folder feeds", "bookkeeping row").
			Never(t, "--purge", "trash")
		lap.LoreIn(app, "store", "folder", "list", "--store", "me").OK(t).Never(t, "feeds")
		lap.LoreIn(app, "doctor").Never(t, "feeds")
		// the moved notes are untouched at the store's root
		lap.LoreIn(app, "memory", "list", "--store", "me").OK(t).Says(t, "feed reader needs a proxy", "archived monthly")
	})
}
