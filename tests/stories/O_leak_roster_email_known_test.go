//go:build stories && !windows

package stories

// O_leak_roster_email_known_test.go — devco:D-1121 (bug hunt H-383): a
// client repo's config line holds a roster member's company address that is
// already on the remote, unchanged. A release cherry-pick of a commit that
// edits that line (a version bump beside the address) was refused by the
// roster e-mail rule, and the refusal offered no allow, so the only way on
// was --no-verify, which turns every check off. The rule now checks only
// what a commit introduces: an address the remote already holds shares
// nothing new and passes, named in the output (commit, conflicted
// cherry-pick, push). A new address still refuses, now with a `lore leaks
// allow` line that works; an address the remote holds only in a file an
// allow let it into still refuses elsewhere.

import (
	"regexp"
	"testing"
)

func TestStoryOLeakRosterEmailKnown(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	widgets := s.Seed(s.Remote("github.com/acme-client/widgets"), func(dir string) { PlainRepo(t, dir) })
	addr := oAdminOrg.Email

	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	ada.LoreIn(pc, "store", "folder", "add", "--store", oOrg, "--folder", "app").OK(t)
	ada.LoreIn(pc, "sync").OK(t)

	wc := ada.CloneTo(widgets, ada.OrgDir("widgets"))
	ada.LoreIn(wc, "org", "link", "--org", oOrg, "--project", "app", "--yes").OK(t)

	s.Step("D-1121/a-new-roster-address-refuses-with-an-allow-that-works", func() {
		wc.WriteFile("notify.yaml", "contact: "+addr+"\n")
		wc.Git("add", "notify.yaml")
		r := wc.TryGit("commit", "-q", "-m", "notify contact")
		if r.Code == 0 {
			t.Fatalf("a roster address new to the remote passed: %s", r)
		}
		r.Says(t, "E_LEAK_BLOCKED", "notify.yaml:1", "names the email of a person on the roster", "lore leaks allow --note ")
		m := regexp.MustCompile(`lore leaks allow --note (act_[0-9a-f]{32}) --file notify\.yaml --match-hash ([0-9]+)`).FindStringSubmatch(r.Out())
		if m == nil {
			t.Fatalf("the refusal prints no lore leaks allow line for the address in notify.yaml: %s", r)
		}
		ada.LoreIn(wc, "leaks", "allow", "--note", m[1], "--file", "notify.yaml", "--match-hash", m[2], "--reason", "the support contact is public").OK(t)
		ada.LoreIn(pc, "sync").OK(t)
		if r := wc.TryGit("commit", "-q", "-m", "notify contact"); r.Code != 0 {
			t.Fatalf("the printed allow did not let the address through: %s", r)
		}
		if r := wc.TryGit("push", "-q", "origin", "HEAD"); r.Code != 0 {
			t.Fatalf("the push of the allowed address was refused: %s", r)
		}
	})

	s.Step("D-1121/an-address-the-remote-holds-only-by-an-allow-refuses-elsewhere", func() {
		wc.WriteFile("other.yaml", "owner: "+addr+"\n")
		wc.Git("add", "other.yaml")
		r := wc.TryGit("commit", "-q", "-m", "other owner")
		if r.Code == 0 {
			t.Fatalf("an address the remote holds only in the file an allow names passed in another file: %s", r)
		}
		r.Says(t, "E_LEAK_BLOCKED", "other.yaml:1").Never(t, "shares nothing new")
		// --from-refusal approves it too, named as the person's address
		ada.LoreIn(wc, "leaks", "allow", "--from-refusal", "--reason", "the owner line is public").OK(t).Says(t, "the address of act_", "may ship in other.yaml")
		ada.LoreIn(pc, "sync").OK(t)
		if r := wc.TryGit("commit", "-q", "-m", "other owner"); r.Code != 0 {
			t.Fatalf("the allow --from-refusal wrote did not let the address through: %s", r)
		}
		wc.Git("reset", "-q", "--hard", "HEAD~1") // never pushed: the remote holds the address only in notify.yaml
	})

	// the address reached deploy.yaml on the remote before the guard (an
	// older history): the release branch and main both have it
	wc.WriteFile("deploy.yaml", "owner: "+addr+"  # v1\nreplicas: 1\n")
	wc.Git("add", "deploy.yaml")
	wc.Git("commit", "-q", "--no-verify", "-m", "deploy config")
	wc.Git("push", "-q", "--no-verify", "origin", "HEAD")
	wc.Git("branch", "release")
	wc.Git("push", "-q", "--no-verify", "origin", "release")

	s.Step("D-1121/editing-a-line-that-already-holds-the-address-passes", func() {
		wc.WriteFile("deploy.yaml", "owner: "+addr+"  # v2\nreplicas: 1\n")
		wc.Git("add", "deploy.yaml")
		r := wc.TryGit("commit", "-q", "-m", "bump to v2")
		if r.Code != 0 {
			t.Fatalf("a commit that keeps an address the remote already has was refused: %s", r)
		}
		r.Says(t, "deploy.yaml:1", "already in deploy.yaml", "shares nothing new").Never(t, "E_LEAK_BLOCKED")
		if r := wc.TryGit("push", "-q", "origin", "HEAD"); r.Code != 0 {
			t.Fatalf("the push of an address the remote already has was refused: %s", r)
		}
	})

	s.Step("D-1121/a-release-cherry-pick-of-that-change-passes", func() {
		wc.Git("checkout", "-q", "release")
		wc.WriteFile("deploy.yaml", "owner: "+addr+"  # v1-hotfix\nreplicas: 1\n")
		wc.Git("add", "deploy.yaml")
		if r := wc.TryGit("commit", "-q", "-m", "hotfix"); r.Code != 0 {
			t.Fatalf("a hotfix on the release branch beside the address was refused: %s", r)
		}
		if r := wc.TryGit("cherry-pick", "main"); r.Code == 0 {
			t.Fatalf("the cherry-pick was meant to conflict on the owner line: %s", r)
		}
		wc.WriteFile("deploy.yaml", "owner: "+addr+"  # v2\nreplicas: 1\n")
		wc.Git("add", "deploy.yaml")
		r := wc.With("GIT_EDITOR=true").TryGit("cherry-pick", "--continue")
		if r.Code != 0 {
			t.Fatalf("the release cherry-pick of a line that already holds the address was refused: %s", r)
		}
		r.Never(t, "E_LEAK_BLOCKED")
		if r := wc.TryGit("push", "-q", "origin", "release"); r.Code != 0 {
			t.Fatalf("the push of the release cherry-pick was refused: %s", r)
		}
	})
}
