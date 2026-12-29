//go:build stories && !windows

package stories

// WT_worktrees_test.go — public issue #96 (page WT-worktrees.md): the
// worktrees of one clone sit in folders of different orgs, and every commit
// flipped lore.clientrepo in the git config they share.
//
//	day1: StartTeam (setup covers ~/code/**), clone tools in ~/elsewhere
//	      (no org), lore init, commit; worktree at ~/code/tools-wt (acme)
//	#96:  commit in the worktree sets the mark; commits in the main
//	      checkout and the worktree, in turn, change and say nothing more
//	      → doctor names both worktrees → the worktree removed, the mark goes

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/journeys"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestStoryWTWorktreesOfTwoOrgs(t *testing.T) {
	s := &Story{World: journeys.NewWorld(t), ID: "WT"}
	store := s.Remote(wStoreSlug)
	app := s.Seed(s.Remote(wAppSlug), func(dir string) { PlainRepo(t, dir) })
	tools := s.Seed(s.Remote("github.com/widgets/tools"), func(dir string) { PlainRepo(t, dir) })
	m := s.Persona(wAdmin.Name, wAdmin.Email).Laptop()
	journeys.GitHubLogin(t, s.World, m, wAdmin.Login)
	pc := m.Clone(app, "platform")
	m.MoveClone(t, pc, filepath.Join(m.Home, "code", "platform"))
	journeys.StartTeam(t, m, pc.Dir, wSetup, wOrg, store.SSHURL(), wAdmin, []string{wFolders})

	tc := m.Clone(tools, "tools")
	m.MoveClone(t, tc, filepath.Join(m.Home, "elsewhere", "tools"))
	wt := filepath.Join(m.Home, "code", "tools-wt")
	mark := func() string {
		return strings.TrimSpace(tc.TryGit("config", "--local", "--get", "lore.clientrepo").Stdout)
	}
	commit := func(dir, msg string) teamharness.Result {
		t.Helper()
		r := tc.TryGit("-C", dir, "commit", "-q", "--allow-empty", "-m", msg)
		if r.Code != 0 {
			t.Fatalf("commit in %s: exit %d\n%s%s", dir, r.Code, r.Stdout, r.Stderr)
		}
		return r
	}

	s.Step("96/no-org-in-the-main-checkout", func() {
		m.LoreIn(tc, "init", "--yes").OK(t)
		tc.Git("add", "-A")
		commit(tc.Dir, "lore setup").Never(t, "lore.clientrepo")
		if got := mark(); got != "" {
			t.Fatalf("lore.clientrepo = %q before any client worktree", got)
		}
	})

	s.Step("96/one-answer-whoever-commits", func() {
		tc.Git("worktree", "add", "-q", "-b", "side", wt)
		commit(wt, "side 1").Says(t, "set lore.clientrepo=true")
		for _, dir := range []string{tc.Dir, wt, tc.Dir, wt} {
			commit(dir, "in turn").Never(t, "lore.clientrepo")
			if got := mark(); got != "true" {
				t.Fatalf("lore.clientrepo = %q after a commit in %s, want true", got, dir)
			}
		}
	})

	s.Step("96/doctor-names-both", func() {
		for _, dir := range []string{tc.Dir, wt} {
			m.Lore(dir, "doctor").Says(t, "worktrees of this clone resolve to different orgs", "(no org)", "("+wOrg+")")
		}
	})

	s.Step("96/the-mark-goes-with-the-worktree", func() {
		tc.Git("worktree", "remove", "--force", wt)
		commit(tc.Dir, "alone").Says(t, "removed lore.clientrepo")
		if got := mark(); got != "" {
			t.Fatalf("lore.clientrepo = %q with no client worktree left", got)
		}
		if got := tc.TryGit("config", "--local", "--get-regexp", "^lore[.]clientrepo"); got.Code == 0 {
			t.Fatalf("left in the git config: %q", got.Stdout)
		}
		m.LoreIn(tc, "doctor").Never(t, "worktrees of this clone")
	})
}
