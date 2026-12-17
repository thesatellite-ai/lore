package git

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
)

// commitAs writes files (path ─▶ body) in the hand store and commits them
// signed as name <email> with msg, then pushes: a commit as an older lore
// made it (its signature and trailer as given).
func (h *handStore) commitAs(name, email, msg string, files map[string]string) {
	h.t.Helper()
	for p, body := range files {
		full := filepath.Join(h.dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			h.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			h.t.Fatal(err)
		}
		gitT(h.t, h.dir, "add", p)
	}
	cmd := exec.Command("git", "commit", "--quiet", "--no-verify", "-m", msg)
	cmd.Dir = h.dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME="+name, "GIT_AUTHOR_EMAIL="+email, "GIT_COMMITTER_NAME="+name, "GIT_COMMITTER_EMAIL="+email)
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("commit as %s: %v\n%s", email, err, out)
	}
	gitT(h.t, h.dir, "push", "--quiet", "origin", testBranch)
}

// keyedPerson is a made-up person whose actor id derives from their key,
// as lore's human actor ids do (identity.ActorID): no two people share
// the first hex digits of the id by the clock, so a detected agent's key
// names one of them.
func keyedPerson(t *testing.T, email string) person {
	t.Helper()
	sum := sha256.Sum256([]byte("human:" + email))
	sum[6], sum[8] = sum[6]&0x0f|0x70, sum[8]&0x3f|0x80 // a UUIDv7's version and variant bits, as identity.Deterministic sets them
	id, err := ids.ParseAny("act_" + hex.EncodeToString(sum[:16]))
	if err != nil {
		t.Fatal(err)
	}
	return person{email: email, actor: id, period: mustID[ids.ActorPeriod](t)}
}

// newKeyedOrgTeam is newOrgTeam with keyed actor ids: the admin and the
// member on the roster of a hand store.
func newKeyedOrgTeam(t *testing.T) orgTeam {
	t.Helper()
	o := orgTeam{h: newHandStore(t), boss: keyedPerson(t, "boss@example.test"), max: keyedPerson(t, "max@example.test")}
	o.h.commit(o.boss.email, map[string]string{
		orgPath("actors", o.boss.actor): o.boss.actorRow(), orgPath("actor_periods", o.boss.period): o.boss.periodRow("admin", ""),
		orgPath("actors", o.max.actor): o.max.actorRow(), orgPath("actor_periods", o.max.period): o.max.periodRow("member", ""),
	})
	return o
}

// agentActorRow is the actors row an older lore wrote for a person's
// detected agent: kind agent, key agent:auto/<tool>/<hex>, display
// "<person> via <tool>", written by the agent itself; owner "" leaves
// owner_actor_id out.
func agentActorRow(id ids.AnyID, key, display, owner, wall string) string {
	f := map[string]string{"kind": `"agent"`, "stable_key": `"` + key + `"`, "display_name": `"` + display + `"`, "status": `"active"`,
		"created_by": `"` + id.String() + `"`, "updated_by": `"` + id.String() + `"`}
	if owner != "" {
		f["owner_actor_id"] = `"` + owner + `"`
	}
	return rowJSONAt("actors", id, wall, f)
}

