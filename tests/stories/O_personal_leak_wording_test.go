//go:build stories && !windows

package stories

// O_personal_leak_wording_test.go — devco:D-1049 (bug hunt H-312, a side
// item of #231): a personal repo that belongs to no org. A commit quoting a
// personal prompt is refused, and the refusal said "would share internal
// content with the client repo" and the history check said "the client and
// anyone with a clone": there is no client and no org here. Now both name
// the repo as lore knows it: a personal repo, no org.

import "testing"

func TestStoryOPersonalLeakWording(t *testing.T) {
	s := New(t, "O")
	m := s.Person("Alice Example", "alice@example.test")
	app := s.Seed(s.Remote("github.com/alice-example/demo-app"), func(dir string) { PlainRepo(t, dir) })
	me := s.Remote("github.com/alice-example/me")
	h := m.Clone(app, "demo-app")
	const passage = "Summarise the open pull requests of the widgets service and list every reviewer who has not answered yet in one table"
	m.LoreIn(h, "init", "--name", "demo-app", "--yes").OK(t)
	m.LoreIn(h, "store", "init", "--name", "me", "--url", me.SSHURL(), "--yes").OK(t)
	m.LoreIn(h, "prompt", "add", "--title", "weekly review", "--body", passage, "--to", "me", "--yes").OK(t)
	h.Git("add", "-A")
	h.Git("commit", "-q", "--no-verify", "-m", "lore init")

	s.Step("D-1049/the-commit-refusal-names-a-personal-repo-not-a-client-repo", func() {
		m.LoreIn(h, "whoami").OK(t).Says(t, "no org")
		h.WriteFile("docs/prompts.md", "line one\n\n"+passage+"\n")
		h.Git("add", "docs/prompts.md")
		r := h.TryGit("commit", "-q", "-m", "add prompts doc")
		if r.Code == 0 {
			t.Fatalf("a commit quoting a personal prompt passed: %s", r)
		}
		r.Says(t, "E_LEAK_BLOCKED", "would share internal content with this repo (a personal repo, no org):", "docs/prompts.md:3").
			Never(t, "client", "<org>")
		m.LoreIn(h, "check", "leaks", "--json").Says(t, "a personal repo, no org").Never(t, "client", "<org>")
	})

	s.Step("D-1049/the-history-check-names-no-client-in-a-personal-repo", func() {
		h.Git("commit", "-q", "--no-verify", "-m", "add prompts doc")
		r := m.LoreIn(h, "check", "leaks", "--history")
		if r.Code == 0 {
			t.Fatalf("the history check passed a commit quoting a personal prompt: %s", r)
		}
		r.Says(t, "anyone with a clone can read every commit").Never(t, "client")
	})
}
