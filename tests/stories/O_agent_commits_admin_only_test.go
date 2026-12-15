//go:build stories && !windows

package stories

// O_agent_commits_admin_only_test.go — devco D-1092 (bug hunt H-356,
// owner 2026-12-15) on the owner-shaped machine (story O). The team
// store's history holds commits an older lore signed as an agent
// ("<person> via codex" <agent.auto/…@lore.invalid>) or with a Lore-Agent
// trailer. Only an org admin may rewrite that history, so:
//
//	member mo  doctor / fix  ─▶ a note: "an admin of <org> can clean this
//	                            up; nothing for you to do" (not DEGRADED
//	                            for it), no repair line, and the rewrite
//	                            itself is refused to them
//	admin ada  doctor        ─▶ the warning and ONE command:
//	                            lore store compact --store <s> --agent-commits --dry-run
//	           dry run       ─▶ the refs and counts, nothing changed
//	           real run      ─▶ the org floor first, then the history
//	                            signed as its people (a forced push)
//	member mo  sync          ─▶ re-does the rewrite from its own copy and
//	                            adopts it; doctor is clean for both
//
// Before the fix every member's doctor (and the upgrade's lore fix)
// warned with a filter-repo + force-push line only an admin can run.

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// oAcReport is the part of `lore doctor --json` the story reads.
type oAcReport struct {
	Warnings []string `json:"warnings"`
	Notes    []string `json:"notes"`
}

// oAcDoctor runs doctor --json and returns its warnings and notes that
// name the agent_commits check.
func oAcDoctor(t *testing.T, r teamharness.Result) (warnings, notes []string) {
	t.Helper()
	var rep oAcReport
	if err := json.Unmarshal([]byte(r.Stdout), &rep); err != nil {
		t.Fatalf("lore doctor --json: %v\n%s", err, r)
	}
	for _, w := range rep.Warnings {
		if strings.Contains(w, "agent_commits") {
			warnings = append(warnings, w)
		}
	}
	for _, n := range rep.Notes {
		if strings.Contains(n, "agent_commits") {
			notes = append(notes, n)
		}
	}
	return warnings, notes
}

// oAcMainRow is the dry run's row for the store branch: its commits, 2
// agent-signed, how many get new ids.
var oAcMainRow = regexp.MustCompile(`(?m)^\s+refs/heads/main\s+\d+\s+2\s+\d+\s*$`)

// oAcMainAfter is the real run's row for the store branch: commits,
// agent-signed and re-made before -> after, no agent-signed commit left.
var oAcMainAfter = regexp.MustCompile(`(?m)^\s+refs/heads/main\s+\d+\s+2\s+\d+\s+->\s+\d+\s+0\s*$`)

// oAcPrinted is the command doctor printed for the admin.
var oAcPrinted = regexp.MustCompile(`lore store compact --store (\S+) --agent-commits --dry-run`)

