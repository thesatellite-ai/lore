//go:build journeys && !windows

package journeys

// linked_ignored_sync_test.go — issue #271 (devco:D-1081): an own repo
// linked to a store folder as its default keeps every row in the store, so
// its .gitignore excludes /.lore/ on purpose. `lore sync` there refused
// with E_SYNC_DATA_IGNORED, listing .lore/data files that did not exist
// (the repo's .lore/ held only stores.yaml), and pushed not even the store:
// a new task never reached the store remote. The commit hook already
// called the repo private and carried on. Now sync and the hook ask one
// rule over real files: the linked repo syncs, the task reaches the store
// remote; a repo whose own rows sit in an ignored .lore/data is still
// refused, naming only its real files.

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// jTaskID finds the task id a `lore task add` printed.
var jTaskID = regexp.MustCompile(`tsk_[0-9a-f]+`)

func TestJourneyLinkedRepoIgnoredLoreSyncs(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	mira := w.Persona("Mira Castell", "mira@agency.example").Laptop()
	store := w.Remote("github.com/agency-co/lore-store")
	app := jPlainRepo(t, mira, w.Remote("github.com/agency-co/webapp"), filepath.Join(mira.Home, "work", "webapp"))

	w.Step("d1081/linked-repo-ignoring-lore-syncs-the-store", func() {
		mira.LoreIn(app, "store", "init", "--name", "agencystore", "--url", store.SSHURL(), "--yes").OK(t)
		mira.LoreIn(app, "org", "create", "--org", lgOrg, "--store", store.SSHURL(), "--own", lgOwn,
			"--key", "human:mira@agency.example", "--name", "Mira", "--yes").OK(t)
		mira.LoreIn(app, "org", "link", "--org", lgOrg, "--project", "webapp", "--own", "--default", "--yes").OK(t)
		mira.LoreIn(app, "sync", "run").OK(t)
		app.WriteFile(".gitignore", "/.lore/\n")
		app.CommitAll("keep lore files out of the repo")
		add := mira.LoreIn(app, "task", "add", "--title", "Fix the login page", "--commitment", "accepted", "--body", "demo").OK(t)
		id := jTaskID.FindString(add.Out())
		if id == "" {
			t.Fatalf("no task id in:\n%s", add.Out())
		}
		mira.LoreIn(app, "sync", "run").OK(t).Never(t, "E_SYNC_DATA_IGNORED", "sample.json")
		if got := store.FilesMatching("main", id); len(got) == 0 {
			t.Fatalf("the store remote has no file of task %s after lore sync: a teammate would never receive it", id)
		}
	})

	w.Step("d1081/own-rows-in-ignored-lore-still-refused-naming-real-files", func() {
		own := jPlainRepo(t, mira, w.Remote("github.com/acme-solo/notes"), filepath.Join(mira.Home, "work", "notes"))
		mira.LoreIn(own, "init").OK(t)
		own.WriteFile(".gitignore", "/.lore/\n")
		own.CommitAll("ignore lore")
		res := mira.LoreIn(own, "sync", "run").Fails(t, 23, "E_SYNC_DATA_IGNORED", ".lore/data/_meta.json (ignored by .gitignore:1:/.lore/)")
		if out := res.Out(); strings.Contains(out, "sample.json") || strings.Contains(out, "_purged.json") {
			t.Fatalf("the refusal names files that do not exist:\n%s", out)
		}
	})
}
