//go:build journeys && !windows

package journeys

// rejoin_invite_test.go — devco:D-1187 (bug hunt H-448): a person marked
// as left comes back by a new invite. Ann joins by invite, is removed with
// another invite still pending, and that one does not bring her back; the
// one Lee makes afterwards does, on her old laptop and, after a second
// removal, on a new one. What she writes once back is read by everyone,
// what she committed while she was left stays held.

import (
	"path/filepath"
	"testing"
)

func TestJourneyRejoinByInvite(t *testing.T) {
	t.Parallel()
	tt := newTLTeam(t)
	w := tt.w
	lee := tt.person(tlLee)
	const web = tlOrg + "/web"
	invite := func() string {
		_, line := tlInvite(t, lee, tt.repo[tlLee.Email].Dir, tlAnn.Email, "--team", "@web")
		return line
	}
	remove := func() {
		tt.lore(tlLee, "member", "remove", "--who", tlAnn.Email, "--yes").OK(t)
		tt.lore(tlLee, "sync").OK(t)
	}
	var old, note string

	w.Step("day1/ann-joins-by-invite", func() {
		tlStartTeam(t, lee, tt.repo[tlLee.Email].Dir, tlLeadSetup, tlOrg, tt.store.SSHURL(), tlLee, []string{tlFolders})
		tt.lore(tlLee, "team", "add", "@web", "--members", "@lee").OK(t)
		tt.lore(tlLee, "store", "folder", "add", "--store", tlOrg, "--folder", "web").OK(t)
		line := invite()
		tlJoin(t, tt.person(tlAnn), tt.repo[tlAnn.Email].Dir, tlTeamSetup, line, tlAnn, []string{tlFolders})
		tt.lore(tlLee, "sync").OK(t)
		old = invite()
		var o struct {
			ID string `json:"id"`
		}
		tlJSON(t, tt.lore(tlLee, "memory", "add", "--body", "staging is reset nightly", "--to", web, "--yes", "--json").OK(t), &o)
		note = o.ID
		tt.lore(tlLee, "sync").OK(t)
	})

	w.Step("day2/removed-the-pending-invite-goes-too", func() {
		w.AdvanceDays(1)
		remove()
		tt.lore(tlLee, "team", "invite", "list").OK(t).Says(t, "revoked").Never(t, "pending")
		tt.lore(tlAnn, "sync")
		tt.lore(tlAnn, "setup", "apply", "--setup", tlTeamSetup, "--step", "join", "--answers", `{"invite":"`+old+`"}`).
			Refused(t, "E_SETUP_STEP_FAILED", "was revoked", "lore team invite")
		tt.lore(tlAnn, "memory", "add", "--body", "still left", "--to", web, "--yes").Refused(t, "E_REFUSED", "you are marked as left")
		// what lore refuses, she commits to the store with plain git
		c := tt.m[tlAnn.Email].Clone(tt.store, "store-by-hand")
		mergeEditRow(t, mergeRowFile(t, c, note), "body", "changed while left")
		c.Git("commit", "-qam", "a note")
		c.Git("push", "-q", "origin", "HEAD:main")
	})

	w.Step("day2/a-new-invite-brings-her-back", func() {
		line := invite()
		tlApply(t, tt.m[tlAnn.Email], tt.repo[tlAnn.Email].Dir, tlTeamSetup, "join", map[string]any{"invite": line})
		tt.lore(tlAnn, "memory", "add", "--body", "good to be back", "--to", web, "--yes").OK(t)
		tt.lore(tlAnn, "sync").Never(t, "kept on this machine", "you are marked as left")
		tt.lore(tlLee, "sync").Says(t, "held back", "after they were marked as left")
		for _, p := range []tlPerson{tlLee, tlAnn} {
			tt.lore(p, "memory", "list", "--store", web).OK(t).Says(t, "good to be back", "staging is reset nightly").Never(t, "while left")
		}
		tt.lore(tlLee, "member", "show", "--who", tlAnn.Email).OK(t).Says(t, "active", "@web")
	})

	w.Step("day3/removed-again-back-on-a-new-laptop", func() {
		w.AdvanceDays(1)
		remove()
		line := invite()
		m := tt.w.Persona(tlAnn.Name, tlAnn.Email).NewLaptop("new")
		tlGitHub(t, w, m, tlAnn.Login)
		c := m.Clone(tt.app, "app")
		m.MoveClone(t, c, filepath.Join(m.Home, "code", "app"))
		tt.m[tlAnn.Email], tt.repo[tlAnn.Email] = m, c
		tlJoin(t, m, c.Dir, tlTeamSetup, line, tlAnn, []string{tlFolders})
		tt.lore(tlAnn, "memory", "add", "--body", "from the new laptop", "--to", web, "--yes").OK(t)
		tt.lore(tlAnn, "sync").Never(t, "kept on this machine", "you are marked as left")
		tt.lore(tlLee, "sync")
		tt.lore(tlLee, "memory", "list", "--store", web).OK(t).Says(t, "from the new laptop", "good to be back", "staging is reset nightly").Never(t, "while left")
	})
}
