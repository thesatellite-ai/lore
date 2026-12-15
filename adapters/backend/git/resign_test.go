package git

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/branchlayer"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/store"
)

// refCount is the count of ref in counts (zero when absent).
func refCount(counts []RefCount, ref string) RefCount {
	for _, c := range counts {
		if c.Ref == ref {
			return c
		}
	}
	return RefCount{}
}

// agentOn appends one commit signed as Boss Person's agent (tree kept) on
// ref of the bare remote: what an older lore pushed there.
func agentOn(t *testing.T, remote, ref, msg string) {
	t.Helper()
	tip := gitT(t, remote, "rev-parse", ref)
	cmd := exec.Command("git", "--git-dir", remote, "commit-tree", tip+"^{tree}", "-p", tip, "-m", msg)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Boss Person via codex", "GIT_AUTHOR_EMAIL=agent.auto/codex/abc123@lore.invalid",
		"GIT_COMMITTER_NAME=Boss Person via codex", "GIT_COMMITTER_EMAIL=agent.auto/codex/abc123@lore.invalid")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("commit-tree on %s: %v", ref, err)
	}
	gitT(t, remote, "update-ref", ref, strings.TrimSpace(string(out)))
}

// signedCommit puts one commit on the hand store's branch that keeps the
// tree and is authored and committed as name <email> with msg, and pushes
// it: what an older lore left in a store's history.
func signedCommit(t *testing.T, h *handStore, name, email, msg string) {
	t.Helper()
	tree := gitT(t, h.dir, "rev-parse", "HEAD^{tree}")
	cmd := exec.Command("git", "commit-tree", tree, "-p", "HEAD", "-m", msg)
	cmd.Dir = h.dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email, "GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("commit-tree: %v", err)
	}
	gitT(t, h.dir, "update-ref", "refs/heads/"+testBranch, strings.TrimSpace(string(out)))
	gitT(t, h.dir, "reset", "--quiet", "--hard", testBranch)
	gitT(t, h.dir, "push", "--quiet", "origin", testBranch)
}

// TestResignAgentCommitsIsAdoptedD1092 is devco:D-1092 (bug hunt H-356):
// `lore store compact --agent-commits` signs a store's old agent-signed
// commits as their people through the verified epoch path. A member may
// not run it; the admin's dry run lists the ref and count and changes
// nothing; the real run leaves no agent in the remote history (the
// person's e-mail is the one they signed their own commits with there);
// the member's clone re-does the rewrite from its own copy and adopts it,
// and a fresh clone verifies it. Break-verified: without the resign
// checkpoint kind the member refuses the new epoch and stays behind.
func TestResignAgentCommitsIsAdoptedD1092(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	o := newOrgTeam(t)
	signedCommit(t, o.h, "Boss Person", o.boss.email, "lore: memory edit\n\nLore-Agent: codex (agent:auto/codex/abc123)")
	signedCommit(t, o.h, "Boss Person via codex", "agent.auto/codex/abc123@lore.invalid", "lore: memory add")
	member := orgFolderClone(t, o.h.remote)
	syncOK(t, member)
	if refs, err := member.AgentRefs(ctx); err != nil || len(refs) != 1 || refs[0].Ref != "refs/heads/"+testBranch || refs[0].Agent != 2 {
		t.Fatalf("member AgentRefs = %+v, %v; want the branch with 2", refs, err)
	}

	if _, err := asWho(t, o.h.remote, o.max.email).ResignAgentCommits(ctx, ResignRequest{}); err == nil {
		t.Fatal("a member re-signed the store history")
	}
	boss := asWho(t, o.h.remote, o.boss.email)
	before := gitT(t, o.h.remote, "rev-parse", testBranch)
	dry, err := boss.ResignAgentCommits(ctx, ResignRequest{DryRun: true})
	if err != nil || dry.Nothing || refCount(dry.Refs, "refs/heads/"+testBranch).Agent != 2 || dry.ToEpoch != 1 {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}
	if after := gitT(t, o.h.remote, "rev-parse", testBranch); after != before {
		t.Fatal("the dry run moved the remote")
	}
	res, err := boss.ResignAgentCommits(ctx, ResignRequest{})
	if err != nil || res.ToEpoch != 1 || res.Commits < 2 {
		t.Fatalf("ResignAgentCommits = %+v, %v", res, err)
	}
	log := gitT(t, o.h.remote, "log", "--format=%an <%ae> %cn <%ce>%n%B", testBranch)
	for _, bad := range []string{" via ", "@lore.invalid", "Lore-Agent:"} {
		if strings.Contains(log, bad) {
			t.Fatalf("the remote history still has %q:\n%s", bad, log)
		}
	}
	if !strings.Contains(log, "Boss Person <"+o.boss.email+"> Boss Person <"+o.boss.email+">") {
		t.Fatalf("the agent's commit is not signed as its person:\n%s", log)
	}

	if rep := syncOK(t, member); len(rep.Refused) > 0 || member.Epoch(ctx) != 1 {
		t.Fatalf("member sync = %+v at epoch %d; want the re-signing adopted", rep, member.Epoch(ctx))
	}
	if refs, err := member.AgentRefs(ctx); err != nil || len(refs) != 0 {
		t.Fatalf("member AgentRefs after adoption = %+v, %v", refs, err)
	}
	if got, want := gitT(t, member.Dir(), "rev-parse", "HEAD"), gitT(t, o.h.remote, "rev-parse", testBranch); got != want {
		t.Fatalf("member HEAD %s, remote %s", got, want)
	}
	if v, err := orgFolderClone(t, o.h.remote).VerifyEpoch(ctx); err != nil || !v.Verified {
		t.Fatalf("VerifyEpoch of a fresh clone = %+v, %v", v, err)
	}
	if again, err := boss.ResignAgentCommits(ctx, ResignRequest{DryRun: true}); err != nil || !again.Nothing {
		t.Fatalf("a second dry run = %+v, %v; want nothing to do", again, err)
	}
}

