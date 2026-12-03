//go:build stories && !windows

package stories

// EV_everywhere_test.go — story EV, devco:D-1070 (bug hunt H-333, owner
// accepted): one task view over every store of the machine, from any
// folder.
//
//	day1: Ada runs two orgs on one laptop (acme: ~/code/**, widgets:
//	      ~/widgets/**) and keeps a personal store; one task in each place,
//	      an acme task for the @frontend team
//	everywhere-from-home: `task list --everywhere` from the home folder
//	      lists all three, each line naming its place; --json has a place
//	      per row
//	everywhere-from-repo: the same answer inside a code repo of one org
//	filters: --assignee by @handle, email and act_ id; a team handle lists
//	      the team's tasks; --mine works from the home folder
//	unreadable: a store whose clone is gone and whose remote cannot be
//	      reached is named on one line and skipped; the others are listed
//	search: `search --everywhere` finds a row of each place

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/tests/journeys"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// evMachine is story EV's laptop: two org setups (acme, widgets), each
// with a code repo clone, and a personal store.
type evMachine struct {
	s            *Story
	m            *journeys.Machine
	pc, tc       *teamharness.Clone
	widgetsStore *teamharness.Remote
	app          *teamharness.Remote
}

// newEVMachine sets the laptop up (day 1 of the story).
func newEVMachine(t *testing.T) evMachine {
	s := New(t, "EV")
	acmeStore := s.Remote(wStoreSlug)
	app := s.Seed(s.Remote(wAppSlug), func(dir string) { PlainRepo(t, dir) })
	m := s.Persona(wAdmin.Name, wAdmin.Email).Laptop()
	journeys.GitHubLogin(t, s.World, m, wAdmin.Login)
	pc := m.Clone(app, "platform")
	m.MoveClone(t, pc, filepath.Join(m.Home, "code", "platform"))
	journeys.StartTeam(t, m, pc.Dir, wSetup, wOrg, acmeStore.SSHURL(), wAdmin, []string{wFolders})

	widgetsStore := s.Remote("github.com/widgets-co/lore-team")
	tools := s.Seed(s.Remote("github.com/widgets-co/tools"), func(dir string) { PlainRepo(t, dir) })
	tc := m.Clone(tools, "tools")
	m.MoveClone(t, tc, filepath.Join(m.Home, "widgets", "tools"))
	ada2 := journeys.Person{Name: wAdmin.Name, Email: "ada@widgets.example.test", Login: wAdmin.Login}
	journeys.StartTeam(t, m, tc.Dir, "widgets-admin", "widgets", widgetsStore.SSHURL(), ada2, []string{"~/widgets/**"})

	mine := s.Remote("github.com/ada-gh/notes-me")
	m.Lore(m.Home, "store", "init", "--name", "me", "--url", mine.SSHURL(), "--yes").OK(t)
	return evMachine{s: s, m: m, pc: pc, tc: tc, widgetsStore: widgetsStore, app: app}
}

