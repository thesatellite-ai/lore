//go:build journeys && !windows

package journeys

// stint_end_commits_test.go — devco:D-1186 (bug hunt H-447): what is
// committed to the team store with plain git after its author's stint ended
// gets one verdict for every change (a note added, edited, removed; a must
// rule removed), on the admin's and on a member's machine, and a revert
// ends it. After the admin's `lore member add` brings the person back, what
// they write with lore and with plain git is read by everyone.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestJourneyCommitsAfterAStintEnds(t *testing.T) {
	t.Parallel()
	tt := newTLTeam(t)
	w := tt.w
	lee := tt.person(tlLee)
	dan := tlPerson{"Dan Dale", "dan@example.test", "dan-gh"}
	const org = tlOrg + "/org"
	note := func(body string, args ...string) string {
		var o struct {
			ID string `json:"id"`
		}
		tlJSON(t, tt.lore(tlLee, append([]string{"memory", "add", "--body", body, "--to", org, "--yes", "--json"}, args...)...).OK(t), &o)
		return o.ID
	}
	var edited, removed string
	readers := []tlPerson{tlLee, dan}

	w.Step("day1/an-admin-and-two-who-joined-by-invite", func() {
		tlStartTeam(t, lee, tt.repo[tlLee.Email].Dir, tlLeadSetup, tlOrg, tt.store.SSHURL(), tlLee, []string{tlFolders})
		for _, p := range []tlPerson{tlAnn, dan} {
			_, line := tlInvite(t, lee, tt.repo[tlLee.Email].Dir, p.Email)
			tlJoin(t, tt.person(p), tt.repo[p.Email].Dir, tlTeamSetup, line, p, []string{tlFolders})
			tt.lore(tlLee, "sync").OK(t)
		}
		edited, removed = note("deploys go out on Tuesday"), note("staging is reset nightly")
		tt.lore(tlLee, "sync").OK(t)
	})

	c := tt.m[tlAnn.Email].Clone(tt.store, "store-by-hand")
	byAnn := func(msg string) {
		c.Git("add", "-A")
		c.Git("-c", "user.name="+tlAnn.Name, "-c", "user.email="+tlAnn.Email, "commit", "-qm", msg)
		c.Git("push", "-q", "origin", "HEAD:main")
	}
	// addNote copies the note from as a new one of Ann's with body.
	addNote := func(from, body string) string {
		id := from[:len(from)-6] + "abcdef"
		src := mergeRowFile(t, c, from)
		dst := filepath.Join(filepath.Dir(src), id+".json")
		if err := os.WriteFile(dst, []byte(jRead(t, src)), 0o644); err != nil {
			t.Fatal(err)
		}
		me := tt.roster(t, tlLee)["human:"+tlAnn.Email].ID
		for k, v := range map[string]string{"id": id, "body": body, "created_by": me, "updated_by": me} {
			mergeEditRow(t, dst, k, v)
		}
		return id
	}

	w.Step("day2/commits-after-the-stint-ended", func() {
		w.AdvanceDays(1)
		tt.lore(tlLee, "member", "remove", "--who", tlAnn.Email, "--yes").OK(t)
		tt.lore(tlLee, "sync").OK(t)
		c.Git("checkout", "-q", "main")
		c.Git("pull", "-q", "origin", "main")
		added := addNote(edited, "a late note")
		mergeEditRow(t, mergeRowFile(t, c, edited), "body", "deploys go out any day")
		c.Git("rm", "-q", mergeRowFile(t, c, removed))
		byAnn("notes")
		for _, p := range readers {
			tt.lore(p, "sync").Says(t, "held back", added, edited, removed, "marked as left")
			tt.lore(p, "memory", "list", "--store", org).OK(t).
				Says(t, "deploys go out on Tuesday", "staging is reset nightly").Never(t, "a late note", "any day")
		}
	})

	w.Step("day3/the-admin-reverts-it", func() {
		w.AdvanceDays(1)
		c.Git("-c", "user.name="+tlLee.Name, "-c", "user.email="+tlLee.Email, "revert", "--no-edit", "HEAD")
		c.Git("push", "-q", "origin", "HEAD:main")
		for _, p := range readers {
			tt.lore(p, "sync").OK(t).Never(t, "held back")
		}
	})

	w.Step("day4/the-admin-brings-them-back", func() {
		w.AdvanceDays(1)
		tt.lore(tlLee, "member", "add", "--email", tlAnn.Email, "--yes").OK(t)
		tt.lore(tlLee, "sync").OK(t)
		tt.lore(tlAnn, "sync").OK(t)
		tt.lore(tlAnn, "comment", "add", "--on-id", removed, "--body", "good to be back", "--yes").OK(t)
		tt.lore(tlAnn, "sync").OK(t).Never(t, "held back", "kept on this machine")
		c.Git("pull", "-q", "origin", "main")
		mergeEditRow(t, mergeRowFile(t, c, edited), "body", "deploys go out on Friday")
		byAnn("a note")
		for _, p := range readers {
			tt.lore(p, "sync").OK(t).Never(t, "held back")
			tt.lore(p, "memory", "list", "--store", org).OK(t).Says(t, "deploys go out on Friday")
			tt.lore(p, "comment", "list", "--on-id", removed).OK(t).Says(t, "good to be back")
		}
	})
}
