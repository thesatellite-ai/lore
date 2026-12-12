//go:build journeys && !windows

package journeys

// linked_leftover_sync_test.go — issue #271 reopened (devco:D-1083): a
// repo kept its rows in .lore/data first, then was linked to a store
// folder as its default and moved every row there with `lore row move
// --from repo`. lore's own files stayed in .lore/data (_meta.json, actors,
// a project, a tag, and in a longer-lived repo many 0.1.17 entity_tags
// links of the moved rows). Once .gitignore excluded /.lore/, `lore sync`
// on v0.1.90 refused E_SYNC_DATA_IGNORED naming those files, and the moved
// task never reached the store remote. Now nothing in the ignored .lore/
// of a linked repo blocks sync, the commit hook or doctor; the move says
// the repo keeps no rows of its own; and a repo that only ran `lore init`
// before it was linked syncs the same way.

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// jLeftoverID is a made-up row id of prefix p (lore's id shape).
func jLeftoverID(p string, n int) string {
	return fmt.Sprintf("%s_019a0000000070008000%012x", p, n)
}

func TestJourneyLinkedRepoLeftoverDataSyncs(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	mira := w.Persona("Mira Castell", "mira@agency.example").Laptop()
	store := w.Remote("github.com/agency-co/lore-store")
	app := jPlainRepo(t, mira, w.Remote("github.com/agency-co/webapp"), filepath.Join(mira.Home, "work", "webapp"))

	w.Step("d1083/rows-moved-to-store-then-lore-ignored-syncs", func() {
		mira.LoreIn(app, "init").OK(t)
		add := mira.LoreIn(app, "task", "add", "--title", "Fix the login page", "--commitment", "accepted", "--to", "repo", "--body", "demo").OK(t)
		id := jTaskID.FindString(add.Out())
		if id == "" {
			t.Fatalf("no task id in:\n%s", add.Out())
		}
		mira.LoreIn(app, "tag", "add", "--name", "ui", "--to", "repo").OK(t)
		mira.LoreIn(app, "tag", "attach", "--on-id", id, "--tag", "ui").OK(t)
		app.CommitAll("lore rows in the repo")

		mira.LoreIn(app, "store", "init", "--name", lgOrg, "--url", store.SSHURL(), "--yes").OK(t)
		mira.LoreIn(app, "org", "create", "--org", lgOrg, "--store", store.SSHURL(), "--own", lgOwn,
			"--key", "human:mira@agency.example", "--name", "Mira", "--yes").OK(t)
		mira.LoreIn(app, "org", "link", "--org", lgOrg, "--project", "webapp", "--own", "--default", "--yes").OK(t)
		mira.LoreIn(app, "row", "move", "--from", "repo", "--to", lgOrg+"/webapp", "--yes").OK(t).
			Says(t, "this repo keeps no rows of its own now: they live in "+lgOrg+"/webapp")

		// the owner's shape: what older moves left in .lore/data (5 actors,
		// 92 entity_tags links of moved rows, a project, a tag, _meta.json)
		data := filepath.Join(app.Dir, ".lore", "data")
		for i := range 92 {
			link := jLeftoverID("etg", i+1)
			jWrite(t, filepath.Join(data, "entity_tags", link+".json"), `{"_table": "entity_tags", "_v": 2, "entity_id": "`+id+`", "entity_table": "tasks", "id": "`+link+`", "tag_id": "`+jLeftoverID("tag", 1)+`"}`+"\n")
		}
		for i := range 5 {
			jWrite(t, filepath.Join(data, "actors", jLeftoverID("act", i+1)+".json"), "{}\n")
		}
		jWrite(t, filepath.Join(data, "projects", jLeftoverID("prj", 1)+".json"), "{}\n")
		jWrite(t, filepath.Join(data, "tags", jLeftoverID("tag", 1)+".json"), "{}\n")
		if n := jCountJSON(t, data); n < 100 {
			t.Fatalf(".lore/data holds %d files, want the owner's 100+", n)
		}

		app.Git("rm", "-r", "-q", "--cached", ".lore")
		app.WriteFile(".gitignore", "/.lore/\n")
		app.CommitAll("lore rows live in the store") // the commit hook lets it through
		mira.LoreIn(app, "sync", "run").OK(t).Never(t, "E_SYNC_DATA_IGNORED")
		if got := store.FilesMatching("main", id); len(got) == 0 {
			t.Fatalf("the store remote has no file of task %s after lore sync: a teammate would never receive it", id)
		}
		mira.LoreIn(app, "doctor").Never(t, "git ignores lore files under .lore/data", ".lore/data is gitignored")
	})

	w.Step("d1083/init-then-link-then-lore-ignored-syncs", func() {
		api := jPlainRepo(t, mira, w.Remote("github.com/agency-co/api"), filepath.Join(mira.Home, "work", "api"))
		mira.LoreIn(api, "init").OK(t)
		api.CommitAll("lore init")
		mira.LoreIn(api, "org", "link", "--org", lgOrg, "--project", "api", "--own", "--default", "--yes").OK(t)
		api.Git("rm", "-r", "-q", "--cached", ".lore")
		api.WriteFile(".gitignore", "/.lore/\n")
		api.CommitAll("lore rows live in the store")
		add := mira.LoreIn(api, "task", "add", "--title", "Rate-limit the login API", "--commitment", "accepted", "--body", "demo").OK(t)
		id := jTaskID.FindString(add.Out())
		if id == "" {
			t.Fatalf("no task id in:\n%s", add.Out())
		}
		mira.LoreIn(api, "sync", "run").OK(t).Never(t, "E_SYNC_DATA_IGNORED")
		if got := store.FilesMatching("main", id); len(got) == 0 {
			t.Fatalf("the store remote has no file of task %s after lore sync", id)
		}
	})
}

// jCountJSON counts the .json files under dir.
func jCountJSON(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(p) == ".json" {
			n++
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return n
}
