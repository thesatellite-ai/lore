//go:build stories && !windows

package stories

// WU_teambatch_test.go — a team member's batch into the folder of his
// team (devco:D-1038, owner urgent 2026-12-01). Mo is on @web. His batch
// into acme/web holds new rules and notes, an edit of a should rule, an
// edit of an existing must rule of web and an edit of a must rule of
// acme/org. Before the fix the dry run passed, and the real apply refused
// the whole batch naming one of his ADDS and telling him to join the team
// he is on.
//
//	dry run == apply   both refuse, nothing written, with the same list
//	the list           every row he may not change and why (a must rule of
//	                   the org folder), never an add he may make, never
//	                   "join @web"; his edit of web's existing must rule is
//	                   his since devco:D-1039 (web is his team's folder)
//	--skip-refused     applies the lines he may write, writes the refused
//	                   lines to <file>.refused.jsonl for an admin, whose
//	                   apply of that file works as printed

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/journeys"
)

func TestStoryWUTeamBatch(t *testing.T) {
	t.Parallel()
	s := &Story{World: journeys.NewWorld(t), ID: "WU"}
	store := s.Remote(wStoreSlug)
	app := s.Seed(s.Remote(wAppSlug), func(dir string) { PlainRepo(t, dir) })
	web := s.Seed(s.Remote(wWebSlug), func(dir string) { PlainRepo(t, dir) })
	m := s.Persona(wAdmin.Name, wAdmin.Email).Laptop()
	journeys.GitHubLogin(t, s.World, m, wAdmin.Login)
	pc := m.Clone(app, "platform")
	m.MoveClone(t, pc, filepath.Join(m.Home, "code", "platform"))
	journeys.StartTeam(t, m, pc.Dir, wSetup, wOrg, store.SSHURL(), wAdmin, []string{wFolders})
	m.Lore(pc.Dir, "member", "add", "--email", wubMember.Email, "--name", wubMember.Name, "--handle", "mo", "--role", "member", "--yes").OK(t)
	m.Lore(m.Home, "org", "config", "set", "--org", wOrg, "--key", "own", "--add", "github.com/acme-co/*", "--yes").OK(t)
	m.Lore(pc.Dir, "store", "folder", "add", "team", wubFolder).OK(t)
	m.Lore(pc.Dir, "team", "add", "--handle", "@"+wubFolder, "--members", "mo").OK(t)
	wc := m.Clone(web, "web")
	m.MoveClone(t, wc, filepath.Join(m.Home, "code", "web"))
	m.Lore(wc.Dir, "org", "link", "--org", wOrg, "--project", wubFolder, "--own", "--yes").OK(t)
	inWeb := wOrg + "/" + wubFolder
	m.Lore(wc.Dir, "rule", "add", "--to", wOrg+"/org", "--severity", "must", "--body", "every service logs in UTC", "--yes").OK(t)
	orgMust := wubRuleIn(t, m, wc.Dir, wOrg+"/org")
	m.Lore(wc.Dir, "rule", "add", "--to", inWeb, "--severity", "must", "--body", "the web app ships behind a flag", "--yes").OK(t)
	webMust := wubRuleIn(t, m, wc.Dir, inWeb)
	m.Lore(wc.Dir, "rule", "add", "--to", inWeb, "--severity", "should", "--body", "prefer small components", "--yes").OK(t)
	webShould := ""
	for _, id := range wubRuleID.FindAllString(m.Lore(wc.Dir, "rule", "list", "--store", inWeb).OK(t).Out(), -1) {
		if id != webMust {
			webShould = id
		}
	}
	if webShould == "" {
		t.Fatal("no should rule in " + inWeb)
	}
	m.Lore(wc.Dir, "sync").OK(t)
	mo := s.Persona(wubMember.Name, wubMember.Email).Laptop()
	journeys.GitHubLogin(t, s.World, mo, wubMember.Login)
	mc := fCodeClone(s, mo, web, "web")
	journeys.Join(t, mo, mc.Dir, wubJoin, store.SSHURL(), wubMember, []string{wFolders})

	file := filepath.Join(mo.Home, "web-notes.jsonl")
	lines := []string{
		`{"op": "rule add", "input": {"to": "` + inWeb + `", "severity": "should", "body": "web forms validate on blur"}}`,
		`{"op": "memory add", "input": {"to": "` + inWeb + `", "body": "the web build caches node modules"}}`,
		`{"op": "rule edit", "input": {"id": "` + webShould + `", "body": "prefer small, typed components"}}`,
		`{"op": "rule edit", "input": {"id": "` + webMust + `", "body": "the web app ships behind a flag, always"}}`,
		`{"op": "rule edit", "input": {"id": "` + orgMust + `", "body": "every service logs in UTC, always"}}`,
		`{"op": "rule add", "input": {"to": "` + inWeb + `", "severity": "must", "body": "web pages load under two seconds"}}`,
	}
	if err := os.WriteFile(file, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	refusedFile := filepath.Join(mo.Home, "web-notes.refused.jsonl")
	// what the refusal names: each row he may not change, with why
	listed := []string{"E_REFUSED", "nothing was written", "line 5", orgMust, "must rule", "--skip-refused"}
	// what it must never say: an add he may make, or join a team he is on
	never := []string{"lore team member add", "lore team add", "add rul_", "to the company folder " + inWeb + " (a member adds"}

	s.Step("D-1038/dry-run-refuses-like-the-apply", func() {
		dry := mo.Lore(mc.Dir, "batch", "apply", "--file", file, "--dry-run").Refused(t, listed...).Never(t, never...)
		real := mo.Lore(mc.Dir, "batch", "apply", "--file", file).Refused(t, listed...).Never(t, never...)
		for _, r := range []string{dry.Out(), real.Out()} {
			if strings.Contains(r, "line 1 ") || strings.Contains(r, "line 2 ") || strings.Contains(r, "line 3 ") || strings.Contains(r, "line 4 ") || strings.Contains(r, webMust) || strings.Contains(r, "line 6 ") {
				t.Fatalf("devco:D-1038: the refusal names a line Mo may write:\n%s", r)
			}
		}
		mo.Lore(mc.Dir, "rule", "list", "--store", inWeb).OK(t).Never(t, "web forms validate on blur", "web pages load under two seconds")
		if _, err := os.Stat(refusedFile); err == nil {
			t.Fatalf("devco:D-1038: a refused apply wrote %s", refusedFile)
		}
	})

	s.Step("D-1038/skip-refused-applies-his-lines", func() {
		mo.Lore(mc.Dir, "batch", "apply", "--file", file, "--skip-refused", "--dry-run").OK(t).Says(t, "5 line(s)", "line 5", "nothing written")
		r := mo.Lore(mc.Dir, "batch", "apply", "--file", file, "--skip-refused").OK(t).Says(t, "applied 5 line(s)", "line 5", orgMust, refusedFile)
		r.Never(t, never...)
		r.Never(t, webMust)
		mo.Lore(mc.Dir, "rule", "list", "--store", inWeb).OK(t).Says(t, "web forms validate on blur", "web pages load under two seconds", "prefer small, typed components")
		mo.Lore(mc.Dir, "memory", "list", "--store", inWeb).OK(t).Says(t, "the web build caches node modules")
		raw, err := os.ReadFile(refusedFile)
		if err != nil {
			t.Fatalf("devco:D-1038: no refused file: %v\n%s", err, r)
		}
		if got := strings.Split(strings.TrimSpace(string(raw)), "\n"); len(got) != 1 || got[0] != lines[4] {
			t.Fatalf("devco:D-1038: refused file holds %q, want line 5", got)
		}
		// the admin applies the refused lines as printed
		mo.Lore(mc.Dir, "sync").OK(t)
		m.Lore(wc.Dir, "sync").OK(t)
		m.Lore(wc.Dir, "batch", "apply", "--file", refusedFile).OK(t).Says(t, "applied 1 line(s)")
		m.Lore(wc.Dir, "rule", "show", "--id", webMust).OK(t).Says(t, "ships behind a flag, always")
		m.Lore(wc.Dir, "rule", "show", "--id", orgMust).OK(t).Says(t, "logs in UTC, always")
	})
}
