//go:build journeys && !windows

package journeys

// clientstore_role_change_test.go — devco:D-1189 (bug hunt H-451): a client
// store (one with no org folder) checks each commit with the role its author
// had when it was made. Ann's notes from when she was an employee stay read
// after an admin makes her stint a contractor's; a note she commits there
// after that is held for every reader and named by lore sync, and it stays so
// when she is an employee again, while her next note is read.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneyClientStoreAfterARoleChange(t *testing.T) {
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
	// addNote commits a new note of Ann's by hand.
	addNote := func(end, body string) string {
		c.Git("checkout", "-q", "main")
		c.Git("pull", "-q", "origin", "main")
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
		// dated by the world's clock, as the commits lore makes are
		at := "=@" + strconv.FormatInt(tt.m[tlAnn.Email].Now().Unix(), 10) + " +0000"
		c.With("GIT_AUTHOR_DATE"+at, "GIT_COMMITTER_DATE"+at).Git("-c", "user.name="+tlAnn.Name, "-c", "user.email="+tlAnn.Email, "commit", "-qm", "a note")
		c.Git("push", "-q", "origin", "HEAD:main")
		return id
	}

	// become makes Ann's open stint one of typ, as the admin does, and syncs every reader's roster.
	become := func(typ string) {
		var l struct {
			Periods []struct {
				ID string `json:"id"`
			} `json:"periods"`
		}
		tlJSON(t, tt.lore(tlLee, "actor", "period", "list", "--actor", tlAnn.Email, "--json").OK(t), &l)
		if len(l.Periods) != 1 {
			t.Fatalf("%d stints, want one: %+v", len(l.Periods), l)
		}
		tt.lore(tlLee, "actor", "period", "edit", "--period", l.Periods[0].ID, "--type", typ).OK(t)
		for _, p := range readers {
			tt.lore(p, "sync").OK(t)
		}
	}

	var fromOutside string
	w.Step("day2/the-employee-becomes-a-contractor", func() {
		w.AdvanceDays(1)
		addNote("abcdef", "a note by an employee")
		w.AdvanceDays(1)
		become("contractor")
		for _, p := range readers {
			in(p, "sync").OK(t).Never(t, "held back")
			in(p, "memory", "list").OK(t).Says(t, "the shop deploys on Friday", "a note by an employee")
		}
	})

	w.Step("day4/a-commit-as-a-contractor", func() {
		w.AdvanceDays(1)
		fromOutside = addNote("abcdee", "a note by a contractor")
		for _, p := range readers {
			in(p, "sync").Says(t, "held back", fromOutside, "a contractor in this org")
			r := in(p, "memory", "list").OK(t).Says(t, "the shop deploys on Friday", "a note by an employee")
			if strings.Contains(r.Out(), "a note by a contractor") {
				t.Errorf("%s reads a note a contractor committed outside their projects:\n%s", p.Name, r)
			}
		}
	})

	w.Step("day5/an-employee-again", func() {
		w.AdvanceDays(1)
		become("employee")
		w.AdvanceDays(1)
		addNote("abcded", "a note by an employee again")
		for _, p := range readers {
			in(p, "sync").Says(t, "held back", fromOutside, "a contractor in this org")
			r := in(p, "memory", "list").OK(t).Says(t, "the shop deploys on Friday", "a note by an employee", "a note by an employee again")
			if strings.Contains(r.Out(), "a note by a contractor") {
				t.Errorf("%s reads a contractor's note once its author is an employee:\n%s", p.Name, r)
			}
		}
	})
}
