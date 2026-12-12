//go:build stories && !windows

package stories

// O_team_store_admin_test.go — an org admin reads every store of the org
// whatever its audience (devco D-1087, owner decision 2026-12-12). A store
// kept to roster team @secret (`audience: team:@secret`) is read by the
// team's members AND by every admin of the org, on the team or not; the
// audience still limits members. When lore stops reading the store for
// someone (taken off the team, demoted from admin) it says so once in a
// clear line at `lore sync`, and `lore doctor` names it until the person
// acts, each with the fix: ask an admin of the org (named) to put them on
// the team, or forget the clone. Every name, email and url is made up.

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/journeys"
)

func TestStoryOTeamStoreAdmin(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	secret := s.Remote("github.com/" + oOwner + "/lore-secret")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	web := s.Seed(s.Remote("github.com/"+oOwner+"/web"), func(dir string) { PlainRepo(t, dir) })

	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	ada.LoreIn(pc, "store", "folder", "add", "team", oFolder).OK(t)
	ada.LoreIn(pc, "team", "add", "--handle", "@secret", "--members", oAdminOrg.Email, "--yes").OK(t)
	ada.LoreIn(pc, "sync").OK(t)
	ada.LoreIn(pc, "org", "store", "add", "--org", oOrg, "--url", secret.SSHURL(), "--audience", "team:@secret", "--push", "--yes").OK(t)
	ada.LoreIn(pc, "store", "folder", "add", secret.SSHURL(), "secret").OK(t)
	ada.LoreIn(pc, "memory", "add", "--body", "SECRETNOTE the client deploys from the blue cluster", "--to", "lore-secret/secret", "--yes").OK(t)
	ada.LoreIn(pc, "sync").OK(t)

	s.Step("D-1087/admin-off-the-team-still-reads-it", func() {
		ada.LoreIn(pc, "team", "member", "remove", "--handle", "@secret", "--members", oAdminOrg.Email, "--yes").OK(t)
		sy := ada.LoreIn(pc, "sync")
		oCheck(t, "D-1087/admin-off-team-no-drop", sy.Code == 0 && !strings.Contains(sy.Out(), "no longer read"), "the admin's sync drops the team store after she left @secret:\n%s", sy)
		ada.LoreIn(pc, "sync").OK(t)
		r := ada.Lore(filepath.Dir(pc.Dir), "search", "blue cluster")
		oCheck(t, "D-1087/admin-off-team-reads", r.Code == 0 && strings.Contains(r.Out(), "SECRETNOTE"), "an admin not on @secret does not read the team store:\n%s", r)
		d := ada.LoreIn(pc, "doctor")
		oCheck(t, "D-1087/admin-off-team-doctor-quiet", !strings.Contains(d.Out(), "no longer read"), "doctor tells an admin a store is not read:\n%s", d)
	})

	mo := s.OwnerShaped(OwnerShape{Personal: oMemPersonal, Org: oMemOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	_, line := journeys.Invite(t, ada.Machine, pc.Dir, oMemOrg.Email)
	mwc := mo.CloneTo(web, mo.OrgDir("web"))
	oSetupFlow(t, mo, mwc.Dir, oMSetup, "member", oMemOrg, oAlias, map[string]any{"invite": line}, []string{"~/code/" + oOrg + "/**"})

	s.Step("D-1087/member-off-the-team-does-not-read-it", func() {
		mo.LoreIn(mwc, "sync").OK(t)
		r := mo.Lore(filepath.Dir(mwc.Dir), "search", "blue cluster")
		oCheck(t, "D-1087/member-off-team-no-read", !strings.Contains(r.Out(), "SECRETNOTE"), "a member outside @secret reads the team store:\n%s", r)
	})

	s.Step("D-1087/member-made-admin-reads-it", func() {
		ada.LoreIn(pc, "member", "edit", "--who", oMemOrg.Email, "--role", "admin", "--yes").OK(t)
		ada.LoreIn(pc, "sync").OK(t)
		mo.LoreIn(mwc, "sync").OK(t)
		mo.LoreIn(mwc, "sync").OK(t)
		r := mo.Lore(filepath.Dir(mwc.Dir), "search", "blue cluster")
		oCheck(t, "D-1087/new-admin-reads", r.Code == 0 && strings.Contains(r.Out(), "SECRETNOTE"), "a member made admin (not on @secret) does not read the team store:\n%s", r)
		w := mo.LoreIn(mwc, "memory", "add", "--body", "admin off the team writes here", "--to", "lore-secret/secret", "--yes")
		oCheck(t, "D-1087/admin-write-unchanged", w.Code == 0, "an admin's write into the team store changed:\n%s", w)
		mo.LoreIn(mwc, "sync").OK(t)
	})

	s.Step("D-1087/demoted-admin-told-once-with-the-fix", func() {
		ada.LoreIn(pc, "member", "edit", "--who", oMemOrg.Email, "--role", "member", "--yes").OK(t)
		ada.LoreIn(pc, "sync").OK(t)
		first := mo.LoreIn(mwc, "sync")
		want := []string{"lore-secret: no longer read", "team:@secret", "ask an admin of " + oOrg, oAdminOrg.Email,
			"lore team member add --handle @secret --members " + oMemOrg.Email + " --yes", "lore store forget --url "}
		for _, w := range want {
			oCheck(t, "D-1087/demoted-sync-line", first.Code == 0 && strings.Contains(first.Out(), w), "the sync that drops the team store does not say %q:\n%s", w, first)
		}
		again := mo.LoreIn(mwc, "sync")
		oCheck(t, "D-1087/demoted-sync-line-once", again.Code == 0 && !strings.Contains(again.Out(), "no longer read"), "the dropped team store is said again at the next sync:\n%s", again)
		other := mo.LoreIn(mwc, "whoami")
		oCheck(t, "D-1087/not-on-every-command", !strings.Contains(other.Out(), "no longer read"), "whoami repeats the dropped store:\n%s", other)
		d := mo.LoreIn(mwc, "doctor")
		for _, w := range want {
			oCheck(t, "D-1087/demoted-doctor-line", strings.Contains(d.Out(), w), "doctor does not say %q about the dropped team store:\n%s", w, d)
		}
		r := mo.Lore(filepath.Dir(mwc.Dir), "search", "blue cluster")
		oCheck(t, "D-1087/demoted-no-read", !strings.Contains(r.Out(), "SECRETNOTE"), "a demoted admin outside @secret still reads the team store:\n%s", r)
	})
}
