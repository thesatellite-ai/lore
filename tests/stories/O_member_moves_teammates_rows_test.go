//go:build stories && !windows

package stories

// O_member_moves_teammates_rows_test.go — devco:D-1103 (bug hunt H-365, the
// member's side of devco:D-1099) on the owner-shaped machine (story O).
// The admin's codex session writes two notes into a folder of the org's
// second store (lore-ops). A member (not an admin) then moves them into
// the web folder of the team store, as an org's rows go from one of its
// stores to another:
//
//	member mo  move   ─▶ the notes go, the admin's agent's actor row does
//	                     NOT (it is not the member's to add to an org's
//	                     roster); the push is not held for it. The member's
//	                     own actor row goes to lore-ops, whose deletion
//	                     records name them (before: none, so the admin's
//	                     doctor warned about the member there)
//	member mo  doctor ─▶ author_actor is a note naming the person it
//	                     belongs to, not a warning, no repair line; --fix
//	                     leaves it
//	admin ada  doctor ─▶ the one warning with `lore doctor --fix` (lore-ops
//	                     still holds the row); --fix copies it, a sync
//	                     sends it, and both doctors are clean
//
// The unit and journey tests of devco:D-1099 covered the admin's and the
// person's own moves only.

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/agentdetect"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// oMmDoctor runs doctor --json and returns its warnings and notes that
// name the author_actor check.
func oMmDoctor(t *testing.T, r teamharness.Result) (warnings, notes []string) {
	t.Helper()
	var rep oAcReport
	if err := json.Unmarshal([]byte(r.Stdout), &rep); err != nil {
		t.Fatalf("lore doctor --json: %v\n%s", err, r)
	}
	for _, w := range rep.Warnings {
		if strings.Contains(w, "author_actor") {
			warnings = append(warnings, w)
		}
	}
	for _, n := range rep.Notes {
		if strings.Contains(n, "author_actor") {
			notes = append(notes, n)
		}
	}
	return warnings, notes
}

