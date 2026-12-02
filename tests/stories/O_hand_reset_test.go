//go:build stories && !windows

package stories

// O_hand_reset_test.go — devco D-1059 (bug hunt H-322) on the owner-shaped
// machine (story O). A teammate's clone of the team store is behind the
// remote, where the admin added notes. The teammate fetches by hand and
// runs a plain (mixed) `git reset` onto the remote's commit: HEAD moves,
// the working tree keeps the old files, so every note the admin added is
// missing from it. The old pick-up took each missing file for a hand
// delete, moved the admin's notes to the trash and pushed the deletes.
// Now the files the reset left behind are put back and nothing is
// deleted; a teammate's row file removed by hand is held with the way
// back; one's own row removed by hand still goes to the trash.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoryOHandReset(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	web := s.Seed(s.Remote("github.com/"+oOwner+"/web"), func(dir string) { PlainRepo(t, dir) })
	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	ada.LoreIn(pc, "member", "add", "--email", oMemOrg.Email, "--name", oMemOrg.Name, "--role", "admin", "--yes").OK(t)
	ada.LoreIn(pc, "sync").OK(t)
	mo := s.OwnerShaped(OwnerShape{Personal: oMemPersonal, Org: oMemOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	mwc := mo.CloneTo(web, mo.OrgDir("web"))
	oJoinSteps(t, mo, mwc.Dir, oOrg, oMemOrg)
	oJoin(t, mo, mwc.Dir, oOrg, "git@"+oAlias+":"+oOwner+"/lore-team.git").OK(t)
	mo.Lore(mwc.Dir, "org", "link", "--org", oOrg, "--project", "web", "--yes").OK(t)
	mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget note: the first one").OK(t)
	mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)
	moStore := filepath.Join(mo.Home, ".lore", "stores", oOwner, "lore-team") // mo's clone of the team store
	tip := func() string { return oMrGit(t, team.Dir, "rev-parse", "main") }
	onRemote := func() string { return oMrGit(t, team.Dir, "ls-tree", "-r", "--name-only", "main") }
	var theirs []string // the admin's note files, relative to the store's top

	s.Step("D-1059/a-mixed-reset-onto-the-remote-deletes-nothing", func() {
		before := tip()
		for _, n := range []string{"one", "two", "three", "four"} {
			ada.Lore(pc.Dir, "memory", "add", "--body", "sprocket note "+n, "--to", oOrg+"/org").OK(t)
		}
		ada.LoreIn(pc, "sync").OK(t)
		for _, f := range strings.Fields(oMrGit(t, team.Dir, "diff", "--name-only", "--diff-filter=A", before, tip())) {
			if strings.Contains(f, "memories/") {
				theirs = append(theirs, f)
			}
		}
		if len(theirs) != 4 {
			t.Fatalf("[O D-1059] fixture: the admin's push added %v, want four notes", theirs)
		}
		from := tip()
		// by hand, instead of lore sync: fetch, then a plain git reset
		s.Git(moStore, "fetch", "-q", team.Dir, "main")
		s.Git(moStore, "reset", "-q", from)
		if st := s.Git(moStore, "status", "--short"); !strings.Contains(st, " D "+theirs[0]) && !strings.Contains(st, "D "+theirs[0]) {
			t.Fatalf("[O D-1059] fixture: after the reset the admin's note is not missing from the working tree:\n%s", st)
		}
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t).
			Says(t, "HEAD was moved by hand (git reset from ", "restored "+theirs[0], "no row deleted or edited from them").
			Never(t, "moved to the trash", "hand changes held", "deleted memories")
		for _, f := range theirs {
			if !strings.Contains(onRemote(), f) {
				t.Fatalf("[O D-1059] the admin's note %s is gone from the remote after the teammate's sync", f)
			}
			if _, err := os.Stat(filepath.Join(moStore, filepath.FromSlash(f))); err != nil {
				t.Fatalf("[O D-1059] the admin's note is not back in the teammate's clone: %v", err)
			}
		}
		if st := s.Git(moStore, "status", "--short"); st != "" {
			t.Fatalf("[O D-1059] the teammate's clone is not clean after the sync:\n%s", st)
		}
		mo.Lore(mwc.Dir, "trash", "list").OK(t).Never(t, "sprocket note")
		ada.LoreIn(pc, "sync").OK(t)
		ada.Lore(pc.Dir, "memory", "list", "--store", oOrg+"/org").OK(t).Says(t, "sprocket note one", "sprocket note four")
	})

	s.Step("D-1059/a-teammates-row-file-deleted-by-hand-is-refused", func() {
		from := tip()
		if err := os.Remove(filepath.Join(moStore, filepath.FromSlash(theirs[0]))); err != nil {
			t.Fatal(err)
		}
		id := strings.TrimSuffix(filepath.Base(theirs[0]), ".json")
		// devco:D-1067: a held hand change exits E_REFUSED like every hold
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).Fails(t, 23, "E_REFUSED", "held 1 row file changed by hand").
			Says(t, "hand changes held: 1 row file was changed by hand", "(0 edited, 1 deleted; written by someone else)", "no row was edited, deleted, moved to the trash or pushed", "deleted memories "+id, "lore sync --accept-hand", "lore sync --drop-hand").
			Never(t, "moved to the trash;")
		if tip() != from || !strings.Contains(onRemote(), theirs[0]) {
			t.Fatal("[O D-1059] a hand delete of the admin's note reached the remote")
		}
		// the printed way back (devco:D-1062: lore's own drop)
		mo.Lore(mwc.Dir, "sync", "--drop-hand").OK(t).Says(t, "dropped 1 change made by hand")
		mo.Lore(mwc.Dir, "memory", "list").OK(t).Never(t, "hand changes held")
	})

	s.Step("D-1059/own-row-file-deleted-by-hand-goes-to-the-trash", func() {
		id := idIn(t, blMemID, mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget note: written to be deleted by hand").OK(t))
		files, err := filepath.Glob(filepath.Join(moStore, "*", "memories", id+".json"))
		if err != nil || len(files) != 1 {
			t.Fatalf("[O D-1059] the teammate's own note file: %v %v", files, err)
		}
		if err := os.Remove(files[0]); err != nil {
			t.Fatal(err)
		}
		mo.Lore(mwc.Dir, "memory", "list").OK(t).Says(t, "deleted memories "+id+" (moved to the trash; lore trash restore --id "+id+" brings it back)")
		mo.Lore(mwc.Dir, "trash", "restore", "--id", id).OK(t)
		mo.Lore(mwc.Dir, "memory", "list").OK(t).Says(t, "written to be deleted by hand")
	})
}
