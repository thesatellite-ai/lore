//go:build stories && !windows

package stories

// O_row_name_allow_test.go — devco:D-1075 (bug hunt H-338, #261): a file
// in your own repo names the id of a row of your personal store on
// purpose (a prompt file's `source_row:` provenance line). The commit was
// refused ("names a row of store me") with no allow: the refusal printed
// only "Remove the internal text", --from-refusal found nothing (or, after
// an earlier text refusal, approved that older passage instead) and
// `--phrase <id>` answered "needs no allow". Now the refusal prints the
// allow line, --from-refusal approves exactly the findings of the last
// refusal, `--phrase <the --note id>` writes the same allow, each allow
// covers its own file only, and `lore doctor` names it. A later refusal
// with nothing allowable clears the kept one.

import (
	"regexp"
	"testing"
)

func TestStoryORowNameAllow(t *testing.T) {
	s := New(t, "O")
	m := s.Person("Alice Example", "alice@example.test")
	demo := s.Seed(s.Remote("github.com/alice-example/demo-app"), func(dir string) { PlainRepo(t, dir) })
	me := s.Remote("github.com/alice-example/me")
	h := m.Clone(demo, "demo-app")
	const (
		passage = "Summarise the open pull requests of the widgets service and list every reviewer who has not answered yet"
		reason  = "provenance: the prompt row this file was built from"
	)
	m.LoreIn(h, "init", "--name", "demo-app", "--yes").OK(t)
	m.LoreIn(h, "store", "init", "--name", "me", "--url", me.SSHURL(), "--yes").OK(t)
	id := regexp.MustCompile(`prm_[0-9a-f]{32}`).FindString(
		m.LoreIn(h, "prompt", "add", "--title", "weekly review", "--body", passage, "--to", "me", "--yes").OK(t).Out())
	if id == "" {
		t.Fatal("prompt add printed no prm_ id")
	}
	h.Git("add", "-A")
	h.Git("commit", "-q", "--no-verify", "-m", "lore init")
	provenance := "---\ntitle: weekly review\nsource_row: " + id + "\n---\nSummarise the open pull requests.\n"

	s.Step("D-1075/an-older-text-refusal-is-not-what-from-refusal-approves", func() {
		h.WriteFile("docs/draft.md", passage+"\n")
		h.Git("add", "docs/draft.md")
		if r := h.TryGit("commit", "-q", "-m", "draft"); r.Code == 0 {
			t.Fatalf("a commit quoting the personal prompt passed: %s", r)
		}
		h.Git("rm", "-q", "-f", "docs/draft.md")
		// a later refusal with nothing an allow covers (a credential)
		// replaces the kept one: --from-refusal never approves the draft's
		// passage the person no longer sees
		h.WriteFile("docs/token.md", "token: "+FakeSecret("rowname")+"\n")
		h.Git("add", "docs/token.md")
		if r := h.TryGit("commit", "-q", "-m", "token"); r.Code == 0 {
			t.Fatalf("a commit holding a credential passed: %s", r)
		}
		h.Git("rm", "-q", "-f", "docs/token.md")
		if r := m.LoreIn(h, "leaks", "allow", "--from-refusal", "--reason", reason, "--yes"); r.Code == 0 {
			t.Fatalf("--from-refusal approved an older refusal's passage: %s", r)
		} else {
			r.Says(t, "no leak refusal to approve").Never(t, "docs/draft.md")
		}

		h.WriteFile("docs/weekly-review.md", provenance)
		h.Git("add", "docs/weekly-review.md")
		r := h.TryGit("commit", "-q", "-m", "add weekly review prompt")
		if r.Code == 0 {
			t.Fatalf("a commit naming the personal row passed without an allow: %s", r)
		}
		r.Says(t, "E_LEAK_BLOCKED", "docs/weekly-review.md:3", "names a row of store me",
			"if naming "+id+" there is on purpose: lore leaks allow --note "+id+" --file docs/weekly-review.md --match-hash ")
		m.LoreIn(h, "leaks", "allow", "--from-refusal", "--reason", reason, "--yes").OK(t).
			Says(t, "the id "+id+" (at commit docs/weekly-review.md:3) may ship in docs/weekly-review.md").Never(t, "words of", "docs/draft.md")
		c := h.TryGit("commit", "-q", "-m", "add weekly review prompt")
		if c.Code != 0 {
			t.Fatalf("the commit --from-refusal approved is still refused: %s", c)
		}
		c.Says(t, "docs/weekly-review.md:3 names a row of store me, allowed by sal_", reason)
	})

	s.Step("D-1075/the-allow-covers-its-file-only-and-phrase-id-writes-one", func() {
		h.WriteFile("docs/monthly-review.md", provenance)
		h.Git("add", "docs/monthly-review.md")
		r := h.TryGit("commit", "-q", "-m", "add monthly review prompt")
		if r.Code == 0 {
			t.Fatalf("an allow for docs/weekly-review.md let the id through in docs/monthly-review.md: %s", r)
		}
		r.Says(t, "docs/monthly-review.md:3", "names a row of store me")
		m.LoreIn(h, "leaks", "allow", "--note", id, "--file", "docs/monthly-review.md", "--phrase", id, "--reason", reason, "--yes").OK(t).
			Says(t, "the id "+id+" may be named in docs/monthly-review.md").Never(t, "needs no allow")
		if c := h.TryGit("commit", "-q", "-m", "add monthly review prompt"); c.Code != 0 {
			t.Fatalf("the commit --phrase <id> approved is still refused: %s", c)
		}
		m.LoreIn(h, "doctor").Says(t, "the id "+id+" may be named in docs/weekly-review.md ("+reason, "the id "+id+" may be named in docs/monthly-review.md")
	})
}