func TestStoryEVEverywhere(t *testing.T) {
	ev := newEVMachine(t)
	s, m, pc, tc, widgetsStore, app := ev.s, ev.m, ev.pc, ev.tc, ev.widgetsStore, ev.app
	const (
		acmeTask    = "acme renew the edge certificate"
		teamTask    = "acme fix the login page layout"
		widgetsTask = "widgets ship the price feed"
		meTask      = "me book the dentist"
	)
	m.Lore(m.Home, "team", "add", "--handle", "@frontend", "--members", wAdmin.Email, "--setup", wSetup, "--yes").OK(t)
	m.Lore(m.Home, "task", "add", "--title", acmeTask, "--to", wOrg+"/org", "--assign", "@ada", "--setup", wSetup, "--yes").OK(t)
	m.Lore(m.Home, "task", "add", "--title", teamTask, "--to", wOrg+"/org", "--assign", "@frontend", "--setup", wSetup, "--yes").OK(t)
	m.Lore(m.Home, "task", "add", "--title", widgetsTask, "--to", "widgets/org", "--setup", "widgets-admin", "--yes").OK(t)
	m.Lore(m.Home, "task", "add", "--title", meTask, "--to", "me", "--yes").OK(t)

	s.Step("D-1070/everywhere-from-home-and-repo", func() {
		for _, dir := range []string{m.Home, pc.Dir, tc.Dir} {
			r := m.Lore(dir, "task", "list", "--everywhere").OK(t)
			r.Says(t, acmeTask, teamTask, widgetsTask, meTask, "[acme/org]", "[widgets/org]", "[me").Never(t, "skipped", "E_NOT_A_STORE")
			var out struct {
				Data []struct {
					Title string `json:"title"`
					Place string `json:"place"`
				} `json:"data"`
			}
			raw := m.Lore(dir, "task", "list", "--everywhere", "--json").OK(t).Stdout
			if err := json.Unmarshal([]byte(raw), &out); err != nil {
				t.Fatalf("task list --everywhere --json in %s: %v\n%s", dir, err, raw)
			}
			places := map[string]string{}
			for _, d := range out.Data {
				places[d.Title] = d.Place
			}
			if places[acmeTask] != "acme/org" || places[widgetsTask] != "widgets/org" || !strings.HasPrefix(places[meTask], "me") {
				t.Errorf("--json places in %s = %v, want acme/org, widgets/org, me…", dir, places)
			}
		}
	})

	s.Step("D-1070/filters-by-handle-email-actor-and-team", func() {
		for _, who := range []string{"@ada", wAdmin.Email} {
			m.Lore(m.Home, "task", "list", "--everywhere", "--assignee", who).OK(t).Says(t, acmeTask).Never(t, widgetsTask, meTask, teamTask)
		}
		m.Lore(m.Home, "task", "list", "--everywhere", "--assignee", "@frontend").OK(t).Says(t, teamTask).Never(t, acmeTask, widgetsTask, meTask)
		var shown struct {
			Data struct {
				Assignees []string `json:"assignees"`
			} `json:"data"`
		}
		var listed struct {
			Data []struct {
				ID    string `json:"id"`
				Title string `json:"title"`
			} `json:"data"`
		}
		raw := m.Lore(m.Home, "task", "list", "--everywhere", "--assignee", "@ada", "--json").OK(t).Stdout
		if err := json.Unmarshal([]byte(raw), &listed); err != nil || len(listed.Data) != 1 {
			t.Fatalf("--assignee @handle --json: %v\n%s", err, raw)
		}
		raw = m.Lore(m.Home, "task", "show", "--id", listed.Data[0].ID, "--setup", wSetup, "--json").OK(t).Stdout
		if err := json.Unmarshal([]byte(raw), &shown); err != nil || len(shown.Data.Assignees) == 0 {
			t.Fatalf("task show --json: %v\n%s", err, raw)
		}
		m.Lore(m.Home, "task", "list", "--everywhere", "--assignee", shown.Data.Assignees[0]).OK(t).Says(t, acmeTask).Never(t, widgetsTask, meTask)
		m.Lore(m.Home, "task", "list", "--everywhere", "--mine").OK(t).Says(t, acmeTask, teamTask).Never(t, "E_NOT_A_STORE")
	})

	s.Step("D-1070/narrowed-everywhere-is-refused", func() {
		m.Lore(m.Home, "task", "list", "--everywhere", "--store", "me").Fails(t, 20, "--everywhere reads every store", "drop --store me")
	})

	s.Step("D-1070/search-everywhere", func() {
		m.Lore(pc.Dir, "search", "--query", "ship OR dentist OR certificate", "--everywhere").OK(t).Says(t, widgetsTask, meTask, acmeTask)
	})

	s.Step("D-1070/inbox-everywhere", func() {
		// the inbox reads each org setup's stores from any folder; each
		// item names its place
		for _, dir := range []string{m.Home, tc.Dir} {
			m.Lore(dir, "inbox", "--everywhere").OK(t).Says(t, acmeTask+" (lead)  [acme]", teamTask+" (team @frontend)  [acme]").Never(t, "E_UNSUPPORTED", "skipped")
		}
	})

	s.Step("D-1070/audience-restricted-rows-not-shown", func() {
		// an admins-only second store of acme: Ada lists its task
		// everywhere, a member's --everywhere never shows it
		const opsTask = "acme ops rotate the vpn key"
		ops := s.Remote("github.com/acme-co/lore-ops")
		scratch := s.Seed(s.Remote("github.com/acme-co/scratch"), func(dir string) { PlainRepo(t, dir) })
		sc := m.Clone(scratch, "scratch")
		m.MoveClone(t, sc, filepath.Join(m.Home, "code", "scratch"))
		m.LoreIn(sc, "store", "init", "--name", "ops", "--url", ops.SSHURL(), "--yes").OK(t)
		m.LoreIn(pc, "org", "store", "add", "--org", wOrg, "--url", ops.SSHURL(), "--audience", "admins", "--push", "--yes").OK(t)
		m.LoreIn(pc, "store", "folder", "add", "--store", "lore-ops", "--folder", "vault").OK(t)
		m.LoreIn(pc, "task", "add", "--to", "lore-ops/vault", "--title", opsTask, "--yes").OK(t)
		m.Lore(m.Home, "task", "list", "--everywhere").OK(t).Says(t, opsTask, acmeTask)

		mo := journeys.Person{Name: "Mo Member", Email: "mo@example.test", Login: "mo-gh"}
		_, line := journeys.Invite(t, m, pc.Dir, mo.Email)
		mm := s.Persona(mo.Name, mo.Email).Laptop()
		journeys.GitHubLogin(t, s.World, mm, mo.Login)
		mc := mm.Clone(app, "platform")
		mm.MoveClone(t, mc, filepath.Join(mm.Home, "code", "platform"))
		journeys.Join(t, mm, mc.Dir, "acme-member", line, mo, []string{wFolders})
		for _, dir := range []string{mm.Home, mc.Dir} {
			mm.Lore(dir, "task", "list", "--everywhere").OK(t).Says(t, acmeTask, teamTask).Never(t, opsTask, widgetsTask, meTask)
			mm.Lore(dir, "search", "--query", "vpn OR certificate", "--everywhere").OK(t).Says(t, acmeTask).Never(t, opsTask)
		}
	})

	s.Step("D-1070/unreadable-store-named-and-skipped", func() {
		clone := filepath.Join(m.Home, ".lore", "stores", "widgets-co")
		if _, err := os.Stat(clone); err != nil {
			t.Fatalf("no widgets clone at %s: %v", clone, err)
		}
		if err := os.Rename(clone, clone+".away"); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(widgetsStore.Dir); err != nil {
			t.Fatal(err)
		}
		r := m.Lore(m.Home, "task", "list", "--everywhere").OK(t)
		r.Says(t, acmeTask, meTask, "skipped widgets (setup widgets-admin): ").Never(t, widgetsTask)
		raw := m.Lore(m.Home, "task", "list", "--everywhere", "--json").OK(t).Stdout
		var got struct {
			Skipped []struct {
				Place string `json:"place"`
				Setup string `json:"setup"`
				Code  string `json:"code"`
			} `json:"skipped"`
		}
		if err := json.Unmarshal([]byte(raw), &got); err != nil || len(got.Skipped) != 1 || got.Skipped[0].Place != "widgets" || got.Skipped[0].Setup != "widgets-admin" || got.Skipped[0].Code != "E_STORE_UNREACHABLE" {
			t.Errorf("--json does not name the skipped place (%v): %s", err, raw)
		}
	})
}

