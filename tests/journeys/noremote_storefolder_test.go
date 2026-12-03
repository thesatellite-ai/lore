//go:build journeys && !windows

package journeys

// noremote_storefolder_test.go — a folder that must never have a remote
// (an operations folder) reads an org store folder (devco D-1069, issue
// #256). After `git init` there, `lore render` refused and hinted `lore org
// link --org <org> --project <folder>`, which is refused in a repo with no
// hosted remote, whose own hint named only `git remote add`. Both hints now
// name the steps that run there, and the printed --store read works.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestJourneyNoRemoteFolderReadsStoreFolder(t *testing.T) {
	t.Parallel()
	tt := newTLTeam(t)
	w := tt.w
	lee := tt.person(tlLee)
	ops := filepath.Join(lee.Home, "ops")

	w.Step("day1/an-org-store-folder-and-a-local-only-ops-folder", func() {
		tlStartTeam(t, lee, tt.repo[tlLee.Email].Dir, tlLeadSetup, tlOrg, tt.store.SSHURL(), tlLee, []string{tlFolders})
		tt.lore(tlLee, "store", "folder", "add", "--store", tlOrg, "--folder", "infra").OK(t)
		tt.lore(tlLee, "rule", "add", "--to", tlOrg+"/infra", "--body", "Run backups every night", "--yes").OK(t)
		if err := os.MkdirAll(ops, 0o755); err != nil {
			t.Fatal(err)
		}
		if r := w.TryGit(ops, "init", "-q"); r.Code != 0 {
			t.Fatalf("git init: %s", r)
		}
	})

	w.Step("day1/render-and-link-name-steps-that-run-with-no-remote", func() {
		lee.Lore(ops, "render", "--yes").Refused(t, "has no hosted remote", "--store <org>/<folder>", "lore store folder list --store <org>").
			Never(t, "lore org link --org <org> --project <folder>")
		lee.Lore(ops, "org", "link", "--org", tlOrg, "--project", "infra", "--yes").Refused(t, "has no hosted remote",
			"--store "+tlOrg+"/<folder>", "lore store folder list --store "+tlOrg)
		// the printed next steps run where they were printed
		lee.Lore(ops, "store", "folder", "list", "--store", tlOrg).OK(t).Says(t, "infra")
		lee.Lore(ops, "rule", "list", "--store", tlOrg+"/infra").OK(t).Says(t, "Run backups every night")
	})
}
