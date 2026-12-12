//go:build journeys && !windows

package journeys

// linked_commit_link_test.go — devco:D-1089: in a repo linked to a store
// folder by its remote, with no `lore init` (its .lore/ holds only the
// stores.yaml `lore store init` wrote there), `lore link add` resolves the
// linked folder's project like every other add. It failed E_NOT_FOUND
// "this repository has no lore project": link add and link remove counted
// as set-up commands, whose open ignores the store link once .lore/ exists.

import (
	"path/filepath"
	"regexp"
	"testing"
)

// jCommitLinkID finds the commit link id a `lore link add` printed.
var jCommitLinkID = regexp.MustCompile(`cml_[0-9a-f]+`)

func TestJourneyLinkedRepoCommitLinkNoInit(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	mira := w.Persona("Mira Castell", "mira@agency.example").Laptop()
	store := w.Remote("github.com/agency-co/lore-store")
	app := jPlainRepo(t, mira, w.Remote("github.com/agency-co/shop"), filepath.Join(mira.Home, "work", "shop"))

	w.Step("d1089/link-add-in-a-repo-linked-by-its-remote-with-no-init", func() {
		mira.LoreIn(app, "store", "init", "--name", "agencystore", "--url", store.SSHURL(), "--yes").OK(t)
		mira.LoreIn(app, "org", "create", "--org", lgOrg, "--store", store.SSHURL(), "--own", lgOwn,
			"--key", "human:mira@agency.example", "--name", "Mira", "--yes").OK(t)
		mira.LoreIn(app, "org", "link", "--org", lgOrg, "--project", "shop", "--own", "--default", "--yes").OK(t)

		task := mira.LoreIn(app, "task", "add", "--title", "Fix the checkout page", "--commitment", "accepted", "--body", "demo").OK(t)
		tid := jTaskID.FindString(task.Out())
		if tid == "" {
			t.Fatalf("no task id in:\n%s", task.Out())
		}
		add := mira.LoreIn(app, "link", "add", "--entity", tid, "--commit", "HEAD").OK(t).Never(t, "E_NOT_FOUND", "no lore project", ".lore/data/commit_links")
		id := jCommitLinkID.FindString(add.Out())
		if id == "" {
			t.Fatalf("no commit link id in:\n%s", add.Out())
		}
		mira.LoreIn(app, "commit", "show", "--id", "HEAD").OK(t).Says(t, tid)
		mira.LoreIn(app, "sync", "run").OK(t)
		if got := store.FilesMatching("main", id); len(got) == 0 {
			t.Fatalf("the store remote has no file of commit link %s after lore sync", id)
		}
		mira.LoreIn(app, "link", "remove", "--id", id, "--yes").OK(t).Says(t, "removed").Never(t, "E_NOT_FOUND")
	})
}
