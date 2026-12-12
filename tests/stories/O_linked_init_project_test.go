//go:build stories && !windows

package stories

// O_linked_init_project_test.go — devco:D-1091 (bug hunt H-354) on the
// owner-shaped machine (story O): an own repo linked to a store folder as
// its default ran `lore init` after the link, so its .lore/data holds a
// project row of its own (the link's id). Its writes go to the linked
// folder, where they take the folder's project once the folder has its
// project row, but "this project" in the repo was its own row: `lore tag
// attach` answered "tag not found in project" for the tag `lore tag add`
// had just written, and every list of this project missed the repo's new
// rows. The folder is the project now. Same area: in a repo whose .lore/
// holds only the stores.yaml `lore store init` wrote, linked with no lore
// init, a plain `lore doctor` committed the folder's project row (its
// context rows looked the project up as a write); doctor without --fix
// writes nothing.

import (
	"strings"
	"testing"
)

func TestStoryOLinkedInitRepoOneProject(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	scratch := s.Remote("github.com/" + oOwner + "/scratch-store")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	app := s.Seed(s.Remote("github.com/"+oOwner+"/linkinit-app"), func(dir string) { PlainRepo(t, dir) })
	quiet := s.Seed(s.Remote("github.com/"+oOwner+"/quiet-app"), func(dir string) { PlainRepo(t, dir) })

	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	ac := ada.CloneTo(app, ada.OrgDir("linkinit-app"))
	qc := ada.CloneTo(quiet, ada.OrgDir("quiet-app"))
	clone := oStoreClone(ada, oOwner, "lore-team")
	const folder, quietFolder = "linkinit_app", "quiet_app"
	place := oOrg + "/" + folder
	commits := func() string {
		return strings.TrimSpace(s.TryGit(clone, "rev-list", "--count", "--all").Stdout)
	}

	s.Step("D-1091/plain-doctor-in-a-linked-store-init-repo-writes-nothing", func() {
		ada.Lore(qc.Dir, "store", "init", "--name", "scratch", "--url", scratch.SSHURL(), "--yes").OK(t)
		ada.Lore(qc.Dir, "org", "config", "set", "--org", oOrg, "--key", "own", "--add", "github.com/"+oOwner+"/*", "--yes").OK(t)
		ada.Lore(qc.Dir, "org", "link", "--org", oOrg, "--project", quietFolder, "--own", "--yes").OK(t)
		before := commits()
		ada.Lore(qc.Dir, "doctor")
		if after := commits(); after != before {
			t.Fatalf("[devco:D-1091] a plain lore doctor wrote the team store (%s commits before, %s after):\n%s", before, after, s.TryGit(clone, "log", "--oneline", "-3", "--all").Stdout)
		}
	})

	s.Step("D-1091/link-then-init-then-the-folder-gets-its-project", func() {
		ada.Lore(ac.Dir, "org", "link", "--org", oOrg, "--project", folder, "--own", "--yes").OK(t)
		ada.Lore(ac.Dir, "init", "--non-interactive", "--name=linkinit-app").OK(t)
		ada.Lore(pc.Dir, "decision", "add", "--title", "Folder for the app", "--body", "Notes about the app live here.", "--to", place).OK(t)
	})

	s.Step("D-1091/tag-add-then-attach-in-the-repo", func() {
		ada.Lore(ac.Dir, "tag", "add", "--name", "checkout").OK(t)
		id := aID(t, ada.Lore(ac.Dir, "task", "add", "--title", "Fix the checkout page", "--body", "b", "--commitment", "accepted", "--json").OK(t), "tsk")
		r := ada.Lore(ac.Dir, "tag", "attach", "--on-id", id, "--tag", "checkout")
		if r.Code != 0 {
			t.Fatalf("[devco:D-1091] tag attach of the tag tag add just wrote (exit %d):\n%s", r.Code, r.Out())
		}
		ada.Lore(ac.Dir, "tag", "list").Says(t, "checkout")
		ada.Lore(ac.Dir, "task", "show", id).Says(t, place)
	})

	s.Step("D-1091/the-folder-and-the-repo-name-one-project", func() {
		ada.Lore(ac.Dir, "decision", "list").Says(t, "Folder for the app")
		ada.Lore(pc.Dir, "tag", "list", "--store", place).Says(t, "checkout")
		before := commits()
		ada.Lore(ac.Dir, "doctor")
		if after := commits(); after != before {
			t.Fatalf("[devco:D-1091] a plain lore doctor in the linked repo wrote the team store (%s commits before, %s after)", before, after)
		}
	})
}