// TestResignMetaKeepsAPersonsCommit: the rule changes only an agent's
// signature and the Lore-Agent lines; a person's commit is returned as it
// is (so its id stays), and an agent with no known person e-mail gets
// lore's own, never a made-up one.
func TestResignMetaKeepsAPersonsCommit(t *testing.T) {
	person := commitMeta{env: []string{envAuthorName + "=Ann", envAuthorEmail + "=ann@example.test", "GIT_AUTHOR_DATE=@1 +0000",
		envCommitterName + "=Ann", envCommitterEmail + "=ann@example.test", "GIT_COMMITTER_DATE=@1 +0000"}, msg: "edit"}
	if got := resignMeta(person, map[string]string{"Ann": "other@example.test"}); strings.Join(got.env, "|") != strings.Join(person.env, "|") || got.msg != person.msg {
		t.Fatalf("a person's commit changed: %+v", got)
	}
	agent := commitMeta{env: []string{envAuthorName + "=Ann via codex", envAuthorEmail + "=agent.auto/codex/1@lore.invalid", "GIT_AUTHOR_DATE=@1 +0000",
		envCommitterName + "=Ann via codex", envCommitterEmail + "=agent.auto/codex/1@lore.invalid", "GIT_COMMITTER_DATE=@1 +0000"}, msg: "add\n\nLore-Agent: codex"}
	got := resignMeta(agent, nil)
	if got.msg != "add" || !strings.Contains(strings.Join(got.env, "|"), envAuthorName+"=Ann|"+envAuthorEmail+"="+DefaultAuthor.Email) || !strings.Contains(strings.Join(got.env, "|"), "GIT_AUTHOR_DATE=@1 +0000") {
		t.Fatalf("resignMeta(agent) = %+v", got)
	}
}

