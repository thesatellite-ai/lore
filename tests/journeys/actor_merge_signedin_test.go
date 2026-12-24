//go:build journeys && !windows

package journeys

// actor_merge_signedin_test.go — devco:D-1183 (bug hunt H-444, a member's
// report): the admin works under a second address (a second admin actor),
// then merges that actor into the first while their machine still signs in
// with it. The merged row is marked left, so the admin's own sync refused
// to send the merge ("you are marked as left"), and every member held what
// was committed under that address. Now the merged actor is the one it was
// merged into: the merge and later rows reach a member who synced before it
// and one who joins after it, with nothing held; a member who writes the
// admin's id into merged_into of their own row is still held.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// mergeRowFile finds the row file name in the store checkout c.
func mergeRowFile(t *testing.T, c *teamharness.Clone, name string) string {
	t.Helper()
	for _, f := range strings.Fields(c.Git("ls-files")) {
		if filepath.Base(f) == name+".json" {
			return filepath.Join(c.Dir, f)
		}
	}
	t.Fatalf("the store holds no row file for %s", name)
	return ""
}

// mergeEditRow sets key to val in the row file p.
func mergeEditRow(t *testing.T, p, key, val string) {
	t.Helper()
	row := map[string]json.RawMessage{}
	if err := json.Unmarshal([]byte(jRead(t, p)), &row); err != nil {
		t.Fatalf("%s: %v", p, err)
	}
	v, err := json.Marshal(val)
	if err != nil {
		t.Fatal(err)
	}
	row[key] = v
	b, err := json.MarshalIndent(row, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestJourneyActorMergeSignedInDuplicate(t *testing.T) {
	t.Parallel()
	tt := newTLTeam(t)
	w := tt.w
	lee := tt.person(tlLee)
	const home = "lee.home@example.test"
	held := []string{"held back", "marked as left", "E_REFUSED"}
	var keep, dup, rule string
	addRule := func(body string) string {
		var o struct {
			ID string `json:"id"`
		}
		tlJSON(t, tt.lore(tlLee, "rule", "add", "--body", body, "--severity", "must", "--to", tlOrg+"/org", "--yes", "--json").OK(t), &o)
		return o.ID
	}

	w.Step("day1/an-admin-with-two-actors-and-a-member", func() {
		tlStartTeam(t, lee, tt.repo[tlLee.Email].Dir, tlLeadSetup, tlOrg, tt.store.SSHURL(), tlLee, []string{tlFolders})
		_, line := tlInvite(t, lee, tt.repo[tlLee.Email].Dir, tlAnn.Email)
		tlJoin(t, tt.person(tlAnn), tt.repo[tlAnn.Email].Dir, tlTeamSetup, line, tlAnn, []string{tlFolders})
		tt.lore(tlLee, "member", "add", "--email", home, "--name", tlLee.Name, "--handle", "leehome", "--role", "admin", "--yes").OK(t)
		tt.lore(tlLee, "sync").OK(t)
		roster := tt.roster(t, tlLee)
		keep, dup = roster["human:"+tlLee.Email].ID, roster["human:"+home].ID
		if keep == "" || dup == "" {
			t.Fatalf("both of Lee's actors should be on the roster: %+v", roster)
		}
		tt.lore(tlLee, "identity", "set", "--identity", tlLee.Name+" <"+home+">", "--yes").OK(t)
		tt.lore(tlLee, "identity", "set", "--org", tlOrg, "--key", "human:"+home, "--name", tlLee.Name, "--handle", "leehome", "--yes").OK(t)
		addRule("always review from the second address")
		tt.lore(tlLee, "sync").OK(t)
		tt.lore(tlAnn, "sync").OK(t).Never(t, held...)
	})

	w.Step("day2/the-admin-merges-the-actor-they-sign-in-as", func() {
		w.AdvanceDays(1)
		tt.lore(tlLee, "actor", "merge", "--from", dup, "--into", keep, "--yes").OK(t).Says(t, "merged "+dup)
		tt.lore(tlLee, "sync").OK(t).Never(t, held...)
		rule = addRule("always tag the release after the merge")
		tt.lore(tlLee, "sync").OK(t).Never(t, held...)
	})

	w.Step("day2/a-commit-signed-with-the-merged-address", func() {
		c := lee.Clone(tt.store, "store-by-hand")
		c.Git("checkout", "-q", "main")
		mergeEditRow(t, mergeRowFile(t, c, rule), "body", "always sign the release after the merge")
		c.Git("-c", "user.name="+tlLee.Name, "-c", "user.email="+home, "commit", "-qam", "rule: wording")
		c.Git("push", "-q", "origin", "HEAD:main")
	})

	w.Step("day3/the-member-takes-it-all-in", func() {
		w.AdvanceDays(1)
		tt.lore(tlAnn, "sync").OK(t).Never(t, held...)
		tt.lore(tlAnn, "rule", "show", "--id", rule).OK(t).Says(t, "always sign the release")
		tt.lore(tlAnn, "doctor").Never(t, "held_changes", "marked as left")
		tt.lore(tlLee, "sync").OK(t).Never(t, held...)
	})

	w.Step("day3/a-member-cannot-merge-themselves-into-the-admin", func() {
		ann := tt.roster(t, tlLee)["human:"+tlAnn.Email].ID
		c := tt.m[tlAnn.Email].Clone(tt.store, "store-forged")
		c.Git("checkout", "-q", "main")
		as := []string{"-c", "user.name=" + tlAnn.Name, "-c", "user.email=" + tlAnn.Email, "commit", "-qam"}
		p := mergeRowFile(t, c, ann)
		mergeEditRow(t, p, "merged_into", keep)
		mergeEditRow(t, p, "status", "left")
		c.Git(append(as, "me")...)
		mergeEditRow(t, mergeRowFile(t, c, rule), "body", "never review anything")
		c.Git(append(as, "rule")...)
		c.Git("push", "-q", "origin", "HEAD:main")
		tt.lore(tlLee, "sync").Says(t, "held back", ann, rule)
		tt.lore(tlLee, "rule", "show", "--id", rule).OK(t).Says(t, "always sign the release").Never(t, "never review anything")
	})
}
