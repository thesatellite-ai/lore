//go:build stories && !windows

package stories

// O_hand_checkout_test.go — devco D-1062 (bug hunt H-325, owner decision
// 13b) on the owner-shaped machine (story O). The admin corrects four org
// notes and pushes; a teammate, in their clone of the team store, runs
// `git checkout <an older commit> -- .` by hand: the old texts are written
// over the row files. It is no reset (the reflog shows nothing), so the
// pick-up took each file for a hand edit, committed "hand edit: 4 rows" as
// the teammate and pushed it: the admin's corrections were gone for
// everyone. Now more than 3 rows changed by hand at once, or one someone
// else wrote, are held and listed; `lore sync --drop-hand` puts the files
// back, `lore sync --accept-hand` adopts them, and a small edit of one's
// own note is still picked up.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoryOHandCheckoutOld(t *testing.T) {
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
	ownID := idIn(t, blMemID, mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget note: the first one").OK(t))
	mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)
	moStore := filepath.Join(mo.Home, ".lore", "stores", oOwner, "lore-team") // mo's clone of the team store
	tip := func() string { return oMrGit(t, team.Dir, "rev-parse", "main") }
	clean := func(when string) {
		t.Helper()
		if st := s.Git(moStore, "status", "--short"); strings.TrimSpace(st) != "" {
			t.Fatalf("[O D-1062] the teammate's clone is not clean %s:\n%s", when, st)
		}
	}
	// the admin writes four org notes, the teammate syncs (the old commit),
	// the admin corrects all four and both sync
	var ids []string
	for _, n := range []string{"one", "two", "three", "four"} {
		ids = append(ids, idIn(t, blMemID, ada.Lore(pc.Dir, "memory", "add", "--body", "sprocket note "+n, "--to", oOrg+"/org").OK(t)))
	}
	ada.LoreIn(pc, "sync").OK(t)
	mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)
	old := strings.TrimSpace(s.Git(moStore, "rev-parse", "HEAD"))
	for _, id := range ids {
		ada.Lore(pc.Dir, "memory", "edit", "--id", id, "--body", "sprocket note, checked and corrected").OK(t)
	}
	ada.LoreIn(pc, "sync").OK(t)
	mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)
	clean("before the hand checkout")
	// checkoutOld is the hand command: old contents over the row files
	checkoutOld := func() {
		t.Helper()
		s.Git(moStore, "checkout", "-q", old, "--", ".")
		// (after the teammate's own hand edit their note goes back too)
		if st := s.Git(moStore, "status", "--short"); strings.Count(st, "org/memories/") != len(ids) {
			t.Fatalf("[O D-1062] fixture: the checkout of the old commit changed:\n%s", st)
		}
	}

	s.Step("D-1062/old-contents-over-teammates-rows-are-held-not-pushed", func() {
		from := tip()
		checkoutOld()
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t).
			Says(t, "hand changes held: 4 row files were changed by hand", "(4 edited, 0 deleted; more than 3 at once, 4 of them written by someone else)", "no row was edited, deleted, moved to the trash or pushed", "edited memories "+ids[0]+" (body)", "lore sync --accept-hand", "lore sync --drop-hand").
			Never(t, "picked up", "pushed store")
		if tip() != from {
			t.Fatal("[O D-1062] the held hand changes reached the remote")
		}
		// every held file, for a script
		if out := mo.Lore(mwc.Dir, "sync", "--json").OK(t).Stdout; strings.Count(out, `"hand_held"`) != 1 || strings.Count(out, `"change": "edited"`)+strings.Count(out, `"change":"edited"`) != len(ids) {
			t.Fatalf("[O D-1062] lore sync --json does not carry the four held files:\n%s", out)
		}
		ada.LoreIn(pc, "sync").OK(t)
		ada.Lore(pc.Dir, "memory", "list", "--store", oOrg+"/org").OK(t).Says(t, "checked and corrected").Never(t, "sprocket note one")
	})

	s.Step("D-1062/the-printed-drop-puts-the-files-back", func() {
		from := tip()
		mo.Lore(mwc.Dir, "sync", "--drop-hand").OK(t).Says(t, "dropped 4 changes made by hand").Never(t, "picked up", "hand changes held")
		clean("after lore sync --drop-hand")
		if tip() != from {
			t.Fatal("[O D-1062] the drop pushed something")
		}
		mo.Lore(mwc.Dir, "memory", "list", "--store", oOrg+"/org").OK(t).Says(t, "checked and corrected").Never(t, "hand changes held")
	})

	s.Step("D-1062/a-small-edit-of-ones-own-note-is-still-picked-up", func() {
		files, err := filepath.Glob(filepath.Join(moStore, "*", "memories", ownID+".json"))
		if err != nil || len(files) != 1 {
			t.Fatalf("[O D-1062] the teammate's own note file: %v %v", files, err)
		}
		raw, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(files[0], []byte(strings.Replace(string(raw), "the first one", "the first one, edited by hand", 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		mo.Lore(mwc.Dir, "memory", "list").OK(t).Says(t, "picked up 1 row edited by hand", "edited by hand").Never(t, "hand changes held")
	})

	s.Step("D-1062/the-printed-accept-adopts-them-through-lores-rules", func() {
		from := tip()
		checkoutOld()
		mo.Lore(mwc.Dir, "sync", "--accept-hand").OK(t).Says(t, "picked up 4 rows edited by hand").Never(t, "hand changes held")
		clean("after lore sync --accept-hand")
		if tip() == from {
			t.Fatal("[O D-1062] the accepted hand changes were not pushed")
		}
		mo.Lore(mwc.Dir, "sync", "--accept-hand", "--drop-hand").Refused(t, "E_INVALID_INPUT", "--accept-hand and --drop-hand were both given")
	})
}
