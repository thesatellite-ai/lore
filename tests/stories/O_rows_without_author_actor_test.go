//go:build stories && !windows

package stories

// O_rows_without_author_actor_test.go — devco D-1057 (bug hunt H-320) on
// the owner-shaped machine (story O). A teammate's agent session writes
// notes: its first write registers the agent's actor ("<person> via
// codex") in the team store, in a commit of its own, and the notes name
// that actor as their writer. The teammate then rebuilds the clone by hand
// (back to the remote, then only the commits that add a note). The old
// `lore sync` pushed the notes without the actor, so every reader saw a
// bare act_ id. Now the sync sends the actor's row with the notes, and a
// store an older lore already pushed that way is named by `lore doctor`
// and put right by `lore doctor --fix` and a sync. When the clone holds
// no trace of the actor's row at all, the sync keeps the notes on the
// machine with the fix (devco D-1063, owner decision 14).

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/agentdetect"
	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestStoryORowsKeepTheirAuthorActor(t *testing.T) {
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
	// a member (not an admin) writes in the folder of a team they are on
	ada.LoreIn(pc, "sync").OK(t)
	ada.LoreIn(pc, "team", "add", "--handle", "@web", "--members", oMemOrg.Email, "--yes").OK(t)
	ada.LoreIn(pc, "sync").OK(t)
	mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)
	mo.Lore(mwc.Dir, "memory", "add", "--body", "gadget note: written by the person").OK(t)
	mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t)
	moStore := filepath.Join(mo.Home, ".lore", "stores", oOwner, "lore-team") // mo's clone of the team store

	codexEnv := []string{"LORE_HUMAN=", "LORE_NO_DETECT=0", "LORE_ACTOR=", "LORE_SESSION=", "LORE_AGENT_DISPLAY="}
	for _, n := range agentdetect.AllowedNames(nil) {
		codexEnv = append(codexEnv, n+"=") // only the codex marker below
	}
	type ident struct {
		Data struct {
			Identity struct {
				ActorID string `json:"actor_id"`
			} `json:"identity"`
		} `json:"data"`
	}
	// agentNotes: an agent session of mo (its environment is env) writes
	// two notes; it returns the agent's actor id and the local commits
	// that add a note, oldest first
	agentNotes := func(tag string, env ...string) (agent string, notes []string) {
		t.Helper()
		from := s.Git(moStore, "rev-parse", "HEAD")
		codex := mwc.With(append(slices.Clone(codexEnv), env...)...)
		agent = teamharness.DecodeJSON[ident](t, codex.Lore("whoami", "--json")).Data.Identity.ActorID
		codex.Lore("memory", "add", "--body", "sprocket note "+tag+": one").OK(t)
		codex.Lore("memory", "add", "--body", "sprocket note "+tag+": two").OK(t)
		for _, c := range strings.Fields(s.Git(moStore, "rev-list", "--reverse", from+"..HEAD")) {
			files := s.Git(moStore, "diff-tree", "--no-commit-id", "--name-only", "-r", c)
			if strings.Contains(files, "/memories/") && !strings.Contains(files, "/actors/") {
				notes = append(notes, c)
			}
		}
		if len(notes) != 2 || !strings.Contains(s.Git(moStore, "ls-tree", "-r", "--name-only", "HEAD"), "actors/"+agent+".json") {
			t.Fatalf("[O D-1057] fixture: want the agent's actor row in a commit of its own and two note commits, got notes %v:\n%s", notes, s.Git(moStore, "log", "--format=%h %s", from+"..HEAD"))
		}
		return agent, notes
	}
	// rebuild: back to the remote, then only the note commits
	rebuild := func(notes []string) {
		t.Helper()
		id := []string{"-c", "user.name=" + oMemOrg.Name, "-c", "user.email=" + oMemOrg.Email}
		s.Git(moStore, "fetch", "-q", team.Dir, "main")
		s.Git(moStore, "reset", "-q", "--hard", "FETCH_HEAD")
		for _, c := range notes {
			s.Git(moStore, append(id, "cherry-pick", c)...)
		}
	}
	onRemote := func(agent string) bool {
		return strings.Contains(oMrGit(t, team.Dir, "ls-tree", "-r", "--name-only", "main"), "actors/"+agent+".json")
	}

	s.Step("D-1057/a-sync-sends-the-agents-actor-row-with-its-notes", func() {
		agent, notes := agentNotes("first", "CODEX_THREAD_ID=o-d1057")
		rebuild(notes)
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t).Says(t, "sent the actor row of "+agent).Never(t, "kept on this machine", "held back")
		if !onRemote(agent) {
			t.Fatal("[O D-1057] the notes reached the team store without their writer's actor row")
		}
		ada.LoreIn(pc, "sync").OK(t)
		ada.Lore(pc.Dir, "actor", "show", "--id", agent, "--store", oOrg+"/org").OK(t).Says(t, "via codex")
		ada.Lore(pc.Dir, "doctor").Never(t, "author_actor")
	})

	s.Step("D-1057/doctor-names-and-repairs-a-store-pushed-without-the-actor", func() {
		// a labelled agent of mo's: another actor, registered by its start
		started := mwc.With(codexEnv...).Lore("agent", "start", "--label", "helper", "--yes").OK(t).Stdout
		_, actorEnv, ok := strings.Cut(started[strings.LastIndex(started, "LORE_ACTOR="):], "=")
		if !ok || strings.Fields(actorEnv) == nil {
			t.Fatalf("[O D-1057] fixture: lore agent start printed no LORE_ACTOR:\n%s", started)
		}
		agent, notes := agentNotes("second", "LORE_ACTOR="+strings.Trim(strings.Fields(actorEnv)[0], `"'`))
		rebuild(notes)
		// what an older lore did: the notes go out as they are
		s.Git(moStore, "push", "-q", team.Dir, "HEAD:main")
		s.Git(moStore, "update-ref", "refs/remotes/origin/main", "HEAD") // what that push left
		if onRemote(agent) {
			t.Fatal("[O D-1057] fixture: the remote already holds the agent's actor row")
		}
		mo.Lore(mwc.Dir, "doctor", "--setup", oOrg).Says(t, "author_actor", "2 row(s) name ", agent, "lore doctor --fix")
		mo.Lore(mwc.Dir, "doctor", "--setup", oOrg, "--fix").Says(t, agent, "its actor row is back")
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t).Never(t, "kept on this machine")
		if !onRemote(agent) {
			t.Fatal("[O D-1057] doctor --fix and a sync did not bring the actor row to the team store")
		}
		mo.Lore(mwc.Dir, "doctor", "--setup", oOrg).Never(t, "author_actor")
	})

	// devco D-1063 (bug hunt H-326, owner decision 14): when the clone no
	// longer holds the actor's row anywhere in its history, an agent's
	// notes are not sent: the sync keeps the commits on the machine and
	// names the fix; once the agent is registered again under its label
	// the next sync sends everything.
	s.Step("D-1063/an-agents-notes-wait-until-its-actor-is-registered-again", func() {
		label := "reviewer"
		started := mwc.With(codexEnv...).Lore("agent", "start", "--label", label, "--yes").OK(t).Stdout
		_, actorEnv, ok := strings.Cut(started[strings.LastIndex(started, "LORE_ACTOR="):], "=")
		if !ok || strings.Fields(actorEnv) == nil {
			t.Fatalf("[O D-1063] fixture: lore agent start printed no LORE_ACTOR:\n%s", started)
		}
		agent, notes := agentNotes("third", "LORE_ACTOR="+strings.Trim(strings.Fields(actorEnv)[0], `"'`))
		rebuild(notes)
		// no trace of the registration left in the clone
		s.Git(moStore, "reflog", "expire", "--expire=now", "--all")
		s.Git(moStore, "gc", "--quiet", "--prune=now")
		before := oMrGit(t, team.Dir, "rev-parse", "main")
		held := mo.Lore(mwc.Dir, "sync", "--setup", oOrg).Fails(t, 23, agent, "holds no actor row", "kept on this machine, not pushed", "lore agent start --label <label> --yes", ": held: ", "held the push of store").Never(t, "sent the actor row", "store push:")
		// devco:D-1065 (bug hunt H-328): the held push is said once, on
		// the store's line ("held: …", never "up to date"), and the sync
		// exits E_REFUSED, in text and in --json
		if n := strings.Count(held.Out(), "kept on this machine, not pushed"); n != 1 {
			t.Fatalf("[O D-1065] the held reason printed %d times, want once:\n%s", n, held.Out())
		}
		for _, l := range strings.Split(held.Out(), "\n") {
			if strings.Contains(l, "kept on this machine") && !strings.Contains(l, ": held: ") {
				t.Fatalf("[O D-1065] the held reason is not on a store line that says held: %q\n%s", l, held.Out())
			}
		}
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg, "--json").Fails(t, 23, `"code": "E_REFUSED"`, "held the push of store")
		if now := oMrGit(t, team.Dir, "rev-parse", "main"); now != before || onRemote(agent) {
			t.Fatal("[O D-1063] the agent's notes reached the team store without their writer's actor row")
		}
		mwc.With(codexEnv...).Lore("agent", "start", "--label", label, "--yes").OK(t)
		mo.Lore(mwc.Dir, "sync", "--setup", oOrg).OK(t).Never(t, "kept on this machine")
		if !onRemote(agent) {
			t.Fatal("[O D-1063] after the agent was registered again its actor row is not on the team store")
		}
		mo.Lore(mwc.Dir, "doctor", "--setup", oOrg).Never(t, "author_actor")
	})
}
