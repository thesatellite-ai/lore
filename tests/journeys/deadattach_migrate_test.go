//go:build journeys && !windows

package journeys

// deadattach_migrate_test.go — H-366 (devco:D-1101): Dana's two repos are
// still on the lore 0.1.17 format, and app's .lore/stores.yaml attaches
// acme's in-repo folder store as "shared"; acme's folder is removed since
// (acme was migrated or cleaned up). `lore fix --all --migrate` used to die
// on app with E_NOT_A_STORE "attach: store shared could not be opened" and
// every doctor check "could not run". Now both repos migrate, app's block
// names the dead attach with the steps, and the printed step drops it.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneyFixAllMigrateDeadAttach(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	dana := w.Persona("Dana Reyes", "dana@widgets.example")
	lap := dana.Laptop()
	var acme, app *teamharness.Clone
	var dead string

	w.Step("day1/two-old-repos-one-attaches-the-others-folder", func() {
		acme = lap.Clone(w.Remote("github.com/widgets/acme"), "acme")
		app = lap.Clone(w.Remote("github.com/widgets/app"), "app")
		fixOldRepo(t, acme)
		fixOldRepo(t, app)
		dead = filepath.Join(acme.Dir, ".lore", "stores")
		if err := os.MkdirAll(dead, 0o750); err != nil {
			t.Fatal(err)
		}
		app.WriteFile(".lore/stores.yaml", "stores:\n  - name: shared\n    url: file://"+filepath.ToSlash(dead)+"\n")
		// a checkout gives committed files 0644; the harness writes 0600
		if err := os.Chmod(filepath.Join(app.Dir, ".lore", "stores.yaml"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(dead); err != nil {
			t.Fatal(err)
		}
		app.CommitAll("attach acme's notes")
	})

	w.Step("day1/fix-all-migrate-migrates-both-and-names-the-dead-attach", func() {
		r := lap.Lore("", "fix", "--all", "--migrate", "--jobs", "1", "--dirs", filepath.Dir(app.Dir)).OK(t)
		r.Says(t, "== "+app.Dir, "Upgraded 2 rows", "store shared is attached by this repo's .lore/stores.yaml at "+dead, "that folder no longer exists", "lore store remove --name shared")
		r.Never(t, "E_NOT_A_STORE", "could not run", "FAILED")
		for _, c := range []*teamharness.Clone{acme, app} {
			if fixV1Left(t, c) {
				t.Fatalf("%s kept v1 rows", c.Dir)
			}
		}
		lap.LoreIn(app, "memory", "list").OK(t).Says(t, "the widget cache warms at boot")
	})

	w.Step("day1/the-printed-step-drops-it", func() {
		lap.LoreIn(app, "memory", "add", "--body", "x").Refused(t, "E_NOT_A_STORE", "lore store remove --name shared")
		lap.LoreIn(app, "store", "remove", "--name", "shared", "--yes").OK(t)
		lap.LoreIn(app, "doctor").Never(t, "store shared is attached")
		lap.LoreIn(app, "memory", "add", "--body", "the widget cache is warm by noon").OK(t)
	})
}