func TestStoryOAgentCommitsAdminOnly(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	web := s.Seed(s.Remote("github.com/"+oOwner+"/web"), func(dir string) { PlainRepo(t, dir) })
	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	ada.LoreIn(pc, "member", "add", "--email", oMemOrg.Email, "--name", oMemOrg.Name, "--role", "member", "--yes").OK(t)
	ada.LoreIn(pc, "sync").OK(t)
	mo := s.OwnerShaped(OwnerShape{Personal: oMemPersonal, Org: oMemOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	mwc := mo.CloneTo(web, mo.OrgDir("web"))
	oJoinSteps(t, mo, mwc.Dir, oOrg, oMemOrg)
	oJoin(t, mo, mwc.Dir, oOrg, "git@"+oAlias+":"+oOwner+"/lore-team.git").OK(t)
	mo.Lore(mwc.Dir, "org", "link", "--org", oOrg, "--project", "web", "--yes").OK(t)
	ada.Lore(pc.Dir, "org", "link", "--org", oOrg, "--project", "platform", "--yes").OK(t)
	ada.Lore(pc.Dir, "memory", "add", "--body", "widget history note", "--to", oOrg+"/org").OK(t)
	ada.LoreIn(pc, "sync").OK(t)

	// what an older lore left on the remote: one commit signed as the
	// admin's agent, one signed as the admin with a Lore-Agent trailer
	// (both change no file, so the roster replay holds nothing back)
	tree := oCaGit(t, team, nil, "", "rev-parse", "main^{tree}")
	agent := []string{"GIT_AUTHOR_NAME=" + oAdminOrg.Name + " via codex", "GIT_AUTHOR_EMAIL=agent.auto/codex/0a1b2c@lore.invalid",
		"GIT_COMMITTER_NAME=" + oAdminOrg.Name + " via codex", "GIT_COMMITTER_EMAIL=agent.auto/codex/0a1b2c@lore.invalid"}
	c1 := oCaGit(t, team, agent, "", "commit-tree", tree, "-p", "main", "-m", "lore: memory add")
	person := []string{"GIT_AUTHOR_NAME=" + oAdminOrg.Name, "GIT_AUTHOR_EMAIL=" + oAdminOrg.Email, "GIT_COMMITTER_NAME=" + oAdminOrg.Name, "GIT_COMMITTER_EMAIL=" + oAdminOrg.Email}
	c2 := oCaGit(t, team, person, "", "commit-tree", tree, "-p", c1, "-m", "lore: memory edit\n\nLore-Agent: codex")
	oCaGit(t, team, nil, "", "update-ref", "refs/heads/main", c2)
	ada.LoreIn(pc, "sync").OK(t)
	mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)

	s.Step("D-1092/member-sees-a-note-not-a-warning", func() {
		dr := mo.Lore(mwc.Dir, "doctor", "--json")
		warn, notes := oAcDoctor(t, dr)
		if len(notes) == 0 {
			t.Logf("member doctor:\n%s", dr)
		}
		if len(warn) != 0 {
			t.Fatalf("a member's doctor warns about history only an admin can rewrite: %v", warn)
		}
		if len(notes) != 1 || !strings.Contains(notes[0], "an admin of "+oOrg+" can clean this up; nothing for you to do") {
			t.Fatalf("a member's doctor notes = %v, want one agent_commits note naming the admin of %s", notes, oOrg)
		}
		mo.Lore(mwc.Dir, "doctor").Never(t, "filter-repo", "push --force", "--agent-commits")
		// the upgrade runs lore fix: it says the same for the member
		mo.Lore(mwc.Dir, "fix").Never(t, "filter-repo", "push --force", "--agent-commits")
	})

	var storeName string
	s.Step("D-1092/admin-sees-one-command", func() {
		dr := ada.Lore(pc.Dir, "doctor", "--json")
		warn, notes := oAcDoctor(t, dr)
		if len(warn) != 1 || len(notes) != 0 {
			t.Logf("admin doctor:\n%s", dr)
			t.Fatalf("the admin's doctor: warnings %v notes %v, want one agent_commits warning", warn, notes)
		}
		r := ada.Lore(pc.Dir, "doctor").Never(t, "filter-repo")
		m := oAcPrinted.FindStringSubmatch(r.Out())
		if m == nil {
			t.Fatalf("the admin's doctor names no `lore store compact --agent-commits` command:\n%s", r)
		}
		storeName = m[1]
	})

	s.Step("D-1092/member-may-not-rewrite", func() {
		mo.Lore(mwc.Dir, "store", "compact", "--store", storeName, "--agent-commits", "--dry-run").Refused(t, "only an admin", "lore store compact --store "+storeName+" --agent-commits")
	})

	s.Step("D-1092/dry-run-lists-and-changes-nothing", func() {
		before := oCaGit(t, team, nil, "", "rev-parse", "main")
		r := ada.Lore(pc.Dir, "store", "compact", "--store", storeName, "--agent-commits", "--dry-run").
			Says(t, "would sign the agent commits of "+storeName, "2 agent-signed commit(s)", "min_lore_version", "--agent-commits")
		if !oAcMainRow.MatchString(r.Out()) {
			t.Fatalf("the dry run lists no refs/heads/main row with 2 agent-signed commits:\n%s", r)
		}
		if after := oCaGit(t, team, nil, "", "rev-parse", "main"); after != before {
			t.Fatalf("the dry run moved the remote: %s -> %s", before, after)
		}
	})

	s.Step("D-1092/real-run-signs-the-history", func() {
		ada.Lore(pc.Dir, "store", "compact", "--store", storeName, "--agent-commits", "--yes").
			Refused(t, "min_lore_version", "--value 0.1.93", "--agent-commits")
		ada.Lore(pc.Dir, "org", "config", "set", "--org", oOrg, "--key", "min_lore_version", "--value", "0.1.93", "--push", "--yes").OK(t)
		r := ada.Lore(pc.Dir, "store", "compact", "--store", storeName, "--agent-commits", "--yes").Says(t, "signed the agent commits of "+storeName)
		if !oAcMainAfter.MatchString(r.Out()) {
			t.Fatalf("the run prints no before -> after row for refs/heads/main ending at 0 agent-signed:\n%s", r)
		}
		log := oCaGit(t, team, nil, "", "log", "--format=%an <%ae> %cn <%ce>%n%B", "main")
		for _, bad := range []string{" via ", "@lore.invalid", "Lore-Agent:"} {
			if strings.Contains(log, bad) {
				t.Fatalf("the remote history still has %q after the re-signing:\n%s", bad, log)
			}
		}
		if !strings.Contains(log, oAdminOrg.Name+" <"+oAdminOrg.Email+">") {
			t.Fatalf("the re-signed commits do not name the admin:\n%s", log)
		}
	})

	s.Step("D-1092/member-adopts-and-both-are-clean", func() {
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)
		for _, who := range []struct {
			m   *OwnerMachine
			dir string
		}{{ada, pc.Dir}, {mo, mwc.Dir}} {
			warn, notes := oAcDoctor(t, who.m.Lore(who.dir, "doctor", "--json"))
			if len(warn)+len(notes) != 0 {
				t.Fatalf("doctor after the re-signing: warnings %v notes %v", warn, notes)
			}
		}
		moStore := filepath.Join(mo.Home, ".lore", "stores", oOwner, "lore-team") // mo's clone of the team store
		if got, want := s.Git(moStore, "rev-parse", "HEAD"), oCaGit(t, team, nil, "", "rev-parse", "main"); got != want {
			t.Fatalf("the member's clone did not adopt the re-signed history: HEAD %s, remote %s", got, want)
		}
	})
}
