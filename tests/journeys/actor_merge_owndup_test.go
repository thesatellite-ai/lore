//go:build journeys && !windows

package journeys

// actor_merge_owndup_test.go — devco:D-1165 (bug hunt H-426, owner report
// 2026-12-19): the roster holds two actors of the admin, the live admin and
// a duplicate marked left that still names the admin's email as an earlier
// key (as earlier versions left such pairs). The admin merges the duplicate
// into themselves. `lore sync` held the merge ("written by <email> after
// they were marked as left"): the email resolved to the duplicate, the first
// row in file order, so every later roster change of the admin was held too
// and the store could not be pushed from their machine. Now the email
// resolves to the live admin: the merge, a later change and the admin's
// revert push, a member's machine takes them in with nothing held, and a
// member still cannot merge someone else's actors.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJourneyActorMergeOwnDuplicate(t *testing.T) {
	t.Parallel()
	tt := newTLTeam(t)
	w := tt.w
	lee := tt.person(tlLee)
	var ann *Machine
	home := "lee.home@example.test"
	var keep, dup string

	w.Step("day1/team-with-a-member-and-a-left-duplicate", func() {
		tlStartTeam(t, lee, tt.repo[tlLee.Email].Dir, tlLeadSetup, tlOrg, tt.store.SSHURL(), tlLee, []string{tlFolders})
		_, line := tlInvite(t, lee, tt.repo[tlLee.Email].Dir, tlAnn.Email)
		ann = tt.person(tlAnn)
		tlJoin(t, ann, tt.repo[tlAnn.Email].Dir, tlTeamSetup, line, tlAnn, []string{tlFolders})
		tt.lore(tlLee, "member", "add", "--email", home, "--name", tlLee.Name, "--yes").OK(t)
		tt.lore(tlLee, "member", "remove", "--who", home, "--yes").OK(t)
		tt.lore(tlLee, "sync").OK(t)
		roster := tt.roster(t, tlLee)
		keep, dup = roster["human:"+tlLee.Email].ID, roster["human:"+home].ID
		if keep == "" || dup == "" {
			t.Fatalf("both of Lee's actors should be on the roster: %+v", roster)
		}
	})

	w.Step("day1/the-duplicate-names-the-admins-email", func() {
		// an earlier version's pair: the duplicate keeps the admin's email
		// as an earlier key; the admin writes it by hand (an admin's commit)
		c := lee.Clone(tt.store, "store-by-hand")
		c.Git("checkout", "-q", "main")
		rel := ""
		for _, f := range strings.Fields(c.Git("ls-files")) {
			if filepath.Base(f) == dup+".json" {
				rel = f
			}
		}
		if rel == "" {
			t.Fatalf("the store holds no row file for %s: %s", dup, c.Git("ls-files"))
		}
		p := filepath.Join(c.Dir, rel)
		var row map[string]any
		if err := json.Unmarshal([]byte(jRead(t, p)), &row); err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		row["key_aliases"] = "human:" + tlLee.Email
		b, err := json.MarshalIndent(row, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		c.Git("commit", "-qam", "roster: the duplicate's earlier key")
		c.Git("push", "-q", "origin", "HEAD:main")
		tt.lore(tlLee, "sync").OK(t).Never(t, "held")
	})

	w.Step("day2/a-member-cannot-merge-someone-elses-actors", func() {
		w.AdvanceDays(1)
		tt.lore(tlAnn, "sync").OK(t)
		r := tt.lore(tlAnn, "actor", "merge", "--from", dup, "--into", keep, "--yes")
		if r.Code == 0 {
			// written locally: the push must not carry it to the team
			tt.lore(tlAnn, "sync").Refused(t, "held")
			tt.lore(tlLee, "sync").OK(t)
			tt.lore(tlLee, "actor", "show", "--id", dup).OK(t).Never(t, keep)
		}
	})

	w.Step("day2/the-admin-merges-their-own-duplicate", func() {
		tt.lore(tlLee, "actor", "merge", "--from", dup, "--into", keep, "--yes").OK(t).Says(t, "merged "+dup)
		tt.lore(tlLee, "sync").OK(t).Never(t, "held", "marked as left", "E_REFUSED")
		// a later change of the admin's own entry pushes too
		tt.lore(tlLee, "member", "edit", "--who", tlLee.Email, "--name", "Lee L. Lead", "--yes").OK(t)
		tt.lore(tlLee, "sync").OK(t).Never(t, "held", "marked as left", "E_REFUSED")
	})

	w.Step("day2/the-admins-revert-is-accepted", func() {
		c := lee.Clone(tt.store, "store-revert")
		c.Git("checkout", "-q", "main")
		c.Git("revert", "--no-edit", "HEAD")
		c.Git("push", "-q", "origin", "HEAD:main")
		tt.lore(tlLee, "sync").OK(t).Never(t, "held", "marked as left")
		tt.lore(tlLee, "doctor").Never(t, "held_changes", "marked as left")
	})

	w.Step("day3/the-member-takes-it-in", func() {
		w.AdvanceDays(1)
		tt.lore(tlAnn, "sync").Never(t, "held back in", "marked as left")
		tt.lore(tlAnn, "actor", "show", "--id", dup).OK(t).Says(t, "left")
	})
}
