//go:build stories && !windows

package stories

// O_leak_allow_otherstore_test.go — devco:D-1077 (bug hunt H-340, #265):
// the org runs a main store and a second company store with its own
// folder; a client repo is linked to one folder of the main store only.
// The leak guard indexes every folder of the org, so it refused a commit
// quoting a note of the second store, and printed an allow that could not
// be made: `lore leaks allow --note <id>` answered E_NOT_FOUND "no row"
// and --from-refusal skipped the passage as "gone", while `lore show --id <id>`
// found the note. The only way through was --no-verify. Both now find the
// note where the guard and show do and record the allow in its own store.
// And a regex in code that shares character classes with a regex the note
// quotes (`[A-Za-z0-9_]` is "a za z0 9") no longer counts as 8 words in a
// row: a window of one- and two-rune fragments is no copy of a note.

import (
	"regexp"
	"testing"
)

func TestStoryOLeakAllowOtherStore(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	ops := s.Remote("github.com/" + oOwner + "/lore-ops")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	scratch := s.Seed(s.Remote("github.com/"+oOwner+"/scratch"), func(dir string) { PlainRepo(t, dir) })
	widgets := s.Seed(s.Remote("github.com/acme-client/widgets"), func(dir string) { PlainRepo(t, dir) })
	const (
		first  = "the support team reviews every new topic name before release"
		second = "a release note always says which customers asked for the change"
		reason = "approved public wording"
	)
	body := "Topic = [A-Za-z0-9_][A-Za-z0-9_.:/@-]*, max 200. Topic names: " + first + ". Second rule: " + second + "."

	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	var dec string

	s.Step("D-1077/a-note-in-a-second-company-store-of-the-org", func() {
		ada.LoreIn(pc, "store", "folder", "add", "--store", oOrg, "--folder", "app").OK(t)
		sc := ada.CloneTo(scratch, ada.OrgDir("scratch"))
		ada.LoreIn(sc, "store", "init", "--name", "ops", "--url", ops.SSHURL(), "--yes").OK(t)
		ada.LoreIn(pc, "org", "store", "add", "--org", oOrg, "--url", ops.SSHURL(), "--name", "ops", "--push", "--yes").OK(t)
		ada.LoreIn(pc, "store", "folder", "add", "--store", "ops", "--folder", "other").OK(t)
		dec = regexp.MustCompile(`dec_[0-9a-f]{32}`).FindString(
			ada.LoreIn(pc, "decision", "add", "--to", "ops/other", "--title", "topic names", "--body", body, "--yes").OK(t).Out())
		if dec == "" {
			t.Fatal("decision add printed no dec_ id")
		}
		ada.LoreIn(pc, "sync").OK(t)
	})

	wc := ada.CloneTo(widgets, ada.OrgDir("widgets"))
	ada.LoreIn(wc, "org", "link", "--org", oOrg, "--project", "app", "--yes").OK(t)
	hashRe := regexp.MustCompile(`--match-hash ([0-9]+)`)

	s.Step("D-1077/a-regex-sharing-character-classes-is-no-copy-of-the-note", func() {
		wc.WriteFile("main.go", "package main\n\nimport \"regexp\"\n\nvar idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@+-]{0,127}$`)\n")
		wc.Git("add", "main.go")
		ada.LoreIn(wc, "check", "leaks").OK(t).Never(t, "E_LEAK_BLOCKED", dec)
		if r := wc.TryGit("commit", "-q", "-m", "id pattern"); r.Code != 0 {
			t.Fatalf("a regex in code was refused as a copy of the note's regex: %s", r)
		}
	})

	s.Step("D-1077/leaks-allow-by-note-finds-the-note-of-the-other-store", func() {
		wc.WriteFile("topics.go", "package main\n\n// "+first+"\n")
		wc.Git("add", "topics.go")
		r := wc.TryGit("commit", "-q", "-m", "topic comment")
		if r.Code == 0 {
			t.Fatalf("a commit quoting the note of the other store passed: %s", r)
		}
		r.Says(t, "E_LEAK_BLOCKED", "topics.go:3", dec)
		m := hashRe.FindStringSubmatch(r.Out())
		if m == nil {
			t.Fatalf("the refusal printed no --match-hash: %s", r)
		}
		ada.LoreIn(wc, "leaks", "allow", "--note", dec, "--file", "topics.go", "--match-hash", m[1], "--reason", reason, "--yes").OK(t).
			Says(t, "this passage of "+dec+" may ship in topics.go").Never(t, "E_NOT_FOUND", "no row")
		c := wc.TryGit("commit", "-q", "-m", "topic comment")
		if c.Code != 0 {
			t.Fatalf("the commit the allow approved is still refused: %s", c)
		}
		c.Says(t, "topics.go:3 matches internal note "+dec, "allowed by sal_", reason)
	})

	s.Step("D-1077/from-refusal-allows-the-passage-of-the-other-store", func() {
		wc.WriteFile("notes.go", "package main\n\n// "+second+"\n")
		wc.Git("add", "notes.go")
		if r := wc.TryGit("commit", "-q", "-m", "release note comment"); r.Code == 0 {
			t.Fatalf("a commit quoting the second passage passed: %s", r)
		}
		ada.LoreIn(wc, "leaks", "allow", "--from-refusal", "--reason", reason, "--yes").OK(t).
			Says(t, "allowed 1 passage(s)", "may ship in notes.go").Never(t, "is gone", "skipped")
		if c := wc.TryGit("commit", "-q", "-m", "release note comment"); c.Code != 0 {
			t.Fatalf("the commit --from-refusal approved is still refused: %s", c)
		}
	})
}
