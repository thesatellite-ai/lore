//go:build stories && !windows

package stories

// O_moved_overlap_test.go — devco:D-1045 (#226 item 1) on the owner-shaped
// machine (story O): internal rows written in a client repo move out to
// the org folder with `lore move --from repo`; the rows kept in the repo
// had been written from them. Before, every edit of a kept row was refused
// ("matches internal note"), an allow made from the refusal's
// --match-hash stopped applying after a one-word rewrite or a re-render,
// and each refusal named only one passage per note, so allows came in
// rounds. Now the move records the text the kept rows already shared, an
// allow covers its passage through rewrites inside it, `lore leaks allow
// --from-refusal` approves every passage a refusal listed with one
// reason, and an allow never covers words of the note it did not approve.

import (
	"regexp"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestStoryOMovedOverlap(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	app := s.Seed(s.Remote("github.com/acme-client/ledger"), func(dir string) { PlainRepo(t, dir) })
	const (
		folder = "client_ledger"
		ruleA  = "Always reconcile the payroll export against the nightly settlement batch before anyone signs off the monthly close."
		ruleB  = "Ping the finance lead about the vendor delay before the invoice run."
		ruleC  = "The vendor asked for a discount of nine percent on the renewal in private."
	)
	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	ac := ada.CloneTo(app, ada.OrgDir("ledger"))
	ada.Lore(pc.Dir, "store", "folder", "add", oOrg, folder).OK(t)
	place := oOrg + "/" + folder
	idRe := regexp.MustCompile(`\b(dec|tsk)_[0-9a-f]{32}\b`)
	var dec string
	edit := func(body string) teamharness.Result {
		return ada.Lore(ac.Dir, "decision", "edit", "--id", dec, "--body", body, "--yes")
	}

	s.Step("D-1045/kept-rows-quote-the-rows-that-move", func() {
		ada.Lore(ac.Dir, "init", "--non-interactive", "--name=ledger").OK(t)
		ada.Lore(ac.Dir, "org", "link", "--org", oOrg, "--project", folder, "--yes").OK(t)
		dec = idRe.FindString(ada.Lore(ac.Dir, "decision", "add", "--to", "repo", "--title", "Payroll reconcile", "--body", ruleA+" Owners check the diff report.", "--yes").OK(t).Out())
		ada.Lore(ac.Dir, "task", "add", "--to", "repo", "--title", "Follow up with finance", "--body", "From the call: "+ruleA+" "+ruleB+" "+ruleC, "--yes").OK(t)
		if dec == "" {
			t.Fatal("no decision id")
		}
	})

	s.Step("D-1045/the-move-records-the-shared-text", func() {
		ada.Lore(ac.Dir, "move", "--from", "repo", "--where", "table=tasks", "--to", place, "--yes").OK(t).
			Says(t, "1 passage the rows kept in this client repo share with the moved rows recorded as already shared")
	})

	s.Step("D-1045/kept-rows-edit-without-approvals", func() {
		edit(ruleA + " Owners check the diff report every Friday.").OK(t)
		edit(strings.Replace(ruleA, "anyone ", "", 1) + " Owners check the diff report on Fridays.").OK(t)
	})

	s.Step("D-1045/one-refusal-lists-every-passage-and-one-command-allows-them", func() {
		body := strings.Replace(ruleA, "anyone ", "", 1) + " Owners check it. " + ruleB + " Also: " + ruleC
		r := edit(body).Refused(t, "E_LEAK_BLOCKED", "lore leaks allow --from-refusal --reason")
		if n := strings.Count(r.Out(), "matches internal note"); n != 2 {
			t.Fatalf("the refusal must name both new passages (each needs its own allow), named %d:\n%s", n, r.Out())
		}
		ada.Lore(ac.Dir, "leaks", "allow", "--from-refusal", "--yes").Refused(t, "missing required field reason")
		ada.Lore(ac.Dir, "leaks", "allow", "--from-refusal", "--reason", "public wording for the client", "--yes").OK(t).
			Says(t, "allowed 2 passage(s) the last repo write refusal listed", "may ship anywhere", "lore batch undo --id bat_")
		edit(body).OK(t)
		ada.Lore(ac.Dir, "leaks", "allow", "--from-refusal", "--reason", "again", "--yes").Refused(t, "no leak refusal to approve")
	})

	s.Step("D-1045/an-allow-never-covers-words-it-did-not-approve", func() {
		edit("From the call: "+ruleA).Refused(t, "E_LEAK_BLOCKED", "matches internal note")
	})

	s.Step("D-1045/the-commit-with-the-rerendered-files-passes", func() {
		ada.Lore(ac.Dir, "render").OK(t)
		ac.Git("add", "-A")
		if r := ac.TryGit("commit", "-q", "-m", "kept rows rewritten"); r.Code != 0 {
			t.Fatalf("the commit of the kept rows and their render is refused: %s", r)
		}
	})
}
