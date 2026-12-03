//go:build stories && !windows

package stories

// O_orgroot_target_test.go — devco:D-1068 (bug hunt H-331, issue #255) on
// the owner-shaped machine (story O): from a plain folder (no git) the
// setup's folders cover, `lore memory add --to <org store>` with no folder
// was accepted with a ✓ and wrote the note into the store's _store/, which
// search, lists, row show --id and row move --id there never read. The
// write is now refused naming the folders those reads cover; the same
// note with --to <store>/<folder> is found by search.

import (
	"os"
	"testing"
)

func TestStoryOOrgRootTarget(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })

	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	plainDir := ada.OrgDir("notes-d1068") // a plain folder (no git) under the setup's folders
	if err := os.MkdirAll(plainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ada.Lore(plainDir, "store", "folder", "add", "--store", oOrg, "--folder", "ops").OK(t)

	const body = "widget server demo-app runs on host alpha"
	s.Step("D-1068/bare-store-target-refused", func() {
		ada.Lore(plainDir, "memory", "add", "--kind", "core", "--to", oOrg, "--body", body).
			Refused(t, "E_INVALID_INPUT", "nothing written", "--to "+oOrg+"/ops", "lore store folder list --store "+oOrg)
		ada.Lore(plainDir, "search", "widget").Says(t, "no matches")
	})

	s.Step("D-1068/folder-target-is-found", func() {
		ada.Lore(plainDir, "memory", "add", "--kind", "core", "--to", oOrg+"/ops", "--body", body).OK(t)
		ada.Lore(plainDir, "search", "widget").Says(t, body)
		ada.Lore(plainDir, "store", "folder", "list", "--store", oOrg).Says(t, "ops")
	})
}