// TestStoryEVEverywhereSpeed times task list --everywhere over three
// places of evTasksPerPlace tasks each, warm, against the per-place reads
// (devco:D-1070 asked for under about a second). It runs only with
// LORE_EV_BENCH=1: it imports thousands of tasks.
func TestStoryEVEverywhereSpeed(t *testing.T) {
	if os.Getenv("LORE_EV_BENCH") == "" {
		t.Skip("set LORE_EV_BENCH=1 to time --everywhere over thousands of tasks")
	}
	ev := newEVMachine(t)
	m := ev.m
	csv := filepath.Join(t.TempDir(), "tasks.csv")
	for _, place := range []struct{ to, setup string }{{wOrg + "/org", wSetup}, {"widgets/org", "widgets-admin"}, {"me", ""}} {
		var b strings.Builder
		b.WriteString("title\n")
		for i := range evTasksPerPlace {
			fmt.Fprintf(&b, "%s task number %d\n", place.to, i)
		}
		if err := os.WriteFile(csv, []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		args := []string{"task", "import", "--file", csv, "--to", place.to, "--yes"}
		if place.setup != "" {
			args = append(args, "--setup", place.setup)
		}
		m.Lore(m.Home, args...).OK(t)
	}
	timed := func(args ...string) time.Duration {
		m.Lore(m.Home, args...).OK(t) // warm the caches
		start := time.Now()
		r := m.Lore(m.Home, args...).OK(t)
		took := time.Since(start)
		t.Logf("%s: %s, %d lines", strings.Join(args, " "), took.Round(time.Millisecond), strings.Count(r.Stdout, "\n"))
		return took
	}
	timed("task", "list", "--setup", wSetup)
	timed("task", "list", "--setup", "widgets-admin")
	timed("task", "list", "--store", "me")
	timed("task", "list", "--everywhere")
	timed("task", "list", "--everywhere", "--json")
}

// evTasksPerPlace is how many tasks each place holds in the speed test.
const evTasksPerPlace = 3000
