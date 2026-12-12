//go:build stories && !windows

package stories

// O_sync_linked_ignored_test.go — devco:D-1081 (issue #271) on the
// owner-shaped machine (story O): the admin's code repo under the org's
// folder keeps its rows in the team store, so its .gitignore excludes
// /.lore/ on purpose. `lore sync` there refused with E_SYNC_DATA_IGNORED,
// listing .lore/data files that did not exist, and pushed nothing, not
// even the team store: a new task never reached a teammate. The commit
// hook already called the repo private and carried on. Now sync and the
// hook ask one rule over real files only, so the task reaches the store.
// devco:D-1083 (issue #271 reopened): the same with lore's own files left
// in the ignored .lore/data by rows that lived in the repo before the link.
// (Named past N: story O's second gate part, stories-oz, has the time.)

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// oTaskID finds the task id a `lore task add` printed.
var oTaskID = regexp.MustCompile(`tsk_[0-9a-f]+`)

func TestStoryOSyncLinkedRepoIgnoredLore(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })

	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})

	s.Step("D-1081/linked-repo-ignoring-lore-syncs", func() {
		// the issue's shape: the repo names the store in its own .lore/stores.yaml
		ada.LoreIn(pc, "store", "init", "--name", "teamstore", "--url", team.SSHURL(), "--yes").OK(t)
		ada.LoreIn(pc, "org", "config", "set", "--org", oOrg, "--key", "own", "--add", "github.com/"+oOwner+"/*", "--yes").OK(t)
		ada.LoreIn(pc, "org", "link", "--org", oOrg, "--project", "platform", "--own", "--default", "--yes").OK(t)
		ada.LoreIn(pc, "sync", "run").OK(t)
		_, serr := os.Stat(filepath.Join(pc.Dir, ".lore", "stores.yaml"))
		_, derr := os.Stat(filepath.Join(pc.Dir, ".lore", "data"))
		oCheck(t, "D-1081/shape", serr == nil && derr != nil, "want .lore/stores.yaml and no .lore/data in the linked repo (stores.yaml: %v, data: %v)", serr, derr)
		pc.WriteFile(".gitignore", "/.lore/\n")
		pc.CommitAll("keep lore files out of the repo")
		add := ada.LoreIn(pc, "task", "add", "--title", "Fix the login page", "--commitment", "accepted", "--body", "d1081").OK(t)
		id := oTaskID.FindString(add.Out())
		oCheck(t, "D-1081/task-made", id != "", "no task id in:\n%s", add.Out())
		r := ada.LoreIn(pc, "sync", "run")
		oCheck(t, "D-1081/sync-ok", r.Code == 0, "lore sync in a linked repo that ignores /.lore/ failed:\n%s", r.Out())
		r.Never(t, "E_SYNC_DATA_IGNORED", "sample.json")
		oCheck(t, "D-1081/task-in-team-store", len(team.FilesMatching("main", id)) > 0, "task %s is not in the team store after lore sync: a teammate never receives it", id)
	})

	s.Step("D-1083/linked-repo-leftover-data-syncs", func() {
		// issue #271 reopened: the repo kept rows before the link, so its
		// ignored .lore/data still holds lore's own files after every row
		// moved (the owner's shape: _meta.json, 5 actors, 92 entity_tags
		// links of moved rows, a project, a tag)
		data := filepath.Join(pc.Dir, ".lore", "data")
		file := func(rel, body string) {
			p := filepath.Join(data, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		oid := func(p string, n int) string { return fmt.Sprintf("%s_019a0000000070008000%012x", p, n) }
		file("_meta.json", "{}\n")
		for i := range 92 {
			file("entity_tags/"+oid("etg", i+1)+".json", `{"_table": "entity_tags", "_v": 2, "entity_id": "`+oid("tsk", 1)+`", "entity_table": "tasks", "tag_id": "`+oid("tag", 1)+`"}`+"\n")
		}
		for i := range 5 {
			file("actors/"+oid("act", i+1)+".json", "{}\n")
		}
		file("projects/"+oid("prj", 1)+".json", "{}\n")
		file("tags/"+oid("tag", 1)+".json", "{}\n")
		add := ada.LoreIn(pc, "task", "add", "--title", "Rotate the session keys", "--commitment", "accepted", "--body", "d1083").OK(t)
		id := oTaskID.FindString(add.Out())
		oCheck(t, "D-1083/task-made", id != "", "no task id in:\n%s", add.Out())
		r := ada.LoreIn(pc, "sync", "run")
		oCheck(t, "D-1083/sync-ok", r.Code == 0, "lore sync in a linked repo whose ignored .lore/data holds lore's leftovers failed:\n%s", r.Out())
		r.Never(t, "E_SYNC_DATA_IGNORED")
		oCheck(t, "D-1083/task-in-team-store", len(team.FilesMatching("main", id)) > 0, "task %s is not in the team store after lore sync", id)
	})
}
