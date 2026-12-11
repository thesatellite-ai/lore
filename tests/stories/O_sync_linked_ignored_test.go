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
// (Named past N: story O's second gate part, stories-oz, has the time.)

import (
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
}
