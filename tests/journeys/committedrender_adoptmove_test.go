//go:build journeys && !windows

package journeys

// committedrender_adoptmove_test.go — devco:D-1178 (bug hunt H-439, issues
// #79 and #81, the leftover of D-1175). A repo that commits .lore/LORE.md
// lists its tools and budget in committed policies rows (context.targets
// codex, context.budget.codex 12000). Kai links it to the org's store
// folder and moves its notes there with `lore store adopt --move` (the
// command `lore doctor` hints), then `lore doctor --fix` cleans what the
// folder holds (D-736). The move took both rows to the folder, and once no
// note was left in .lore/data the committed render read its settings from
// every store the machine attached and from config.yaml: a laptop with a
// `policies:` entry in config.yaml re-rendered .lore/LORE.md for its own
// tools and budget, while a laptop without the org changed nothing. Now
// the settings that shape the committed files stay in the repo through
// adopt --move and doctor --fix, the committed render reads only them,
// and every laptop (linked, linked with a config.yaml value, without the
// org) leaves the tracked tree as committed. A value an older lore already
// moved to the folder is a doctor finding that prints the command which
// copies it back into the repo.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneyAdoptMoveKeepsCommittedRenderSettingsD1178(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	kai := w.Persona("Kai Berg", "kai@example.test").Laptop()
	teo := w.Persona("Teo Marsh", "teo@example.test").Laptop()
	repo := w.Remote("github.com/acme-co/app")
	notes := w.Remote("github.com/acme-co/lore-notes")
	kc := kai.Clone(repo, "app")
	policies := func(c *teamharness.Clone) string {
		return c.Git("ls-files", "--", ".lore/data/policies")
	}
	w.Step("day1/kai-commits-a-render-for-codex", func() {
		kc.WriteFile("README.md", "# app\n")
		fpCommitPush(t, kc, "app")
		kai.LoreIn(kc, "init", "--name", "app", "--target", "codex").OK(t)
		kai.LoreIn(kc, "rule", "add", "--body", "run the tests before every push", "--severity", "must", "--to", "repo", "--yes").OK(t)
		kai.LoreIn(kc, "policy", "set", "--key", "context.budget.codex", "--value", "12000", "--to", "repo", "--yes").OK(t)
		kai.LoreIn(kc, "render").OK(t)
		fpCommitPush(t, kc, "lore set up")
		if _, ok := kc.ReadFile("AGENTS.md"); !ok {
			t.Fatalf("setup: AGENTS.md is not committed:\n%s", kc.Git("ls-files"))
		}
		if n := strings.Count(policies(kc), "policies/"); n != 2 {
			t.Fatalf("setup: want 2 committed policies rows (context.targets, context.budget.codex), have %d:\n%s", n, policies(kc))
		}
	})
	w.Step("day1/kai-moves-the-notes-to-the-org-folder", func() {
		tools := jPlainRepo(t, kai, w.Remote("github.com/acme-co/tools"), filepath.Join(kai.Home, "work", "tools"))
		kai.LoreIn(tools, "store", "init", "--name", "notes", "--url", notes.SSHURL()).OK(t)
		kai.LoreIn(tools, "org", "create", "--org", "acme", "--store", notes.SSHURL(), "--own", "github.com/acme-co/*",
			"--key", "human:kai@example.test", "--name", "Kai", "--yes").OK(t)
		kai.LoreIn(kc, "org", "link", "--org", "acme", "--project", "app", "--yes").OK(t)
		kai.LoreIn(kc, "store", "adopt", "--target", "acme/app", "--move", "--own", "--commit", "--yes").OK(t).
			Says(t, "policies: 2 rows (the settings that shape the repo's committed files")
		kept := policies(kc)
		if strings.Count(kept, "policies/") != 2 {
			t.Fatalf("adopt --move took the committed-render settings (context.targets, context.budget.codex) out of the repo:\n%s", kc.Git("ls-files", "--", ".lore"))
		}
		kai.LoreIn(kc, "render").OK(t)
		fpCommitPush(t, kc, "lore notes moved")
		// doctor's D-736 clean-up of a linked repo with no notes left
		// removes the rows the folder holds and keeps these settings
		kai.LoreIn(kc, "doctor", "--fix").Never(t, "policy row", "but this repo does not")
		fpCommitPush(t, kc, "doctor clean-up")
		if got := policies(kc); got != kept {
			t.Fatalf("doctor --fix moved the committed-render settings out of the repo:\nbefore %s\nafter %s", kept, got)
		}
	})
	check := func(who string, c *teamharness.Clone, cmd, committed, out string) {
		t.Helper()
		if st := ignTargetTracked(c); st != "" {
			t.Errorf("%s: lore %s changed tracked files:\n%s\n%s", who, cmd, st, out)
		}
		if got := ignTargetRead(t, c, ".lore/LORE.md"); got != committed {
			t.Errorf("%s: lore %s re-rendered .lore/LORE.md:\n%s\nwant:\n%s", who, cmd, ignTargetHead(got), ignTargetHead(committed))
		}
		if _, err := os.Stat(filepath.Join(c.Dir, ".cursor")); err == nil {
			t.Errorf("%s: lore %s created .cursor/ in a repo that has none\n%s", who, cmd, out)
		}
	}
	// Kai's laptop has the link; on the second pass it also lists other
	// tools and another budget under policies: in its config.yaml, values
	// no other machine has. Teo's laptop has no org entry at all.
	for _, kaiShape := range []string{"linked", "linked-config-policy"} {
		if kaiShape == "linked-config-policy" {
			w.Step("day2/kai-adds-machine-only-settings", func() {
				prev, _ := os.ReadFile(kai.LorePath("config.yaml")) //nolint:gosec // the test's own home
				kai.WriteHomeFile(".lore/config.yaml", string(prev)+"policies:\n  context.targets: [claude_code, codex, cursor]\n  context.budget.codex: 9000\n")
			})
		}
		for _, order := range []string{"kai-first", "teo-first"} {
			for _, cmd := range []string{"fix", "render"} {
				w.Step("day2/"+kaiShape+"/"+order+"/both-run-"+cmd, func() {
					name := "app-" + kaiShape + "-" + order + "-" + cmd
					kcl := kai.Clone(repo, name)
					tcl := teo.Clone(repo, name)
					committed := ignTargetRead(t, tcl, ".lore/LORE.md")
					if !strings.Contains(committed, "12000") {
						t.Fatalf("the committed .lore/LORE.md is not sized by the committed context.budget.codex:\n%s", ignTargetHead(committed))
					}
					type run struct {
						who string
						m   *Machine
						c   *teamharness.Clone
					}
					runs := []run{{"kai (" + kaiShape + ")", kai, kcl}, {"teo (no org)", teo, tcl}}
					if order == "teo-first" {
						runs[0], runs[1] = runs[1], runs[0]
					}
					for _, r := range runs {
						res := r.m.LoreIn(r.c, cmd)
						// a laptop without the org cannot read the notes:
						// render says so and writes nothing
						if res.Code != 0 && (r.m != teo || !strings.Contains(res.Out(), "this repository has no lore project")) {
							t.Fatalf("%s: lore %s failed: exit %d\n%s", r.who, cmd, res.Code, res.Out())
						}
						check(r.who, r.c, cmd, committed, res.Out())
					}
				})
			}
		}
	}
	w.Step("day3/a-value-an-older-lore-moved-to-the-folder-is-named-with-the-copy-command", func() {
		// as an older lore left it: the folder sets context.budget.codex,
		// the repo does not
		kai.LoreIn(kc, "policy", "set", "--key", "context.budget.codex", "--value", "14000", "--to", "acme/app", "--yes").OK(t)
		kai.LoreIn(kc, "policy", "unset", "--key", "context.budget.codex", "--to", "repo", "--yes").OK(t)
		fpCommitPush(t, kc, "budget only in the folder")
		const copyCmd = "lore policy set --key context.budget.codex --value 14000 --to repo --yes"
		kai.LoreIn(kc, "doctor").Says(t, "acme/app sets context.budget.codex but this repo does not", copyCmd)
		// --fix (and so `lore fix` on every machine) leaves it to the person:
		// a value only this machine's folder holds must not change the
		// committed files here alone
		kai.LoreIn(kc, "doctor", "--fix").Says(t, copyCmd)
		if st := ignTargetTracked(kc); strings.Contains(st, ".lore/data/policies/") {
			t.Fatalf("doctor --fix wrote the folder's value into the repo by itself:\n%s", st)
		}
		// the printed command, as printed
		kai.LoreIn(kc, strings.Fields(copyCmd)[1:]...).OK(t)
		kai.LoreIn(kc, "doctor").Never(t, "but this repo does not")
		if n := strings.Count(kc.Git("status", "--porcelain", "--", ".lore/data/policies"), "policies/"); n != 1 {
			t.Fatalf("the printed command wrote %d policies rows into the repo, want 1:\n%s", n, kc.Git("status", "--porcelain"))
		}
	})
}
