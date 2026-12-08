//go:build stories && !windows

package stories

// O_leak_allow_reason_test.go — devco:D-1080 (bug hunt H-343, #268): a
// decision in a client repo's own store folder names four public setting
// names that a doc line of the client repo already has on its remote.
// Changing only the end of that line was refused for the unchanged names
// (the whole changed line counted as new), and an allow whose reason
// repeated the public names (the natural way to say what is public)
// became a note itself: the commit it allowed was refused again naming
// the allow, and every later commit of the names asked for one more
// allow. A changed line now passes (commit and push) when its matched
// words were on that same line on the remote, a new line repeating them
// in that file still refuses (D-720, D-728), an allow's reason is never a
// note, and a passage new to the remote still refuses, for the decision
// only.

import (
	"regexp"
	"testing"
)

func TestStoryOLeakAllowReason(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	widgets := s.Seed(s.Remote("github.com/acme-client/widgets"), func(dir string) { PlainRepo(t, dir) })
	const (
		names  = "widget.favicon_ico, widget.apple_touch_icon, widget.icon_192, widget.icon_512"
		later  = "every icon upload is checked for its exact size before the widget starts"
		reason = "the setting names " + names + " and the sentence " + later + " are public"
	)
	line := func(end string) string {
		return "# Settings\n\n| `WIDGET_DIR` | " + names + " | Folder of files; a file there locks its " + end + " |\n"
	}

	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})

	wc := ada.CloneTo(widgets, ada.OrgDir("widgets"))
	wc.WriteFile("docs/config.md", line("setting."))
	wc.Git("add", "docs/config.md")
	wc.Git("commit", "-q", "-m", "docs")
	wc.Git("push", "-q", "origin", "HEAD")

	var dec string
	s.Step("D-1080/a-decision-in-the-repo-folder-names-the-public-settings", func() {
		ada.LoreIn(pc, "store", "folder", "add", "--store", oOrg, "--folder", "app").OK(t)
		ada.LoreIn(wc, "org", "link", "--org", oOrg, "--project", "app", "--yes").OK(t)
		dec = regexp.MustCompile(`dec_[0-9a-f]{32}`).FindString(ada.LoreIn(pc, "decision", "add", "--to", oOrg+"/app", "--title", "Icons can be uploaded",
			"--body", "Chosen: four uploads, settings "+names+", stored like the logo. Then "+later+".", "--yes").OK(t).Out())
		if dec == "" {
			t.Fatal("decision add printed no dec_ id")
		}
		ada.LoreIn(pc, "sync").OK(t)
	})

	s.Step("D-1080/a-changed-line-whose-passage-the-remote-has-passes", func() {
		wc.WriteFile("docs/config.md", line("setting, and a wrong-size file stops the start."))
		wc.Git("add", "docs/config.md")
		r := wc.TryGit("commit", "-q", "-m", "docs: wrong-size files")
		if r.Code != 0 {
			t.Fatalf("a changed line was refused for setting names it already held on the remote: %s", r)
		}
		r.Says(t, "docs/config.md:3 matches internal note "+dec, "already in docs/config.md", "shares nothing new").Never(t, "E_LEAK_BLOCKED")
		if p := wc.TryGit("push", "-q", "origin", "HEAD"); p.Code != 0 {
			t.Fatalf("the push of a changed line whose passage was on it before was refused: %s", p)
		}
	})

	s.Step("D-1080/a-new-line-repeating-the-passage-in-that-file-still-refuses", func() {
		wc.WriteFile("docs/config.md", line("setting, and a wrong-size file stops the start.")+"\nAlso: "+names+".\n")
		wc.Git("add", "docs/config.md")
		r := wc.TryGit("commit", "-q", "-m", "docs: repeat")
		if r.Code == 0 {
			t.Fatalf("a new line repeating the decision's words in the file that holds them passed: %s", r)
		}
		r.Says(t, "E_LEAK_BLOCKED", "docs/config.md:5", dec)
		wc.Git("commit", "-q", "--no-verify", "-m", "docs: repeat")
		if p := wc.TryGit("push", "-q", "origin", "HEAD"); p.Code == 0 {
			t.Fatalf("the push of a new line repeating the decision's words passed: %s", p)
		}
		wc.Git("reset", "-q", "--hard", "HEAD~1")
	})

	s.Step("D-1080/an-allow-whose-reason-repeats-the-passage-is-no-note", func() {
		wc.WriteFile("docs/start.md", "# Start\n\nNote: "+later+".\n")
		wc.Git("add", "docs/start.md")
		r := wc.TryGit("commit", "-q", "-m", "docs: start")
		if r.Code == 0 {
			t.Fatalf("a passage of the decision new to the remote passed: %s", r)
		}
		r.Says(t, "E_LEAK_BLOCKED", "docs/start.md:3", dec)
		ada.LoreIn(wc, "leaks", "allow", "--from-refusal", "--reason", reason, "--yes").OK(t)
		r = wc.TryGit("commit", "-q", "-m", "docs: start")
		if r.Code != 0 {
			t.Fatalf("the commit the allow approved was refused again: %s", r)
		}
		r.Says(t, "allowed by sal_").Never(t, "E_LEAK_BLOCKED", "matches internal note sal_")
	})

	s.Step("D-1080/the-next-file-refuses-for-the-decision-never-for-the-allow", func() {
		wc.WriteFile("docs/upload.md", "# Uploads\n\nRule: "+later+".\n")
		wc.Git("add", "docs/upload.md")
		r := wc.TryGit("commit", "-q", "-m", "docs: uploads")
		if r.Code == 0 {
			t.Fatalf("an allow for docs/start.md let the passage into another file: %s", r)
		}
		r.Says(t, "E_LEAK_BLOCKED", "docs/upload.md:3", dec).Never(t, "matches internal note sal_")
	})
}
