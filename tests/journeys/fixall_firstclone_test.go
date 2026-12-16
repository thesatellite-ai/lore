//go:build journeys && !windows

package journeys

// fixall_firstclone_test.go — H-368 (devco:D-1104): Pat sets up the app
// repo with a shared store and a memory in it; Dana clones the repo on a
// machine that never cloned that store and runs `lore fix --all`. Each
// repo's run under --all leaves the fetch of the existing clones to the
// parent, and it skipped the first fetch of the store too: the store read
// as empty, an empty clone with a new branch was made, and Dana never saw
// Pat's memory. Now that run fetches the store it never cloned.

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneyFixAllClonesAStoreItNeverHad(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	pat := w.Persona("Pat Lee", "pat@widgets.example").Laptop()
	dana := w.Persona("Dana Reyes", "dana@widgets.example").Laptop()
	app := w.Remote("github.com/widgets/app")
	shared := w.Remote("github.com/widgets/shared-notes")
	var mine *teamharness.Clone

	w.Step("day1/pat-shares-a-store-through-the-repo", func() {
		c := pat.Clone(app, "app")
		pat.LoreIn(c, "init", "--yes").OK(t)
		pat.LoreIn(c, "store", "init", "--name", "shared", "--url", shared.SSHURL(), "--yes").OK(t)
		pat.LoreIn(c, "memory", "add", "--to", "shared", "--body", "the widget cache warms at boot").OK(t)
		pat.LoreIn(c, "sync").OK(t)
		c.Git("add", "-A")
		c.Git("commit", "-q", "--no-verify", "-m", "share the notes store")
		c.Git("push", "-q", "origin", "HEAD")
	})

	w.Step("day1/dana-fixes-every-repo-on-a-new-machine", func() {
		mine = dana.Clone(app, "app")
		dana.Lore("", "fix", "--all", "--dirs", filepath.Dir(mine.Dir), "--yes")
		clones := dana.ClonesOfStore(shared)
		if len(clones) != 1 {
			t.Fatalf("clones of the shared store: %v, want one", clones)
		}
		if n := strings.TrimSpace(w.TryGit(clones[0], "rev-list", "--all", "--count").Stdout); n == "0" || n == "" {
			t.Fatalf("lore fix --all made an empty clone of the shared store (%q commits): the first fetch was skipped", n)
		}
		dana.LoreIn(mine, "memory", "list").OK(t).Says(t, "the widget cache warms at boot")
	})
}
