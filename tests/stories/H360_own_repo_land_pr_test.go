//go:build stories && !windows

package stories

// H360_own_repo_land_pr_test.go — issue #1, own repos (devco:D-1096).
//
// An own repo (no org, no client mark) whose main sits on a shared remote
// got its finished live rows pushed straight onto that main by `lore sync`
// as "lore: land N rows": no branch, no pull request, though the team
// takes every change to main through pull requests. Only client repos went
// through branch lore/land (devco:D-1046). Now every repo whose remote is
// at a network address does, with `git config lore.landdirect true` as the
// opt-in to push straight to main; an own repo whose remote is a local
// path (a personal scratch remote) and a repo with no remote land as
// before.
//
// Lifecycle order (H360): own repo on a shared remote, a finished task →
// sync: branch lore/land + the pull request step, main unchanged → sync
// again before the merge: nothing pushed → the pull request merges → sync:
// the rows leave live, main unchanged by lore → lore.landdirect true, a
// second finished task → sync: lands on main → a clone over a local-path
// remote: lands on main → a clone with no remote: nothing pushed, no
// error.

import (
	"regexp"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// h360TaskID matches the id `task add` prints.
var h360TaskID = regexp.MustCompile(`tsk_[0-9a-f]{32}`)

func TestStoryH360OwnRepoLandsThroughPullRequest(t *testing.T) {
	s := New(t, "H360")
	remote := s.Seed(s.Remote("github.com/acme-co/demo-app"), func(dir string) { PlainRepo(t, dir) })
	alice := s.Person("Alice Doe", "alice@acme.example")
	app := alice.Clone(remote, "demo-app")
	done := func(c *teamharness.Clone, title string) string {
		t.Helper()
		out := alice.LoreIn(c, "task", "add", "--title", title, "--body", "h360", "--commitment", "accepted").OK(t).Out()
		id := h360TaskID.FindString(out)
		if id == "" {
			t.Fatalf("task add printed no id:\n%s", out)
		}
		alice.LoreIn(c, "task", "done", "--id", id).OK(t)
		return id
	}
	setup := func(c *teamharness.Clone) {
		t.Helper()
		alice.LoreIn(c, "init", "--yes").OK(t)
		c.CommitAll("chore: lore init")
	}
	setup(app)
	app.Git("push", "-q", "origin", "HEAD:main")
	alice.LoreIn(app, "whoami").Never(t, "client repo")

	mainBefore, pr := "", ""
	s.Step("D-1096/own-repo-on-a-shared-remote-lands-through-lore-land", func() {
		done(app, "ship the checkout fix")
		mainBefore = remote.Rev("refs/heads/main")
		out := alice.LoreIn(app, "sync", "run", "--yes").OK(t).
			Says(t, "went to branch lore/land, not main: main on a shared remote takes lore's landings through pull requests", "git config lore.landdirect true").
			Never(t, "landed on main", "client repo").Out()
		if now := remote.Rev("refs/heads/main"); now != mainBefore {
			t.Fatalf("#1: an own repo's sync pushed to the shared main (%s -> %s): %v\n%s", mainBefore, now, remote.Log("refs/heads/main"), out)
		}
		if pr = remote.Rev("refs/heads/lore/land"); pr == "" {
			t.Fatalf("no lore/land branch on the remote:\n%s", out)
		}
		if !strings.Contains(out, "gh pr create --base main --head lore/land --fill") && !strings.Contains(out, "https://github.com/acme-co/demo-app/compare/main...lore/land?expand=1") {
			t.Fatalf("the line names no pull request step that works on GitHub:\n%s", out)
		}
	})

	s.Step("D-1096/a-sync-before-the-merge-pushes-nothing", func() {
		alice.LoreIn(app, "sync", "run", "--yes").OK(t).Says(t, "wait for their pull request in branch lore/land")
		if now := remote.Rev("refs/heads/lore/land"); now != pr {
			t.Fatalf("a second sync pushed lore/land again (%s -> %s)", pr, now)
		}
	})

	s.Step("D-1096/after-the-merge-the-rows-leave-live", func() {
		s.Git(remote.Dir, "update-ref", "refs/heads/main", pr, mainBefore) // the pull request merges (fast-forward)
		alice.LoreIn(app, "sync", "run", "--yes").OK(t)
		alice.LoreIn(app, "sync", "run", "--yes").OK(t).Never(t, "lore/land", "landed on main")
		if now := remote.Rev("refs/heads/main"); now != pr {
			t.Fatalf("main moved after the merge: %s, want %s", now, pr)
		}
	})

	s.Step("D-1096/landdirect-true-lands-on-main", func() {
		app.Git("config", "lore.landdirect", "true")
		done(app, "ship the search fix")
		alice.LoreIn(app, "sync", "run", "--yes").OK(t).Says(t, "landed on main").Never(t, "lore/land")
		if now := remote.Rev("refs/heads/main"); now == pr {
			t.Fatalf("with lore.landdirect true the row did not land on main")
		}
		if now := remote.Rev("refs/heads/lore/land"); now != pr {
			t.Fatalf("a direct landing also pushed lore/land")
		}
	})

	s.Step("D-1096/a-local-path-remote-lands-on-main-as-before", func() {
		scratchRemote := s.Seed(s.Remote("github.com/acme-co/scratch"), func(dir string) { PlainRepo(t, dir) })
		scratch := alice.CloneURL(scratchRemote, scratchRemote.Dir, "scratch")
		setup(scratch)
		scratch.Git("push", "-q", "origin", "HEAD:main")
		done(scratch, "try an idea")
		alice.LoreIn(scratch, "sync", "run", "--yes").OK(t).Says(t, "landed on main").Never(t, "lore/land")
		if scratchRemote.Has("refs/heads/lore/land") {
			t.Fatalf("a personal scratch remote got a lore/land branch")
		}
	})

	s.Step("D-1096/a-repo-with-no-remote-pushes-nothing", func() {
		solo := alice.Clone(s.Seed(s.Remote("github.com/acme-co/solo"), func(dir string) { PlainRepo(t, dir) }), "solo")
		solo.Git("remote", "remove", "origin")
		setup(solo)
		done(solo, "a local note")
		alice.LoreIn(solo, "sync", "run", "--yes").OK(t).Never(t, "lore/land", "landed on main")
	})
}
