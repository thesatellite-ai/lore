//go:build journeys && !windows

package journeys

// storeclone_identity_test.go — devco:D-1166 (H-427): Kim keeps her
// personal store in git and works in repos with their own git identities
// (one with a side-project email, one with none). `lore fix` in each used
// to rewrite the personal store clone's user.email to the git identity of
// the repo it ran in, flipping it between repos (and, with no email in the
// repo or the global git config, to the made-up kim@<host>). Now the clone
// keeps its git user; it comes only from the identity set in lore's
// config, and a change there is written once.

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestJourneySoloStoreCloneIdentityStaysD1166(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	kim := w.Persona("Kim Park", "kim@notes.example")
	lap := kim.Laptop()
	bare := filepath.Join(w.Root, "srv", "git", "kim-notes.git")
	w.Git(w.Root, "init", "-q", "--bare", "-b", "main", bare)
	app := jPlainRepo(t, lap, w.Remote("github.com/kimpark/app"), filepath.Join(lap.Home, "work", "app"))
	side := jPlainRepo(t, lap, w.Remote("github.com/kimpark/side"), filepath.Join(lap.Home, "work", "side"))
	side.Git("config", "user.email", "kim@side.example")
	clone := filepath.Join(lap.Home, ".lore", "stores", "_local", "kim-notes")
	email := func() string { return strings.TrimSpace(w.TryGit(clone, "config", "--local", "user.email").Stdout) }

	w.Step("day1/personal-store-and-two-repos", func() {
		lap.LoreIn(app, "init", "--non-interactive", "--name=app").OK(t)
		lap.LoreIn(app, "store", "init", "me", bare, "--yes").OK(t)
		lap.LoreIn(app, "memory", "add", "--body", "the billing cron runs at 02:00 UTC", "--to", "me").OK(t)
		lap.LoreIn(side, "init", "--non-interactive", "--name=side").OK(t)
	})

	w.Step("day2/lore-fix-in-each-repo-keeps-the-clone-identity", func() {
		start := email()
		for _, c := range []string{"side", "app", "side"} {
			repo := app
			if c == "side" {
				repo = side
			}
			lap.LoreIn(repo, "fix").Never(t, "git user set to")
			if got := email(); got != start || strings.Contains(got, "side.example") {
				t.Fatalf("lore fix in %s: store clone user.email %q → %q (flipped to the repo's identity)", c, start, got)
			}
		}
	})

	w.Step("day3/an-identity-set-in-lore-is-written-once", func() {
		lap.LoreIn(app, "identity", "set", "--identity", "Kim Park <kim@work.example>", "--yes").OK(t)
		lap.LoreIn(side, "fix").OK(t).Says(t, "git user set to Kim Park <kim@work.example>")
		lap.LoreIn(app, "fix").OK(t).Never(t, "git user set to")
		lap.LoreIn(side, "fix").OK(t).Never(t, "git user set to")
		if got := email(); got != "kim@work.example" {
			t.Fatalf("store clone user.email = %q, want kim@work.example", got)
		}
	})
}
