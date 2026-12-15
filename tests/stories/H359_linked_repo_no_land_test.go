//go:build stories && !windows

package stories

// H359_linked_repo_no_land_test.go — issue #1 from nothing (devco:D-1095).
//
// A code repo wrote a task before it was linked: the task, its tasklist and
// the writer's actor row went live (refs/lore/live). Then the repo was
// linked to an org store folder as one of the org's own repos, and a later
// session wrote only to the store (--to). Once the live rows passed
// live.max_age, that session's `lore sync` copied them onto the code repo's
// main as "lore: land 3 rows (_root)" and pushed it straight to the remote:
// no branch, no pull request. Now the code repo's main never moves: the
// sync names the command that moves the rows to the linked folder, that
// command works as printed, and after it the rows are on the store remote.

import (
	"regexp"
	"strings"
	"testing"
)

// h359Move finds the move command the sync line ends with.
var h359Move = regexp.MustCompile(`move them there with: (lore [^\n]+)`)

func TestStoryH359LinkedRepoNeverLandsOnMain(t *testing.T) {
	s := New(t, "H359")
	codeRemote := s.Seed(s.Remote("github.com/acme-co/demo-app"), func(dir string) { PlainRepo(t, dir) })
	w := &r271World{s: s, alice: s.Person("Alice Doe", "alice@acme.example"), store: s.Remote("github.com/acme-co/notes")}
	w.app = w.alice.Clone(codeRemote, "demo-app")
	app := w.app
	w.lore("init").OK(t)
	app.CommitAll("chore: lore init")
	app.Git("push", "-q", "origin", "HEAD:main")

	// 1. before the link: a task goes live with its tasklist and actor
	task := w.task(t, "check widgets", "")
	w.lore("sync", "run", "--yes").OK(t)

	// 2. the repo is linked to a store folder (own repo, not the default)
	w.lore("store", "init", "--name", r271Org, "--url", w.store.SSHURL(), "--yes").OK(t)
	w.lore("org", "create", "--org", r271Org, "--store", w.store.SSHURL(), "--own", r271Own,
		"--key", "human:alice@acme.example", "--name", "Alice", "--yes").OK(t)
	w.lore("org", "link", "--org", r271Org, "--project", "demo-app", "--own", "--yes").OK(t)

	// 3. a later session writes only to the store, the live rows are past
	// live.max_age, and it syncs
	w.lore("decision", "add", "--to", r271Folder, "--title", "Use widgets v2", "--body", "Chosen for the demo.", "--yes").OK(t)
	s.AdvanceDays(8) // past live.max_age (7 days by default)
	before := codeRemote.Rev("refs/heads/main")
	sync := w.lore("sync", "run", "--yes").OK(t).Says(t, "stay off main")
	if after := codeRemote.Rev("refs/heads/main"); after != before {
		t.Fatalf("#1: a sync in a linked repo pushed to the code repo's main (%s -> %s): %v\n%s", before, after, codeRemote.Log("refs/heads/main"), sync.Out())
	}
	if len(w.store.FilesMatching("main", task)) != 0 {
		t.Fatalf("the task reached the store before the move")
	}

	// 4. the printed command moves the rows, as printed; the next sync
	// sends them to the store and still leaves the code repo's main alone
	m := h359Move.FindStringSubmatch(sync.Out())
	if m == nil {
		t.Fatalf("the sync names no move command:\n%s", sync.Out())
	}
	w.lore(strings.Fields(m[1])[1:]...).OK(t)
	w.lore("sync", "run", "--yes").OK(t).Never(t, "stay off main", "landed on main")
	if len(w.store.FilesMatching("main", task)) == 0 {
		t.Fatalf("#1: the moved task is not on the store remote")
	}
	if after := codeRemote.Rev("refs/heads/main"); after != before {
		t.Fatalf("#1: the code repo's main moved after the move: %v", codeRemote.Log("refs/heads/main"))
	}
	w.lore("doctor").Never(t, "never land on main")
}
