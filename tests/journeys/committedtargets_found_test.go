//go:build journeys && !windows

package journeys

// committedtargets_found_test.go — devco:D-1179 (bug hunt H-440, issues
// #79 #81, the third report of H-436). The real shape, rebuilt from
// nothing: a repo set up with lore for claude_code (it commits the path
// rule file and .lore/LORE.full.md), whose context.targets row was dropped
// and which later git-ignored CLAUDE.md and .lore/LORE.md and committed a
// hand-written AGENTS.md, .cursorrules and .claude/rules/ file of its own;
// its committed LORE.full.md lags one row behind. One laptop has a setup
// listing five tools, user-level tool folders and a stale ignored
// .lore/LORE.md from an earlier render; the other is clean. In both orders,
// `lore fix` and `lore render` on both laptops wire no hand-written tool
// file (AGENTS.md unchanged, no .cursor/), delete no committed path rule
// file, and leave the same tracked tree on both: the lagging LORE.full.md
// is refreshed on both or on neither. Before (0.1.109) every laptop that
// rendered detected claude_code, codex and cursor: it wrote AGENTS.md's
// pointer, created .cursor/rules/lore.mdc and deleted the committed
// .claude/rules/lore/lore-path-src.md; and lore fix rendered only where
// the ignored .lore/LORE.md existed, so only that laptop refreshed the
// committed LORE.full.md.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneySetUpRepoFoundToolFilesD1179(t *testing.T) {
	t.Parallel()
	const pathFile = ".claude/rules/lore/lore-path-src.md"
	w := NewWorld(t)
	ida := w.Persona("Ida Lund", "ida@example.test").Laptop()
	kai := w.Persona("Kai Berg", "kai@example.test").Laptop()
	teo := w.Persona("Teo Marsh", "teo@example.test").Laptop()
	repo := w.Remote("github.com/acme-co/app")
	ic := ida.Clone(repo, "app")
	var agents, pathBody string
	w.Step("day1/ida-sets-up-the-repo-then-hand-writes-tool-files", func() {
		ic.WriteFile("README.md", "# app\n")
		ic.WriteFile("src/main.go", "package main\n")
		fpCommitPush(t, ic, "app")
		ida.LoreIn(ic, "init", "--name", "app", "--target", "claude_code").OK(t)
		ida.LoreIn(ic, "rule", "add", "--body", "run the tests before every push", "--severity", "must", "--yes").OK(t)
		ida.LoreIn(ic, "rule", "add", "--body", "keep handlers small", "--severity", "must", "--activation", "glob", "--globs", `["src/**"]`, "--yes").OK(t)
		ida.LoreIn(ic, "render").OK(t)
		fpCommitPush(t, ic, "lore set up")
		rendered := ic.Git("rev-parse", "HEAD")
		ida.LoreIn(ic, "policy", "unset", "--key", "context.targets", "--yes").OK(t)
		ida.LoreIn(ic, "rule", "add", "--body", "write the changelog line in the same commit", "--severity", "must", "--yes").OK(t)
		ic.Git("checkout", rendered[:12], "--", ".lore/LORE.full.md") // the committed full file lags one row
		ic.WriteFile(".gitignore", ignTargetRead(t, ic, ".gitignore")+"/CLAUDE.md\n.lore/LORE.md\n")
		ic.Git("rm", "-q", "--cached", "CLAUDE.md", ".lore/LORE.md")
		agents = "# How we work\n\nRun `make test` before every push.\n"
		ic.WriteFile("AGENTS.md", agents)
		ic.WriteFile(".cursorrules", "Prefer small functions.\n")
		ic.WriteFile(".claude/rules/git-commit.md", "# Commits\n\nOne change per commit.\n")
		fpCommitPush(t, ic, "own tool files; CLAUDE.md and LORE.md are per person")
		pathBody = ignTargetRead(t, ic, pathFile)
	})
	w.Step("day1/kai-laptop-has-a-five-tool-setup-and-home-tool-folders", func() {
		prev, _ := os.ReadFile(kai.LorePath("config.yaml")) //nolint:gosec // the test's own home
		kai.WriteHomeFile(".lore/config.yaml", string(prev)+"setups:\n  - name: agency\n    kind: solo\n    default: true\n    tools: [claude_code, codex, cursor, gemini_cli, copilot]\n    folders:\n      - "+kai.Home+"\n")
		kai.WriteHomeFile(".cursor/argv.json", "{}\n")
		kai.WriteHomeFile(".codex/config.toml", "model = \"x\"\n")
		kai.WriteHomeFile(".claude/CLAUDE.md", "# my own notes\n")
	})
	pointer := "<!-- lore:pointer:start -->\n@.lore/LORE.md\n<!-- lore:pointer:end -->\n\n# my notes\n"
	check := func(who string, c *teamharness.Clone, cmd, out string) {
		t.Helper()
		if got, ok := c.ReadFile(pathFile); !ok || got != pathBody {
			t.Errorf("%s: lore %s deleted or changed the committed %s\n%s", who, cmd, pathFile, out)
		}
		if got, _ := c.ReadFile("AGENTS.md"); got != agents {
			t.Errorf("%s: lore %s wrote into the hand-written AGENTS.md:\n%s\n%s", who, cmd, got, out)
		}
		if _, err := os.Stat(filepath.Join(c.Dir, ".cursor")); err == nil {
			t.Errorf("%s: lore %s created .cursor/ in a repo that has none\n%s", who, cmd, out)
		}
		if st := c.Git("status", "--porcelain", "--untracked-files=no", "--", ".", ":!.lore/LORE.full.md"); st != "" {
			t.Errorf("%s: lore %s changed tracked files:\n%s\n%s", who, cmd, st, out)
		}
	}
	for _, order := range []string{"set-up-laptop-first", "clean-laptop-first"} {
		for _, cmd := range []string{"fix", "render"} {
			w.Step("day2/"+order+"/both-run-"+cmd, func() {
				kc := kai.Clone(repo, "app-"+order+"-"+cmd)
				tc := teo.Clone(repo, "app-"+order+"-"+cmd)
				kc.WriteFile("CLAUDE.md", pointer)
				tc.WriteFile("CLAUDE.md", pointer)
				kc.WriteFile(".lore/LORE.md", ignTargetRead(t, kc, ".lore/LORE.full.md")) // an earlier render, stale
				type run struct {
					who string
					m   *Machine
					c   *teamharness.Clone
				}
				runs := []run{{"kai (setup, home folders, stale LORE.md)", kai, kc}, {"teo (clean)", teo, tc}}
				if order == "clean-laptop-first" {
					runs[0], runs[1] = runs[1], runs[0]
				}
				for _, r := range runs {
					res := r.m.LoreIn(r.c, cmd).OK(t)
					check(r.who, r.c, cmd, res.Out())
				}
				if a, b := ignTargetTracked(kc), ignTargetTracked(tc); a != b {
					t.Errorf("lore %s left different tracked trees: kai\n%s\nteo\n%s", cmd, a, b)
				}
				if a, b := ignTargetRead(t, kc, ".lore/LORE.full.md"), ignTargetRead(t, tc, ".lore/LORE.full.md"); a != b {
					t.Errorf("lore %s: LORE.full.md differs between the laptops:\nkai\n%s\nteo\n%s", cmd, ignTargetHead(a), ignTargetHead(b))
				}
			})
		}
	}
	w.Step("day2/render-names-each-found-tool", func() {
		tc := teo.Clone(repo, "app-named")
		teo.LoreIn(tc, "render").OK(t).Says(t,
			"found codex files in this repo", "lore render --add-target codex",
			"found cursor files in this repo", "lore render --add-target cursor")
	})
}
