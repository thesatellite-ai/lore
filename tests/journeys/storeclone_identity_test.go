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
	"os"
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
		// devco:D-1170: identity set itself writes it into the clone
		lap.LoreIn(app, "identity", "set", "--identity", "Kim Park <kim@work.example>", "--yes").OK(t).Says(t, "git user set to Kim Park <kim@work.example>")
		lap.LoreIn(side, "fix").OK(t).Never(t, "git user set to")
		lap.LoreIn(app, "fix").OK(t).Never(t, "git user set to")
		lap.LoreIn(side, "fix").OK(t).Never(t, "git user set to")
		if got := email(); got != "kim@work.example" {
			t.Fatalf("store clone user.email = %q, want kim@work.example", got)
		}
	})
}

// TestJourneyIdentitySetRewritesMadeUpCloneEmailD1170 — devco:D-1170
// (H-431): Kim's personal store clone still carries the address an older
// lore made up from her OS user and the host name (kim@<host>). `lore
// identity set` used to leave it there, and `lore fix` reached only the
// stores of the repo it ran in. Now identity set rewrites every store
// clone whose git user is lore's to replace, lore fix does the same for
// clones no repo opened, and an email Kim chose for a store stays.
func TestJourneyIdentitySetRewritesMadeUpCloneEmailD1170(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	kim := w.Persona("Kim Park", "kim@notes.example")
	lap := kim.Laptop()
	bare := filepath.Join(w.Root, "srv", "git", "kim-notes.git")
	w.Git(w.Root, "init", "-q", "--bare", "-b", "main", bare)
	app := jPlainRepo(t, lap, w.Remote("github.com/kimpark/app"), filepath.Join(lap.Home, "work", "app"))
	clone := filepath.Join(lap.Home, ".lore", "stores", "_local", "kim-notes")
	extra := filepath.Join(lap.Home, ".lore", "stores", "kimpark", "archive")
	mine := filepath.Join(lap.Home, ".lore", "stores", "kimpark", "side")
	email := func(dir string) string {
		return strings.TrimSpace(w.TryGit(dir, "config", "--local", "user.email").Stdout)
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "laptop.local"
	}
	madeUp := "kim@" + host

	w.Step("day1/a-clone-on-a-made-up-address", func() {
		lap.LoreIn(app, "init", "--non-interactive", "--name=app").OK(t)
		lap.LoreIn(app, "store", "init", "me", bare, "--yes").OK(t)
		lap.LoreIn(app, "memory", "add", "--body", "the billing cron runs at 02:00 UTC", "--to", "me").OK(t)
		// what an older lore left: the OS user at the host name, in the clone
		w.Git(clone, "config", "user.email", madeUp)
		w.Git(clone, "config", "user.name", "kim")
	})

	w.Step("day2/identity-set-rewrites-the-clone", func() {
		lap.LoreIn(app, "identity", "set", "--identity", "Kim Park <kim@work.example>", "--yes").OK(t).
			Says(t, "git user set to Kim Park <kim@work.example>").Says(t, "was "+madeUp)
		if got := email(clone); got != "kim@work.example" {
			t.Fatalf("after identity set the personal store clone's user.email = %q, want kim@work.example", got)
		}
		lap.LoreIn(app, "fix").OK(t).Never(t, "git user set to")
	})

	w.Step("day3/lore-fix-reaches-clones-no-repo-opened", func() {
		for _, dir := range []string{extra, mine} {
			w.Git(w.Root, "clone", "-q", bare, dir)
		}
		w.Git(extra, "config", "user.email", madeUp)
		w.Git(mine, "config", "user.email", "kim@side.example") // chosen for that store by hand
		lap.LoreIn(app, "fix").OK(t).Says(t, "store clone identities").Says(t, "kimpark/archive: git user set to Kim Park <kim@work.example>")
		if got := email(extra); got != "kim@work.example" {
			t.Fatalf("lore fix left the made-up address in a clone no repo opened: %q", got)
		}
		if got := email(mine); got != "kim@side.example" {
			t.Fatalf("lore fix replaced the email Kim chose for a store: %q", got)
		}
		lap.LoreIn(app, "fix").OK(t).Never(t, "store clone identities")
	})
}
