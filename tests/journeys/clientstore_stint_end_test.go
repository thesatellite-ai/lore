//go:build journeys && !windows

package journeys

// clientstore_stint_end_test.go — devco:D-1188 (bug hunt H-449): a client
// store (one with no org folder) checks its commits against the org's
// roster with the time each was made. Notes a person committed there while
// in the org stay read after their stint ends; what is committed there
// later, one with an older author date too, gets one verdict on every
// machine and lore sync names it, though it opens the client store on its
// own; after `lore member add` brings the person back it is read.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneyClientStoreAfterAStintEnds(t *testing.T) {
	t.Parallel()
	tt := newTLTeam(t)
	w := tt.w
	lee := tt.person(tlLee)
	dan := tlPerson{"Dan Dale", "dan@example.test", "dan-gh"}
	client := w.Remote("github.com/acme-co/clientco-notes")
	shop := w.Remote("github.com/client-co/shop")
	at := map[string]*teamharness.Clone{} // each reader's clone of the client repo
	readers := []tlPerson{tlLee, dan}
	var first string

	link := func(p tlPerson) {
		m := tt.m[p.Email]
		c := m.Clone(shop, "shop")
		m.LoreIn(c, "org", "link", "--org", tlOrg, "--project", "shop", "--store", client.SSHURL(), "--yes").OK(t)
		at[p.Email] = c
	}
	in := func(p tlPerson, args ...string) teamharness.Result { return tt.m[p.Email].LoreIn(at[p.Email], args...) }

	w.Step("day1/a-client-store-three-people-use", func() {
		tlStartTeam(t, lee, tt.repo[tlLee.Email].Dir, tlLeadSetup, tlOrg, tt.store.SSHURL(), tlLee, []string{tlFolders})
		tt.lore(tlLee, "store", "init", "--name", "clientco", "--url", client.SSHURL(), "--yes").OK(t)
		tt.lore(tlLee, "org", "store", "add", "--org", tlOrg, "--url", client.SSHURL(), "--push", "--yes").OK(t)
		jPlainRepo(t, lee, shop, filepath.Join(lee.Home, "code", "shop-first"))
		link(tlLee)
		for _, p := range []tlPerson{tlAnn, dan} {
			_, line := tlInvite(t, lee, tt.repo[tlLee.Email].Dir, p.Email)
			tlJoin(t, tt.person(p), tt.repo[p.Email].Dir, tlTeamSetup, line, p, []string{tlFolders})
			tt.lore(tlLee, "sync").OK(t)
			link(p)
		}
		tt.lore(tlLee, "team", "add", "--handle", "@shop", "--members", tlAnn.Email, "--yes").OK(t)
		tt.lore(tlLee, "sync").OK(t)
		tt.lore(tlAnn, "sync").OK(t)
		var o struct {
			ID string `json:"id"`
		}
		tlJSON(t, in(tlAnn, "memory", "add", "--body", "the shop deploys on Friday", "--to", "clientco", "--yes", "--json").OK(t), &o)
		first = o.ID
		in(tlAnn, "sync").OK(t)
	})

	c := tt.m[tlAnn.Email].Clone(client, "client-by-hand")
	me := tt.roster(t, tlLee)["human:"+tlAnn.Email].ID
	// addNote commits a new note of Ann's by hand; flags are more `git commit` flags.
	addNote := func(end, body string, flags ...string) string {
		id := first[:len(first)-6] + end
		src := mergeRowFile(t, c, first)
		dst := filepath.Join(filepath.Dir(src), id+".json")
		if err := os.WriteFile(dst, []byte(jRead(t, src)), 0o644); err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]string{"id": id, "body": body, "created_by": me, "updated_by": me} {
			mergeEditRow(t, dst, k, v)
		}
		c.Git("add", "-A")
		c.Git(append([]string{"-c", "user.name=" + tlAnn.Name, "-c", "user.email=" + tlAnn.Email, "commit", "-qm", "a note"}, flags...)...)
		c.Git("push", "-q", "origin", "HEAD:main")
		return id
	}

	var late, backdated string
	w.Step("day2/the-stint-ends", func() {
		w.AdvanceDays(1)
		tt.lore(tlLee, "member", "remove", "--who", tlAnn.Email, "--yes").OK(t)
		for _, p := range readers {
			tt.lore(p, "sync").OK(t)
			in(p, "sync").OK(t).Never(t, "held back")
			in(p, "memory", "list").OK(t).Says(t, "the shop deploys on Friday")
		}
	})

	w.Step("day3/commits-after-it", func() {
		w.AdvanceDays(1)
		c.Git("checkout", "-q", "main")
		c.Git("pull", "-q", "origin", "main")
		late = addNote("abcdef", "a late note")
		backdated = addNote("abcdee", "a note with an older date", "--date", "2020-01-01T00:00:00Z")
		for _, p := range readers {
			synced := in(p, "sync")
			r := in(p, "memory", "list").OK(t).Says(t, "the shop deploys on Friday")
			if strings.Contains(r.Out(), "a late note") || strings.Contains(r.Out(), "older date") {
				t.Errorf("%s reads a note committed after the stint ended:\n%s", p.Name, r)
			}
			synced.Says(t, "held back", late, backdated, "marked as left")
		}
	})

	w.Step("day4/the-admin-brings-them-back", func() {
		w.AdvanceDays(1)
		tt.lore(tlLee, "member", "add", "--email", tlAnn.Email, "--yes").OK(t)
		tt.lore(tlLee, "sync").OK(t)
		for _, p := range readers {
			tt.lore(p, "sync").OK(t)
			in(p, "sync").OK(t).Never(t, "held back")
			in(p, "memory", "list").OK(t).Says(t, "a late note", "a note with an older date")
		}
	})
}
