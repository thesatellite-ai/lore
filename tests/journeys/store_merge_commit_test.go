//go:build journeys && !windows

package journeys

// store_merge_commit_test.go — devco:D-1184 (bug hunt H-445): merge
// commits of a store are checked like plain commits. A member who merges
// two lines of the store by hand carries both lines' rows and nothing is
// held; what such a merge changes itself (a stint, an admin's must rule
// left out) is held on every machine as it is in a plain commit, and the
// admin's version stays read.

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneyStoreMergeCommits(t *testing.T) {
	t.Parallel()
	tt := newTLTeam(t)
	w := tt.w
	lee := tt.person(tlLee)
	var rule string
	var c *teamharness.Clone
	as := func(args ...string) []string {
		return append([]string{"-c", "user.name=" + tlAnn.Name, "-c", "user.email=" + tlAnn.Email}, args...)
	}

	w.Step("day1/an-admin-and-a-member", func() {
		tlStartTeam(t, lee, tt.repo[tlLee.Email].Dir, tlLeadSetup, tlOrg, tt.store.SSHURL(), tlLee, []string{tlFolders})
		_, line := tlInvite(t, lee, tt.repo[tlLee.Email].Dir, tlAnn.Email)
		tlJoin(t, tt.person(tlAnn), tt.repo[tlAnn.Email].Dir, tlTeamSetup, line, tlAnn, []string{tlFolders})
		tt.lore(tlLee, "sync").OK(t)
		c = tt.m[tlAnn.Email].Clone(tt.store, "store-by-hand")
		c.Git("checkout", "-q", "main")
		c.Git("branch", "before")
	})

	w.Step("day2/a-merge-that-carries-both-lines", func() {
		w.AdvanceDays(1)
		var o struct {
			ID string `json:"id"`
		}
		tlJSON(t, tt.lore(tlLee, "rule", "add", "--body", "always tag the release", "--severity", "must", "--to", tlOrg+"/org", "--yes", "--json").OK(t), &o)
		rule = o.ID
		tt.lore(tlLee, "sync").OK(t)
		c.WriteFile("notes.txt", "by hand\n")
		c.Git("add", "notes.txt")
		c.Git(as("commit", "-qm", "a note")...)
		c.Git("fetch", "-q", "origin")
		c.Git(as("merge", "-q", "--no-ff", "--no-edit", "origin/main")...)
		c.Git("push", "-q", "origin", "HEAD:main")
		tt.lore(tlLee, "sync").OK(t).Never(t, "held back")
		tt.lore(tlLee, "rule", "show", "--id", rule).OK(t).Says(t, "always tag the release")
	})

	w.Step("day3/a-merge-with-changes-of-its-own", func() {
		w.AdvanceDays(1)
		me := tt.roster(t, tlLee)["human:"+tlAnn.Email].ID
		c.Git("checkout", "-q", "before")
		c.WriteFile("older.txt", "by hand\n")
		c.Git("add", "older.txt")
		c.Git(as("commit", "-qm", "an older line")...)
		c.Git("checkout", "-q", "main")
		c.Git(as("merge", "-q", "--no-ff", "--no-commit", "before")...)
		stint := ""
		for _, f := range strings.Fields(c.Git("ls-files", "*/actor_periods/*.json")) {
			if strings.Contains(jRead(t, filepath.Join(c.Dir, f)), me) {
				stint = strings.TrimSuffix(filepath.Base(f), ".json")
			}
		}
		if stint == "" {
			t.Fatal("the store holds no stint of the member")
		}
		mergeEditRow(t, mergeRowFile(t, c, stint), "org_role", "admin")
		c.Git("rm", "-q", mergeRowFile(t, c, rule))
		c.Git("add", "-u")
		c.Git(as("commit", "-qm", "merge")...)
		c.Git("push", "-q", "origin", "HEAD:main")
		for _, p := range []tlPerson{tlLee, tlAnn} {
			tt.lore(p, "sync").Says(t, "held back", rule, stint)
			tt.lore(p, "rule", "list", "--store", tlOrg+"/org").OK(t).Says(t, rule, "always tag the release")
		}
	})
}
