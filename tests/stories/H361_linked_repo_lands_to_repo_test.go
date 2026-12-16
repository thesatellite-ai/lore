//go:build stories && !windows

package stories

// H361_linked_repo_lands_to_repo_test.go — a linked repo still lands the
// rows written to it on purpose (devco:D-1097).
//
// D-1095 (#1) kept every live row of a repo linked to a store folder off
// its branch. That held the rows from before the link, as it should, but
// also every row written there with `--to repo` after the link: a client
// repo's own task never landed, never went to lore/land and never rode on
// the protected-main push (the leak trial's ride-along stopped). Now a row
// first written while the repo is linked lands like any repo row, and the
// row from before the link still stays off the branch.

import (
	"testing"
)

func TestStoryH361LinkedRepoLandsRowsWrittenToIt(t *testing.T) {
	s := New(t, "H361")
	codeRemote := s.Seed(s.Remote("github.com/acme-co/demo-app"), func(dir string) { PlainRepo(t, dir) })
	w := &r271World{s: s, alice: s.Person("Alice Doe", "alice@acme.example"), store: s.Remote("github.com/acme-co/notes")}
	w.app = w.alice.Clone(codeRemote, "demo-app")
	app := w.app
	w.lore("init").OK(t)
	app.CommitAll("chore: lore init")
	app.Git("push", "-q", "origin", "HEAD:main")

	// 1. before the link: a task goes live
	old := w.task(t, "check widgets", "")
	w.lore("sync", "run", "--yes").OK(t)

	// 2. the repo is linked to a store folder (own repo)
	w.lore("store", "init", "--name", r271Org, "--url", w.store.SSHURL(), "--yes").OK(t)
	w.lore("org", "create", "--org", r271Org, "--store", w.store.SSHURL(), "--own", r271Own,
		"--key", "human:alice@acme.example", "--name", "Alice", "--yes").OK(t)
	w.lore("org", "link", "--org", r271Org, "--project", "demo-app", "--own", "--yes").OK(t)

	// 3. after the link: a task written to the repo on purpose, finished
	mine := w.task(t, "fix checkout totals", "repo")
	w.lore("task", "done", mine).OK(t)
	s.AdvanceDays(8) // the old task is past live.max_age too

	// 4. the sync lands the row written to the repo (main, or lore/land
	// when the repo lands through a pull request) and holds the old one
	sync := w.lore("sync", "run", "--yes").OK(t).Says(t, "1 live row(s) of this repo stay off")
	landed := ""
	for _, ref := range []string{"main", "lore/land"} {
		if len(codeRemote.FilesMatching(ref, mine)) != 0 {
			landed = ref
		}
		if len(codeRemote.FilesMatching(ref, old)) != 0 {
			t.Fatalf("#1: the task from before the link reached %s:\n%s", ref, sync.Out())
		}
	}
	if landed == "" {
		t.Fatalf("D-1097: the task written to the linked repo with --to repo never landed:\n%s", sync.Out())
	}
}
