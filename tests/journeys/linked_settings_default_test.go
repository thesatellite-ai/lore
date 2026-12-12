//go:build journeys && !windows

package journeys

// linked_settings_default_test.go — devco:D-1085: in an own repo linked to
// a store folder as its default (its .gitignore keeps /.lore/ out), every
// add with no --to writes the linked folder. `lore tag add` (and task
// view add, task template add) wrote the code repo instead, while the
// memory and task they serve went to the folder; a repo that keeps no lore
// data of its own refused it E_STORE_READ_ONLY. Now they follow the link
// like every other add, and the tag reaches the store remote on sync.

import (
	"path/filepath"
	"regexp"
	"testing"
)

// jTagID finds the tag id a `lore tag add` printed.
var jTagID = regexp.MustCompile(`tag_[0-9a-f]+`)

func TestJourneyLinkedRepoSettingsRowsFollowTheLink(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	mira := w.Persona("Mira Castell", "mira@agency.example").Laptop()
	store := w.Remote("github.com/agency-co/lore-store")
	app := jPlainRepo(t, mira, w.Remote("github.com/agency-co/shop"), filepath.Join(mira.Home, "work", "shop"))

	w.Step("d1085/tag-add-with-no-to-writes-the-linked-folder", func() {
		mira.LoreIn(app, "store", "init", "--name", "agencystore", "--url", store.SSHURL(), "--yes").OK(t)
		mira.LoreIn(app, "org", "create", "--org", lgOrg, "--store", store.SSHURL(), "--own", lgOwn,
			"--key", "human:mira@agency.example", "--name", "Mira", "--yes").OK(t)
		mira.LoreIn(app, "org", "link", "--org", lgOrg, "--project", "shop", "--own", "--default", "--yes").OK(t)
		app.WriteFile(".gitignore", "/.lore/\n")
		app.CommitAll("keep lore files out of the repo")

		add := mira.LoreIn(app, "tag", "add", "--name", "checkout").OK(t).Never(t, "E_STORE_READ_ONLY", ".lore/data/tags")
		id := jTagID.FindString(add.Out())
		if id == "" {
			t.Fatalf("no tag id in:\n%s", add.Out())
		}
		task := mira.LoreIn(app, "task", "add", "--title", "Fix the checkout page", "--commitment", "accepted", "--body", "demo").OK(t)
		tid := jTaskID.FindString(task.Out())
		mira.LoreIn(app, "tag", "attach", "--on-id", tid, "--tag", "checkout").OK(t)
		mira.LoreIn(app, "task", "view", "add", "--name", "open_work", "--where", "status=todo").OK(t).Never(t, ".lore/data/task_views")
		mira.LoreIn(app, "task", "template", "add", "--name", "bugfix", "--from", tid).OK(t).Never(t, ".lore/data/task_templates")
		mira.LoreIn(app, "sync", "run").OK(t)
		if got := store.FilesMatching("main", id); len(got) == 0 {
			t.Fatalf("the store remote has no file of tag %s after lore sync: it stayed in the code repo, away from the task it tags", id)
		}
	})
}