// TestResignedAgentRowsAreTheirPersonsD1114 is devco:D-1114 (bug hunt
// H-378): rows a member wrote through a coding agent on an older lore
// (the commit signed "<person> via codex", by the agent's e-mail or the
// person's, with a Lore-Agent trailer) stay the member's after the
// admin's `lore store compact --agent-commits` signs those commits as the
// member: nothing is held back, on the member's clone that adopted the
// re-signing and on a fresh clone alike, whether the agent's row names
// the member as owner, names the member's second roster row (an identity
// contact of the same e-mail), names no owner (an older agent row; its
// detected-agent key is the member's), or reached the roster earlier.
// The member's lore fix wrote such an actor row and was refused
// E_POLICY_DENIED "held back … claims to be written by <person> via
// codex". Break-verified: carrying the old replay over the re-signing
// (resign.go, pushmodes.go adoptEpoch) holds every agent-mail case on
// the adopted clone; judging the author by one roster row holds the
// second-row and no-owner cases everywhere.
func TestResignedAgentRowsAreTheirPersonsD1114(t *testing.T) {
	t.Parallel()
	type owner int
	const (
		ownerMax owner = iota
		ownerMaxSecond
		ownerNone
	)
	for _, v := range []struct {
		name      string
		owner     owner
		preAdd    bool // the agent row reached the roster before, in a commit of max's own
		agentMail bool // signed with the agent's e-mail (else max's own, with the "via" name)
	}{
		{name: "owner-agent-mail", owner: ownerMax, agentMail: true},
		{name: "owner-person-mail", owner: ownerMax},
		{name: "owner-on-roster-before", owner: ownerMax, preAdd: true, agentMail: true},
		{name: "second-row-agent-mail", owner: ownerMaxSecond, agentMail: true},
		{name: "second-row-person-mail", owner: ownerMaxSecond},
		{name: "no-owner-agent-mail", owner: ownerNone, agentMail: true},
		{name: "no-owner-person-mail", owner: ownerNone},
	} {
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			o := newKeyedOrgTeam(t)
			ownerID := ""
			switch v.owner {
			case ownerMax:
				ownerID = o.max.actor.String()
			case ownerMaxSecond:
				// max's second roster row (another identity), with his
				// work e-mail as an identity contact the admin added
				second, contact := keyedPerson(t, "max@home.example"), mustID[ids.ActorContact](t)
				o.h.commit(o.boss.email, map[string]string{orgPath("actors", second.actor): second.actorRow(),
					orgPath("actor_contacts", contact): rowJSON("actor_contacts", contact, map[string]string{"actor_id": `"` + second.actor.String() + `"`,
						"kind": `"email"`, "value_norm": `"` + o.max.email + `"`})})
				ownerID = second.actor.String()
			}
			hexOf := ownerID
			if hexOf == "" {
				hexOf = o.max.actor.String()
			}
			hex := strings.TrimPrefix(hexOf, "act_")[:6]
			key := "agent:auto/codex/" + hex
			agent, mine, note := mustID[ids.Actor](t), mustID[ids.Memory](t), mustID[ids.Memory](t)
			o.h.commitAs("Max Person", o.max.email, "lore: memory add", map[string]string{orgPath("memories", mine): stampedRow(mine, o.max.actor, "2026-01-02T00:00:00.000Z", "mine")})
			if v.preAdd {
				o.h.commitAs("Max Person", o.max.email, "lore: actor add", map[string]string{orgPath("actors", agent): agentActorRow(agent, key, "Max Person via codex", ownerID, "2026-01-02T00:00:01.000Z")})
			}
			mail := o.max.email
			if v.agentMail {
				mail = "agent.auto/codex/" + hex + "@lore.invalid"
			}
			o.h.commitAs("Max Person via codex", mail, "lore: memory add\n\nLore-Agent: codex ("+key+")", map[string]string{
				orgPath("actors", agent):  agentActorRow(agent, key, "Max Person via codex", ownerID, "2026-01-02T00:00:02.000Z"),
				orgPath("memories", note): stampedRow(note, agent, "2026-01-02T00:00:03.000Z", "via the agent"),
			})
			member := orgFolderClone(t, o.h.remote)
			syncOK(t, member)
			if _, err := asWho(t, o.h.remote, o.boss.email).ResignAgentCommits(ctx, ResignRequest{}); err != nil {
				t.Fatalf("ResignAgentCommits: %v", err)
			}
			if rep := syncOK(t, member); member.Epoch(ctx) != 1 {
				t.Fatalf("member sync = %+v at epoch %d; want the re-signing adopted", rep, member.Epoch(ctx))
			}
			for name, b := range map[string]*Backend{"the member's adopted clone": member, "a fresh clone": orgFolderClone(t, o.h.remote)} {
				if held, err := b.Held(ctx); err != nil || len(held) > 0 {
					t.Errorf("%s holds back %+v (%v); the agent's rows are max's own", name, held, err)
				}
				if body, read := readField(t, b, note, "body"); !read || body != "via the agent" {
					t.Errorf("%s reads the agent's note as %q (read %v)", name, body, read)
				}
				if _, read := readField(t, b, agent, "stable_key"); !read {
					t.Errorf("%s does not read the agent's roster row", name)
				}
			}
		})
	}
}

// TestAnotherPersonsAgentStaysHeldD1114: the same-person rule of devco
// D-1114 does not let a member write as someone else's agent. Max's
// commit carrying a project row that names the admin's agent as its
// writer (owner_actor_id the admin's, or no owner and a detected-agent key
// of the admin's) is held back, and so is a new agent row with no owner
// whose key is the admin's.
func TestAnotherPersonsAgentStaysHeldD1114(t *testing.T) {
	t.Parallel()
	o := newKeyedOrgTeam(t)
	bossHex := strings.TrimPrefix(o.boss.actor.String(), "act_")[:6]
	owned, ownerless := mustID[ids.Actor](t), mustID[ids.Actor](t)
	o.h.commit(o.boss.email, map[string]string{
		orgPath("actors", owned):     agentActorRow(owned, "agent:auto/codex/"+bossHex, "Boss Person via codex", o.boss.actor.String(), rowHLCTime),
		orgPath("actors", ownerless): agentActorRow(ownerless, "agent:auto/claude_code/"+bossHex, "Boss Person via claude_code", "", rowHLCTime),
	})
	p1, p2 := mustID[ids.Project](t), mustID[ids.Project](t)
	o.h.commit(o.max.email, map[string]string{orgPath("projects", p1): rowJSON("projects", p1, map[string]string{"name": `"planted"`, "updated_by": `"` + owned.String() + `"`})})
	o.h.commit(o.max.email, map[string]string{orgPath("projects", p2): rowJSON("projects", p2, map[string]string{"name": `"planted"`, "updated_by": `"` + ownerless.String() + `"`})})
	sneaky := mustID[ids.Actor](t)
	o.h.commit(o.max.email, map[string]string{orgPath("actors", sneaky): agentActorRow(sneaky, "agent:auto/gemini/"+bossHex, "Boss Person via gemini", "", "2026-01-03T00:00:00.000Z")})
	b := orgFolderClone(t, o.h.remote)
	for _, id := range []ids.AnyID{p1, p2} {
		if why := heldReason(t, b, id); !strings.Contains(why, "claims to be written by Boss Person via") {
			t.Errorf("a project row max committed naming the admin's agent: hold = %q; want held as the admin's agent", why)
		}
	}
	if why := heldReason(t, b, sneaky); why == "" {
		t.Error("max added an ownerless agent row keyed to the admin and every reader took it")
	}
}
