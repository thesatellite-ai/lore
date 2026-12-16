//go:build journeys && !windows

package journeys

// move_writers_test.go — devco:D-1099 (bug hunt H-363). Nora's codex
// session writes notes in her repo; she then moves them to her notes
// store. The move used to copy the notes and only Nora's own actor row,
// so the store named an agent it held no row for (every reader saw a bare
// act_ id) and `lore doctor` warned author_actor with a repair nobody
// could run. Now the agent's row travels with its notes; a store an older
// lore moved rows into that way is repaired by `lore doctor --fix` (the
// repo still holds the row). And `lore doctor --all`, the machine-wide
// check, now reads the history of every store clone for agent-signed
// commits, also when run outside any repo.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJourneyMoveKeepsItsWriters(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	nora := w.Persona("Nora Field", "nora.field@example.test")
	m := nora.Laptop()
	app := m.Clone(w.Remote("github.com/nora/ledger"), "ledger")
	codex := app.With(append(jAgentsBlank(), jCodex.env("d1099")...)...)
	var clone, agent string

	w.Step("day1/an-agents-notes-move-with-their-writer", func() {
		m.LoreIn(app, "init").OK(t)
		codex.Lore("memory", "add", "--body", "widget rounding note one").OK(t)
		codex.Lore("memory", "add", "--body", "widget rounding note two").OK(t)
		agent = jMoveWritersActor(t, codex.Lore("whoami", "--json").Stdout)
		m.LoreIn(app, "store", "init", "notes", w.Remote("github.com/nora/notes").SSHURL(), "--yes").OK(t)
		m.LoreIn(app, "move", "--from", "repo", "--to", "notes", "--yes").OK(t).Says(t, "moved 2 row(s) from repo to notes")
		clone = jBulkStoreClone(t, m.Home)
		if !strings.Contains(w.Git(clone, "ls-tree", "-r", "--name-only", "HEAD"), "actors/"+agent+".json") {
			t.Fatalf("[D-1099] the notes reached the store without their writer's actor row %s", agent)
		}
		m.LoreIn(app, "doctor").Never(t, "author_actor")
	})

	w.Step("day2/doctor-fix-repairs-a-store-an-older-move-left-without-it", func() {
		// what an older lore left: the rows without their writer's row,
		// in no commit of the clone (the local commits are rebuilt on the
		// remote's tip from HEAD's files minus the agent's actor row)
		path := ""
		for _, p := range strings.Fields(w.Git(clone, "ls-tree", "-r", "--name-only", "HEAD")) {
			if strings.HasSuffix(p, "actors/"+agent+".json") {
				path = p
			}
		}
		w.Git(clone, "rm", "-q", path)
		tree := strings.TrimSpace(w.Git(clone, "write-tree"))
		base := strings.TrimSpace(w.Git(clone, "rev-parse", "origin/main"))
		c := strings.TrimSpace(w.Git(clone, "-c", "user.name=Nora Field", "-c", "user.email=nora.field@example.test", "commit-tree", tree, "-p", base, "-m", "lore: move 2 row(s) from repo to notes"))
		w.Git(clone, "reset", "-q", "--hard", c)
		w.Git(clone, "reflog", "expire", "--expire=now", "--all")
		w.Git(clone, "gc", "-q", "--prune=now")
		// and no cache of this machine read the row (a fresh clone's)
		if err := os.RemoveAll(filepath.Join(m.Home, ".lore", "cache", "stores")); err != nil {
			t.Fatal(err)
		}
		m.LoreIn(app, "doctor").Says(t, "author_actor", "2 row(s) name", agent, "lore doctor --fix")
		m.LoreIn(app, "doctor", "--fix").Says(t, agent, "its actor row is back")
		m.LoreIn(app, "doctor").Never(t, "author_actor")
		m.LoreIn(app, "sync").OK(t)
	})

	w.Step("day3/doctor-all-reads-every-store-clones-history", func() {
		w.Git(clone, "-c", "user.name=Nora Field via codex", "-c", "user.email=agent.auto/codex/d1099@lore.invalid",
			"commit", "-q", "--allow-empty", "-m", "lore: memory add")
		m.Lore("", "doctor", "--all").Says(t, "agent_commits", "1 old commit(s) in its history are signed as an agent")
	})
}

// jMoveWritersActor is the actor id in `lore whoami --json`.
func jMoveWritersActor(t *testing.T, out string) string {
	t.Helper()
	_, rest, ok := strings.Cut(out, `"actor_id":`)
	if !ok {
		t.Fatalf("whoami --json names no actor_id:\n%s", out)
	}
	rest = strings.TrimLeft(rest, ` "`)
	id, _, _ := strings.Cut(rest, `"`)
	return id
}