func TestStoryOMemberMovesTeammatesRows(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	ops := s.Remote("github.com/" + oOwner + "/lore-ops")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	web := s.Seed(s.Remote("github.com/"+oOwner+"/web"), func(dir string) { PlainRepo(t, dir) })
	scratch := s.Seed(s.Remote("github.com/"+oOwner+"/scratch"), func(dir string) { PlainRepo(t, dir) })
	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	sc := ada.CloneTo(scratch, ada.OrgDir("scratch"))
	ada.LoreIn(sc, "store", "init", "--name", "ops", "--url", ops.SSHURL(), "--yes").OK(t)
	ada.LoreIn(pc, "org", "store", "add", "--org", oOrg, "--url", ops.SSHURL(), "--push", "--yes").OK(t)
	ada.LoreIn(pc, "member", "add", "--email", oMemOrg.Email, "--name", oMemOrg.Name, "--role", "member", "--yes").OK(t)
	ada.LoreIn(pc, "sync").OK(t)
	ada.LoreIn(pc, "team", "add", "--handle", "@web", "--members", oMemOrg.Email, "--yes").OK(t)
	ada.LoreIn(pc, "sync").OK(t)

	codexEnv := []string{"LORE_HUMAN=", "LORE_NO_DETECT=0", "LORE_ACTOR=", "LORE_SESSION=", "LORE_AGENT_DISPLAY="}
	for _, n := range agentdetect.AllowedNames(nil) {
		codexEnv = append(codexEnv, n+"=") // only the codex marker below
	}
	type ident struct {
		Data struct {
			Identity struct {
				ActorID string `json:"actor_id"`
			} `json:"identity"`
		} `json:"data"`
	}

	// the admin's codex writes two notes into the org's second store
	codex := sc.With(append(slices.Clone(codexEnv), "CODEX_THREAD_ID=o-d1103")...)
	agent := teamharness.DecodeJSON[ident](t, codex.Lore("whoami", "--json")).Data.Identity.ActorID
	ada.Lore(sc.Dir, "store", "folder", "add", "ops", "notes").OK(t)
	codex.Lore("memory", "add", "--to", "ops/notes", "--body", "sprocket rounding note: one", "--yes").OK(t)
	codex.Lore("memory", "add", "--to", "ops/notes", "--body", "sprocket rounding note: two", "--yes").OK(t)
	ada.LoreIn(sc, "sync").OK(t)

	mo := s.OwnerShaped(OwnerShape{Personal: oMemPersonal, Org: oMemOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	mwc := mo.CloneTo(web, mo.OrgDir("web"))
	oJoinSteps(t, mo, mwc.Dir, oOrg, oMemOrg)
	oJoin(t, mo, mwc.Dir, oOrg, "git@"+oAlias+":"+oOwner+"/lore-team.git").OK(t)
	mo.Lore(mwc.Dir, "org", "link", "--org", oOrg, "--project", "web", "--yes").OK(t)
	mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)
	folder := oOrg + "/web"
	onRemote := func() bool {
		return strings.Contains(oMrGit(t, team.Dir, "ls-tree", "-r", "--name-only", "main"), "actors/"+agent+".json")
	}

	s.Step("D-1103/member-moves-the-notes-without-the-admins-agent-row", func() {
		mo.Lore(mwc.Dir, "move", "--from", "lore-ops/notes", "--where", "table=memories", "--to", folder, "--yes").OK(t).Says(t, "moved 2 row(s)")
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t).Never(t, "kept on this machine", "held back")
		if !strings.Contains(oMrGit(t, team.Dir, "log", "-p", "main"), "sprocket rounding note: one") {
			t.Fatal("[O D-1103] the member's move did not reach the team store")
		}
		if onRemote() {
			t.Fatal("[O D-1103] a member's move added another person's agent to the org's store")
		}
		// the deletion records the move left in the second store name the
		// member: their own actor row went there with them
		me := teamharness.DecodeJSON[ident](t, mo.Lore(mwc.Dir, "whoami", "--json")).Data.Identity.ActorID
		if !strings.Contains(oMrGit(t, ops.Dir, "ls-tree", "-r", "--name-only", "main"), "actors/"+me+".json") {
			t.Fatalf("[O D-1103] the move's deletion records name the member %s in the second store, which holds no actor row for them", me)
		}
	})

	s.Step("D-1103/member-doctor-notes-it-and-fix-leaves-it", func() {
		dr := mo.Lore(mwc.Dir, "doctor", "--setup", oOrg, "--json")
		warn, notes := oMmDoctor(t, dr)
		if len(warn) != 0 || len(notes) != 1 {
			t.Fatalf("[O D-1103] a member's doctor: warnings %v notes %v, want one author_actor note\n%s", warn, notes, dr)
		}
		if !strings.Contains(notes[0], agent) || !strings.Contains(notes[0], "the person it belongs to (or an admin of "+oOrg+") can clean this up; nothing for you to do") {
			t.Fatalf("[O D-1103] the member's note = %q, want the agent %s and the person it belongs to", notes[0], agent)
		}
		for _, l := range strings.Split(mo.Lore(mwc.Dir, "doctor", "--setup", oOrg).Out(), "\n") {
			if strings.Contains(l, "author_actor") && (strings.Contains(l, "--fix") || strings.Contains(l, "lore agent start")) {
				t.Fatalf("[O D-1103] the member's doctor offers a repair of another person's writer: %q", l)
			}
		}
		mo.Lore(mwc.Dir, "doctor", "--setup", oOrg, "--fix").Never(t, "its actor row is back")
		if _, notes := oMmDoctor(t, mo.Lore(mwc.Dir, "doctor", "--setup", oOrg, "--json")); len(notes) != 1 {
			t.Fatalf("[O D-1103] the member's --fix changed another person's finding: notes %v", notes)
		}
	})

	s.Step("D-1103/admin-repairs-it-and-both-are-clean", func() {
		ada.LoreIn(pc, "sync").OK(t)
		warn, notes := oMmDoctor(t, ada.Lore(sc.Dir, "doctor", "--json"))
		if len(warn) != 1 || len(notes) != 0 || !strings.Contains(warn[0], agent) {
			t.Fatalf("[O D-1103] the admin's doctor: warnings %v notes %v, want one author_actor warning naming %s", warn, notes, agent)
		}
		ada.Lore(sc.Dir, "doctor").Says(t, "lore doctor --fix")
		ada.Lore(sc.Dir, "doctor", "--fix").Says(t, agent, "its actor row is back")
		ada.LoreIn(pc, "sync").OK(t)
		if !onRemote() {
			t.Fatal("[O D-1103] the admin's doctor --fix and sync did not bring the actor row to the team store")
		}
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)
		for _, who := range []struct {
			m   *OwnerMachine
			dir string
		}{{ada, sc.Dir}, {mo, mwc.Dir}} {
			if warn, notes := oMmDoctor(t, who.m.Lore(who.dir, "doctor", "--json")); len(warn)+len(notes) != 0 {
				t.Fatalf("[O D-1103] doctor after the admin's repair: warnings %v notes %v", warn, notes)
			}
		}
	})
}
