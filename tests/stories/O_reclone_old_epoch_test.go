//go:build stories && !windows

package stories

// O_reclone_old_epoch_test.go — devco D-1108 (bug hunt H-372) on the
// owner-shaped machine (story O). The admin re-signs the team store's
// agent commits (epoch 0 ─▶ 1) while a member's clone still stands on
// epoch 0 with two writes waiting to be pushed:
//
//	member mo  store reclone     ─▶ fetches, finds the new epoch, replays
//	                                the two waiting writes onto it (as a
//	                                sync does), pushes them, then makes
//	                                the new clone
//	admin ada  memory list       ─▶ both writes are on the remote
//
// Before the fix the reclone refused ("push them first"), and once the
// clone had fetched the new history it counted every commit of the old
// one as one "the remote does not have" (thousands in the reported store),
// although the remote holds each one re-made or archived (that count is
// adapters/backend/git TestLocalOnlyWorkAfterAnEpochD1108).

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestStoryORecloneOldEpoch(t *testing.T) {
	s := New(t, "O")
	team := s.Remote("github.com/" + oOwner + "/lore-team")
	platform := s.Seed(s.Remote("github.com/"+oOwner+"/platform"), func(dir string) { PlainRepo(t, dir) })
	web := s.Seed(s.Remote("github.com/"+oOwner+"/web"), func(dir string) { PlainRepo(t, dir) })
	ada := s.OwnerShaped(OwnerShape{Personal: oAdminPersonal, Org: oAdminOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	pc := ada.CloneTo(platform, ada.OrgDir("platform"))
	oSetupFlow(t, ada, pc.Dir, oSetup, "admin", oAdminOrg, oAlias,
		map[string]any{"org": oOrg, "store_url": team.SSHURL()}, []string{"~/code/" + oOrg + "/**"})
	ada.LoreIn(pc, "member", "add", "--email", oMemOrg.Email, "--name", oMemOrg.Name, "--role", "admin", "--yes").OK(t)
	ada.LoreIn(pc, "sync").OK(t)
	mo := s.OwnerShaped(OwnerShape{Personal: oMemPersonal, Org: oMemOrg, OrgFolder: oOrg, Alias: oAlias, OrgOwners: []string{oOwner}})
	mwc := mo.CloneTo(web, mo.OrgDir("web"))
	oJoinSteps(t, mo, mwc.Dir, oOrg, oMemOrg)
	oJoin(t, mo, mwc.Dir, oOrg, "git@"+oAlias+":"+oOwner+"/lore-team.git").OK(t)
	mo.Lore(mwc.Dir, "org", "link", "--org", oOrg, "--project", "web", "--yes").OK(t)
	ada.Lore(pc.Dir, "org", "link", "--org", oOrg, "--project", "platform", "--yes").OK(t)
	ada.Lore(pc.Dir, "memory", "add", "--body", "widget history note", "--to", oOrg+"/org").OK(t)
	ada.LoreIn(pc, "sync").OK(t)
	// an older lore's agent-signed commit on the remote (it changes no file)
	tree := oCaGit(t, team, nil, "", "rev-parse", "main^{tree}")
	agent := []string{"GIT_AUTHOR_NAME=" + oAdminOrg.Name + " via codex", "GIT_AUTHOR_EMAIL=agent.auto/codex/0a1b2c@lore.invalid",
		"GIT_COMMITTER_NAME=" + oAdminOrg.Name + " via codex", "GIT_COMMITTER_EMAIL=agent.auto/codex/0a1b2c@lore.invalid"}
	c1 := oCaGit(t, team, agent, "", "commit-tree", tree, "-p", "main", "-m", "lore: memory add")
	oCaGit(t, team, nil, "", "update-ref", "refs/heads/main", c1)
	ada.LoreIn(pc, "sync").OK(t)
	mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)

	s.Step("D-1108/reclone-replays-waiting-writes-onto-the-new-epoch", func() {
		moStore := filepath.Join(mo.Home, ".lore", "stores", oOwner, "lore-team") // mo's clone of the team store
		mo.Lore(mwc.Dir, "memory", "add", "--body", "widget waiting note one", "--to", oOrg+"/org").OK(t)
		mo.Lore(mwc.Dir, "memory", "add", "--body", "widget waiting note two", "--to", oOrg+"/org").OK(t)
		if ahead := s.Git(moStore, "rev-list", "--count", "origin/main..main"); ahead == "0" {
			t.Fatal("fixture: mo's writes went out; they must wait in the clone")
		}
		ada.Lore(pc.Dir, "org", "config", "set", "--org", oOrg, "--key", "min_lore_version", "--value", "0.1.93", "--push", "--yes").OK(t)
		ada.Lore(pc.Dir, "store", "compact", "--store", oOrg, "--agent-commits", "--yes").OK(t).Says(t, "epoch 0 → 1")
		r := mo.Lore(mwc.Dir, "--setup", oOrg, "store", "reclone", "--store", oOrg).OK(t).Says(t, "made a new")
		s.NamedFlags(t, r)
		if got, want := s.Git(moStore, "rev-parse", "HEAD"), oCaGit(t, team, nil, "", "rev-parse", "main"); got != want {
			t.Fatalf("[O D-1108] the new clone is at %s, the remote at %s", got, want)
		}
		ada.LoreIn(pc, "sync").OK(t)
		ada.Lore(pc.Dir, "memory", "list", "--store", oOrg).OK(t).Says(t, "widget history note", "widget waiting note one", "widget waiting note two")
		if log := oCaGit(t, team, nil, "", "log", "--format=%ae", "main"); strings.Contains(log, "@lore.invalid") {
			t.Fatalf("[O D-1108] the reclone pushed an agent-signed commit of the old history back:\n%s", log)
		}
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)
	})
}
