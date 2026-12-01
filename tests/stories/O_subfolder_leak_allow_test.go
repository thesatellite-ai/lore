//go:build stories && !windows

package stories

// O_subfolder_leak_allow_test.go — devco:D-1047 (bug hunt H-310, #231): a
// notes repo whose lore project sits in a subfolder (git top notes/, lore
// project notes/journal/). A file outside the subfolder quotes a personal
// prompt word for word, so the commit is refused, naming the file from the
// repo top. `lore leaks allow --from-refusal` and the printed one-passage
// line, both run in the lore subfolder, stored the file as
// journal/docs/…, so the allow never matched and every commit was refused
// again. Now both store the path the refusal names and the commit passes.

import (
	"regexp"
	"testing"
)

func TestStoryOSubfolderLeakAllow(t *testing.T) {
	s := New(t, "O")
	m := s.Person("Alice Example", "alice@example.test")
	notes := s.Seed(s.Remote("github.com/alice-example/notes"), func(dir string) { PlainRepo(t, dir) })
	me := s.Remote("github.com/alice-example/me")
	h := m.Clone(notes, "notes")
	j := h.In("journal")
	const (
		passage  = "Summarise the open pull requests of the widgets service and list every reviewer who has not answered yet in one table"
		passage2 = "Draft a short release note for the demo app that names every fixed bug and links the pull request for each one"
		reason   = "public example"
	)
	m.LoreIn(j, "init", "--name", "demo-app", "--yes").OK(t)
	m.LoreIn(j, "store", "init", "--name", "me", "--url", me.SSHURL(), "--yes").OK(t)
	m.LoreIn(j, "prompt", "add", "--title", "weekly review", "--body", passage, "--to", "me", "--yes").OK(t)
	m.LoreIn(j, "prompt", "add", "--title", "release note", "--body", passage2, "--to", "me", "--yes").OK(t)
	h.Git("add", "-A")
	h.Git("commit", "-q", "--no-verify", "-m", "lore init")

	s.Step("D-1047/from-refusal-in-the-subfolder-lets-the-commit-through", func() {
		h.WriteFile("docs/prompts.md", "line one\n\n"+passage+"\n\nline two\n\n"+passage2+"\n")
		h.Git("add", "docs/prompts.md")
		r := h.TryGit("commit", "-q", "-m", "add prompts doc")
		if r.Code == 0 {
			t.Fatalf("a commit quoting two personal prompts passed: %s", r)
		}
		r.Says(t, "E_LEAK_BLOCKED", "docs/prompts.md:3", "docs/prompts.md:7", "lore leaks allow --from-refusal")
		m.LoreIn(j, "leaks", "allow", "--from-refusal", "--reason", reason, "--yes").OK(t).
			Says(t, "may ship in docs/prompts.md").Never(t, "journal/docs/prompts.md")
		m.LoreIn(j, "secrets", "allow", "list").OK(t).Says(t, "file docs/prompts.md").Never(t, "journal/docs")
		if c := h.TryGit("commit", "-q", "-m", "add prompts doc"); c.Code != 0 {
			t.Fatalf("the commit the refusal's allow approved is still refused: %s", c)
		}
	})

	s.Step("D-1047/the-printed-line-run-in-the-subfolder-lets-the-commit-through", func() {
		h.WriteFile("docs/more.md", "\n"+passage+"\n")
		h.Git("add", "docs/more.md")
		r := h.TryGit("commit", "-q", "-m", "more")
		if r.Code == 0 {
			t.Fatalf("a commit quoting the prompt in a new file passed: %s", r)
		}
		mm := regexp.MustCompile(`lore leaks allow --note (prm_[0-9a-f]{32}) --file docs/more\.md --match-hash ([0-9]+) --reason`).FindStringSubmatch(r.Out())
		if mm == nil {
			t.Fatalf("the refusal prints no allow line for docs/more.md: %s", r)
		}
		m.LoreIn(j, "leaks", "allow", "--note", mm[1], "--file", "docs/more.md", "--match-hash", mm[2], "--reason", reason, "--yes").OK(t).
			Says(t, "may ship in docs/more.md").Never(t, "journal/docs/more.md")
		if c := h.TryGit("commit", "-q", "-m", "more"); c.Code != 0 {
			t.Fatalf("the commit the printed allow line approved is still refused: %s", c)
		}
	})
}
