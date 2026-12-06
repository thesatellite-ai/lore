//go:build stories && !windows

package stories

// O_ask_client_folder_test.go — devco:D-1076 (bug hunt H-339, issue #263)
// on the owner-shaped machine (story O): in a client repo linked to a store
// folder, `lore search` found a decision of that folder and plain `lore
// ask` answered "(no answer)" under "searched: repo, <org>, <org>/org":
// ask read through the `lore sql` lens, which leaves a client repo's
// internal stores (its linked folder among them) out unless --internal.
// ask now reads what search reads, and the searched: line names the
// linked folder as <org>/<folder>.

import "testing"

func TestStoryOClientRepoAskReadsLinkedFolder(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	widgets := s.Seed(s.Remote("github.com/acme-client/widgets"), func(dir string) { PlainRepo(t, dir) })
	const (
		folder = "client_widgets"
		title  = "Use pgbouncer in transaction mode for the widgets database"
	)

	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	wc := ada.CloneTo(widgets, ada.OrgDir("widgets"))
	ada.Lore(pc.Dir, "store", "folder", "add", oOrg, folder).OK(t)
	ada.Lore(wc.Dir, "org", "link", "--org", oOrg, "--project", folder, "--yes").OK(t)
	ada.Lore(wc.Dir, "decision", "add", "--title", title, "--body", "All app connections go through pgbouncer; the pool keeps no session state.").OK(t)

	s.Step("D-1076/ask-answers-from-the-linked-folder-as-search-does", func() {
		ada.Lore(wc.Dir, "whoami").Says(t, "client repo", oOrg+"/"+folder+" (this repo's link)")
		ada.Lore(wc.Dir, "search", "--query", "pgbouncer").Says(t, title, "["+oOrg+"/"+folder+"]")
		ada.Lore(wc.Dir, "ask", "--query", "pgbouncer").Says(t, title, oOrg+"/"+folder+":")
	})

	s.Step("D-1076/an-empty-ask-names-the-linked-folder-it-searched", func() {
		// the bare org name was the label of the linked folder's attach
		named, bare := " "+oOrg+"/"+folder+", "+oOrg+"/org (", " "+oOrg+", "
		ada.Lore(wc.Dir, "ask", "--query", "zzqqnothinghere").Says(t, "(no answer)", "searched: repo,", named).Never(t, bare)
		ada.Lore(wc.Dir, "search", "--query", "zzqqnothinghere").Says(t, "searched: repo,", named).Never(t, bare)
	})
}