// TestResignEveryRefKeepsUnpushedRowsD1092 is the owner's addition to
// devco:D-1092 (2026-12-15): `lore store compact --agent-commits` covers
// every ref of the store and every client moves over cleanly. From
// nothing: an org store whose main holds agent-signed commits (an agent's
// author, an @lore.invalid e-mail, a Lore-Agent trailer), an open layer
// and a trashed layer with agent-signed commits on them, an admin and two
// members, one of whom has written rows that are not pushed yet. The
// admin's dry run lists every ref with its commits, agent-signed and
// re-made counts and changes nothing; the real run leaves no agent on any
// ref (before/after per ref). Both members sync: the unpushed rows reach
// the remote and the other member, no commit of the replaced history and
// no agent signature is on any ref of the remote or of a clone (lore's
// local backups and the archive aside), and every clone counts no agent
// commit (doctor clean). Break-verified: without the epoch bump the
// members' sync merges the old history back.
func TestResignEveryRefKeepsUnpushedRowsD1092(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	o := newOrgTeam(t)
	dee := newPerson(t, "dee@example.test")
	o.h.commit(o.boss.email, map[string]string{orgPath("actors", dee.actor): dee.actorRow(), orgPath("actor_periods", dee.period): dee.periodRow("member", "")})
	signedCommit(t, o.h, "Boss Person", o.boss.email, "lore: memory edit\n\nLore-Agent: codex (agent:auto/codex/abc123)")
	signedCommit(t, o.h, "Boss Person via codex", "agent.auto/codex/abc123@lore.invalid", "lore: memory add")
	signedCommit(t, o.h, "Boss Person", "agent.auto/codex/abc123@lore.invalid", "lore: memory edit")

	boss, mx, dx := asWho(t, o.h.remote, o.boss.email), asWho(t, o.h.remote, o.max.email), asWho(t, o.h.remote, dee.email)
	for _, b := range []*Backend{boss, mx, dx} {
		syncOK(t, b)
	}
	// max's layers: one open, one landed (its ref goes to the trash); then
	// an older lore's agent commit on top of each on the remote
	maxActor, err := ids.Parse[ids.Actor](o.max.actor.String())
	if err != nil {
		t.Fatal(err)
	}
	mg := &gen{t: t, clock: hlc.NewClock(maxActor, time.Now)}
	key := func(branch string) branchlayer.Key {
		return branchlayer.Key{StoreBranch: testBranch, Folder: rowfs.FolderOrg, RepoKey: branchlayer.RepoKey("example.com/acme/app"), Branch: branch}
	}
	open, landed := key("feat/open"), key("feat/landed")
	inLayer := newID(t)
	layerWrite(t, mx, open, store.Change{Row: mg.row(inLayer, "on the open branch", hlc.HLC{})})
	layerWrite(t, mx, landed, store.Change{Row: mg.row(newID(t), "on the landed branch", hlc.HLC{})})
	if _, err := mx.LayerPush(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := mx.LayerLand(ctx, LandRequest{Key: landed, Subject: "lore: land feat/landed"}); err != nil {
		t.Fatal(err)
	}
	layerRefs := strings.Fields(gitT(t, o.h.remote, "for-each-ref", "--format=%(refname)", branchlayer.RefPrefix, branchlayer.TrashPrefix))
	if len(layerRefs) < 2 {
		t.Fatalf("fixture: the remote holds layer refs %v, want an open and a trashed one", layerRefs)
	}
	for _, ref := range layerRefs {
		// a layer commit keeps its base trailer, as lore wrote it
		agentOn(t, o.h.remote, ref, gitT(t, o.h.remote, "log", "-1", "--format=%B", ref)+"\nLore-Agent: codex")
	}
	for _, b := range []*Backend{boss, mx, dx} {
		syncOK(t, b)
	}
	// max writes two rows the remote does not have yet
	unpushed := []ids.AnyID{newID(t), newID(t)}
	for i, id := range unpushed {
		write(t, mx, store.Change{Row: mg.row(id, "unpushed row "+string(rune('a'+i)), hlc.HLC{})})
	}

	before := gitT(t, o.h.remote, "for-each-ref", "--format=%(refname) %(objectname)")
	dry, err := boss.ResignAgentCommits(ctx, ResignRequest{DryRun: true})
	if err != nil || dry.Nothing {
		t.Fatalf("dry run = %+v, %v", dry, err)
	}
	if m := refCount(dry.Refs, "refs/heads/"+testBranch); m.Agent != 3 || m.Changed < 3 || m.Commits <= m.Changed {
		t.Fatalf("dry run counts main as %+v, want 3 agent-signed and only the commits from the first one on re-made", m)
	}
	for _, ref := range layerRefs {
		if c := refCount(dry.Refs, loreTrackingNS+strings.TrimPrefix(ref, "refs/lore/")); c.Agent < 1 {
			t.Fatalf("dry run does not count the agent commit on %s: %+v", ref, dry.Refs)
		}
	}
	if after := gitT(t, o.h.remote, "for-each-ref", "--format=%(refname) %(objectname)"); after != before {
		t.Fatalf("the dry run changed the remote:\n%s\n--\n%s", before, after)
	}

	root := gitT(t, o.h.remote, "rev-list", "--max-parents=0", testBranch)
	res, err := boss.ResignAgentCommits(ctx, ResignRequest{})
	if err != nil || res.ToEpoch != 1 || res.LayerNote != "" {
		t.Fatalf("ResignAgentCommits = %+v, %v", res, err)
	}
	// the dry run's count is exact: only the commits from the first
	// agent-signed one on got new ids; the ones before keep theirs
	if m := refCount(dry.Refs, "refs/heads/"+testBranch); res.Commits != m.Changed {
		t.Fatalf("the run re-made %d commit(s) of main; the dry run said %d", res.Commits, m.Changed)
	}
	if got := gitT(t, o.h.remote, "rev-list", "--max-parents=0", testBranch); got != root {
		t.Fatalf("the root commit got a new id (%s -> %s) though it names no agent", root, got)
	}
	for _, c := range res.After {
		if c.Agent != 0 {
			t.Fatalf("after the run %s still has %d agent commit(s)", c.Ref, c.Agent)
		}
	}
	oldOnly := map[string]bool{} // the replaced commits: in the archive, not in the new history
	for _, c := range strings.Fields(gitT(t, o.h.remote, "rev-list", res.Archive, "--not", testBranch)) {
		oldOnly[c] = true
	}

	syncOK(t, mx) // adopts, replays its unpushed rows on top, pushes them
	syncOK(t, dx)
	syncOK(t, boss)
	for _, id := range unpushed {
		get(t, dx, id)
		get(t, boss, id)
	}
	if _, err := mx.LayerLand(ctx, LandRequest{Key: open, Subject: "lore: land feat/open"}); err != nil {
		t.Fatalf("landing the open layer after the re-signing: %v", err)
	}
	syncOK(t, dx)
	get(t, dx, inLayer)

	clean := func(who, dir string) {
		t.Helper()
		refs := strings.Fields(gitT(t, dir, "for-each-ref", "--format=%(refname)"))
		for _, ref := range refs {
			if strings.HasPrefix(ref, BackupRefNS) || strings.HasPrefix(ref, "refs/lore-archive/") {
				continue // lore's local backups and the archive keep the old history on purpose
			}
			for _, c := range strings.Fields(gitT(t, dir, "rev-list", ref)) {
				if oldOnly[c] {
					t.Fatalf("%s: %s reaches %s of the replaced history", who, ref, c)
				}
			}
			log := gitT(t, dir, "log", "--format=%an <%ae> %cn <%ce>%n%B", ref)
			for _, bad := range []string{" via ", "@lore.invalid", "Lore-Agent:"} {
				if strings.Contains(log, bad) {
					t.Fatalf("%s: %s still has %q", who, ref, bad)
				}
			}
		}
	}
	clean("the remote", o.h.remote)
	for who, b := range map[string]*Backend{"the admin": boss, "max": mx, "dee": dx} {
		clean(who, b.Dir())
		if refs, err := b.AgentRefs(ctx); err != nil || len(refs) != 0 {
			t.Fatalf("%s counts agent commits after the re-signing: %+v, %v", who, refs, err)
		}
	}
}
