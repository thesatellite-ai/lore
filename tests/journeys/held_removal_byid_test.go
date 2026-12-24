//go:build journeys && !windows

package journeys

// held_removal_byid_test.go — devco:D-1185 (bug hunt H-446): a person who
// left removes row files of the team store by hand. Every machine holds
// the removal back and lists still show the rows, but `lore rule show
// --id` answered E_NOT_FOUND from every place that does not read their
// folder. Now a show by id finds the row from the home folder, a repo
// that reads the folder, one that does not and the store's clone, and
// says the removal is held back and by whom; an edit names the hold; a
// comment is put on the row; the printed commands put the file back.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestJourneyHeldRemovalByID(t *testing.T) {
	t.Parallel()
	tt := newTLTeam(t)
	w := tt.w
	lee := tt.person(tlLee)
	const web = tlOrg + "/web"
	ids := map[string]string{} // kind ─▶ id
	// the kinds whose removal by hand is held back
	kinds := [][]string{
		{"rule", "never log card numbers", "rule", "add", "--body", "never log card numbers", "--severity", "must", "--to", web},
		{"hotfix", "clear the cache after a deploy", "hotfix", "add", "--title", "Clear the cache", "--body", "clear the cache after a deploy", "--severity", "critical", "--to", web},
		{"moved", "review every migration", "rule", "add", "--body", "review every migration", "--severity", "must", "--to", web},
		{"team", "Web people", "team", "add", "--handle", "@web", "--name", "Web people", "--members", tlLee.Email},
	}
	places := map[string]string{}
	anID := regexp.MustCompile(`"id": *"([a-z]{3}_[0-9a-f]+)"`)

	w.Step("day1/an-admin-a-member-and-rows-only-some-may-change", func() {
		app := tt.repo[tlLee.Email].Dir
		tlStartTeam(t, lee, app, tlLeadSetup, tlOrg, tt.store.SSHURL(), tlLee, []string{tlFolders})
		_, line := tlInvite(t, lee, app, tlAnn.Email)
		tlJoin(t, tt.person(tlAnn), tt.repo[tlAnn.Email].Dir, tlTeamSetup, line, tlAnn, []string{tlFolders})
		tt.lore(tlLee, "sync").OK(t)
		tt.lore(tlLee, "store", "folder", "add", "--store", tlOrg, "--folder", "web").OK(t)
		for _, k := range kinds {
			r := tt.lore(tlLee, append(k[2:len(k):len(k)], "--json")...).OK(t)
			m := anID.FindStringSubmatch(r.Stdout) // the answers' shapes differ by kind
			if m == nil {
				t.Fatalf("no id in the answer: %s", r)
			}
			ids[k[0]] = m[1]
		}
		tt.lore(tlLee, "sync").OK(t)
		reads := lee.Clone(tt.app, "reads-web")
		lee.MoveClone(t, reads, filepath.Join(lee.Home, "code", "reads-web"))
		lee.LoreIn(reads, "init", "--yes").OK(t)
		lee.LoreIn(reads, "store", "add", "--name", "web", "--url", tt.store.SSHURL(), "--folder", "web", "--yes").OK(t)
		places = map[string]string{"home": lee.Home, "a repo that does not read the folder": app, "a repo that reads it": reads.Dir,
			"the store clone": filepath.Join(lee.Home, ".lore", "stores", "acme-co", "lore-team")}
	})

	w.Step("day2/a-person-who-left-removes-them-by-hand", func() {
		w.AdvanceDays(1)
		tt.lore(tlLee, "member", "remove", "--who", tlAnn.Email, "--yes").OK(t)
		tt.lore(tlLee, "sync").OK(t)
		c := tt.m[tlAnn.Email].Clone(tt.store, "store-by-hand")
		c.Git("checkout", "-q", "main")
		for kind, id := range ids {
			if kind == "moved" { // to another folder, by hand
				from := mergeRowFile(t, c, id)
				to := strings.Replace(from, string(filepath.Separator)+"web"+string(filepath.Separator), string(filepath.Separator)+"org"+string(filepath.Separator), 1)
				if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
					t.Fatal(err)
				}
				c.Git("mv", from, to)
				continue
			}
			c.Git("rm", "-q", mergeRowFile(t, c, id))
		}
		c.Git("-c", "user.name="+tlAnn.Name, "-c", "user.email="+tlAnn.Email, "commit", "-qm", "tidy")
		c.Git("push", "-q", "origin", "HEAD:main")
		tt.lore(tlLee, "sync").Says(t, "held back", ids["rule"])
	})

	w.Step("day2/each-is-found-by-id-from-everywhere", func() {
		for place, dir := range places {
			for _, k := range kinds {
				id := ids[k[0]]
				shows := [][]string{{"show", "--id", id}}
				if k[0] != "team" { // a team's show takes its handle
					shows = append(shows, []string{k[2], "show", "--id", id})
				}
				for _, args := range shows {
					r := lee.Lore(dir, args...)
					if r.Code != 0 {
						t.Errorf("from %s: lore %s: %s", place, strings.Join(args, " "), r)
						continue
					}
					r.Says(t, k[1], "the removal is held back in", "by "+tlAnn.Email)
				}
			}
			lee.Lore(dir, "rule", "edit", "--id", ids["rule"], "--body", "log nothing", "--yes").Refused(t).
				Says(t, "held back in this store", "by "+tlAnn.Email, "to put the file back").Never(t, "E_STALE", "E_NOT_FOUND")
		}
		lee.Lore(lee.Home, "comment", "add", "--on-id", ids["hotfix"], "--body", "still open", "--yes").OK(t)
		lee.Lore(tt.repo[tlLee.Email].Dir, "comment", "list", "--on-id", ids["hotfix"]).OK(t).Says(t, "still open")
	})

	w.Step("day3/the-admin-puts-one-back", func() {
		w.AdvanceDays(1)
		r := lee.Lore(lee.Home, "rule", "show", "--id", ids["rule"]).OK(t)
		_, line, ok := strings.Cut(r.Stderr, "to put the file back: `")
		line, _, _ = strings.Cut(line, " && lore sync`")
		if !ok {
			t.Fatalf("no commands to put the file back: %s", r)
		}
		for _, c := range strings.Split(line, " && ") {
			args := strings.Fields(c)
			cmd := exec.Command(args[0], args[1:]...) // as printed, on Lee's machine: its git identity, its lore for the commit hook
			cmd.Env = lee.Environ()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v: %s", c, err, out)
			}
		}
		tt.lore(tlLee, "sync").OK(t)
		lee.Lore(lee.Home, "rule", "show", "--id", ids["rule"]).OK(t).Says(t, "never log card numbers").Never(t, "held back")
		lee.Lore(lee.Home, "rule", "edit", "--id", ids["rule"], "--body", "never log card data", "--yes").OK(t)
	})
}
