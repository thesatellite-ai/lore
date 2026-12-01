//go:build stories && !windows

package stories

// O_client_land_pr_test.go — devco:D-1046 (#226 item 5) on the owner-shaped
// machine (story O): a repo set up as an own project (row files committed)
// that the org later names a client repo. Its main takes changes only
// through pull requests by convention, with no branch protection to
// refuse a push. `lore sync` pushed a "lore: land N rows" commit straight
// onto it. Now the landing goes to branch lore/land for a pull request,
// main does not move, a second sync before the merge pushes nothing, and
// `git config lore.landdirect true` lands on main as before.

import (
	"regexp"
	"strings"
	"testing"
)

// oLandTaskID matches the id `task add` prints.
var oLandTaskID = regexp.MustCompile(`tsk_[0-9a-f]{32}`)

func TestStoryOClientRepoLandsThroughPullRequest(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	shopRemote := s.Remote("github.com/acme-client/shop")
	shop := s.Seed(shopRemote, func(dir string) { PlainRepo(t, dir) })

	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	sc := ada.CloneTo(shop, ada.OrgDir("shop"))
	oSetupFlow(t, ada, sc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	done := func(title string) {
		t.Helper()
		out := ada.Lore(sc.Dir, "task", "add", "--title", title, "--to", "repo").OK(t).Out()
		id := oLandTaskID.FindString(out)
		if id == "" {
			t.Fatalf("task add printed no id:\n%s", out)
		}
		ada.Lore(sc.Dir, "task", "done", "--id", id).OK(t)
	}

	s.Step("D-1046/an-own-project-later-named-a-client-repo", func() {
		ada.Lore(sc.Dir, "org", "config", "set", "--org", oOrg, "--key", "own", "--add", "github.com/acme-client/shop", "--yes").OK(t)
		ada.Lore(sc.Dir, "init", "--yes").OK(t)
		sc.Git("add", "-A")
		sc.TryGit("commit", "-q", "--no-verify", "-m", "lore").OK(t)
		sc.Git("push", "-q", "origin", "HEAD:main")
		ada.Lore(sc.Dir, "org", "config", "set", "--org", oOrg, "--key", "own", "--remove", "github.com/acme-client/shop", "--yes").OK(t)
		ada.Lore(sc.Dir, "org", "config", "set", "--org", oOrg, "--key", "repos", "--add", "github.com/acme-client/*", "--yes").OK(t)
		ada.Lore(sc.Dir, "whoami").Says(t, "client repo")
	})

	mainBefore := ""
	s.Step("D-1046/sync-lands-through-a-pull-request-branch", func() {
		done("ship the checkout fix")
		mainBefore = shopRemote.Rev("refs/heads/main")
		out := ada.Lore(sc.Dir, "sync").OK(t).Says(t, "went to branch lore/land, not main", "takes changes through pull requests", "git config lore.landdirect true").Out()
		if strings.Contains(out, "landed on main") {
			t.Fatalf("sync landed on the client repo's main:\n%s", out)
		}
		if after := shopRemote.Rev("refs/heads/main"); after != mainBefore {
			t.Fatalf("sync pushed to the client repo's main (%s -> %s):\n%s", mainBefore, after, out)
		}
		if !shopRemote.Has("refs/heads/lore/land") {
			t.Fatalf("no lore/land branch on the remote:\n%s", out)
		}
		// the step works where it is printed: gh for a GitHub remote, else its compare page
		if !strings.Contains(out, "gh pr create --base main --head lore/land --fill") && !strings.Contains(out, "https://github.com/acme-client/shop/compare/main...lore/land?expand=1") {
			t.Fatalf("no pull request step for the GitHub remote:\n%s", out)
		}
	})

	s.Step("D-1046/a-second-sync-before-the-merge-pushes-nothing", func() {
		pr := shopRemote.Rev("refs/heads/lore/land")
		ada.Lore(sc.Dir, "sync").OK(t).Says(t, "wait for their pull request in branch lore/land")
		if now := shopRemote.Rev("refs/heads/lore/land"); now != pr {
			t.Fatalf("a second sync pushed lore/land again (%s -> %s)", pr, now)
		}
		if now := shopRemote.Rev("refs/heads/main"); now != mainBefore {
			t.Fatalf("a second sync moved main")
		}
	})

	s.Step("D-1046/landdirect-opts-back-into-direct-landing", func() {
		sc.Git("config", "lore.landdirect", "true")
		done("tidy the cart page")
		ada.Lore(sc.Dir, "sync").OK(t).Says(t, "landed on main")
		if now := shopRemote.Rev("refs/heads/main"); now == mainBefore {
			t.Fatal("with lore.landdirect true the rows did not land on main")
		}
	})
}
