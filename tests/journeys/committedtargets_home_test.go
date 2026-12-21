//go:build journeys && !windows

package journeys

// committedtargets_home_test.go — devco:D-1175 (bug hunt H-436, issue
// #79). The repo of shape a (it commits the path rule file lore wrote into
// .claude/rules/lore/, git-ignores CLAUDE.md and has no context.targets
// row of its own) is cloned on a clean laptop and on a laptop that differs
// by ONE machine-level thing: a user-level tool folder (~/.cursor,
// ~/.claude, ~/.codex), a context.targets value under policies: in
// ~/.lore/config.yaml, or an org entry whose store folder the repo is
// linked to and which sets context.targets. In both orders, `lore fix` and
// `lore render` on both laptops change no tracked file, leave .lore/LORE.md
// byte-identical, delete no committed file, create no .cursor/ folder and
// write no AGENTS.md. Before the fix (0.1.107) the config.yaml and the
// linked-folder laptops rendered for claude_code, codex and cursor: they
// re-rendered LORE.md, wrote AGENTS.md, created .cursor/rules/lore.mdc and
// deleted the committed .claude/rules/lore/lore-path-src.md.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneyCommittedTargetsMachineLevelD1175(t *testing.T) {
	t.Parallel()
	const pathFile = ".claude/rules/lore/lore-path-src.md"
	for _, variant := range []string{"home-cursor", "home-claude", "home-codex", "config-policy", "linked-store-folder", "setup-tools", "setup-tools-home-dirs"} {
		t.Run(variant, func(t *testing.T) {
			t.Parallel()
			w := NewWorld(t)
			ida := w.Persona("Ida Lund", "ida@example.test").Laptop()
			teo := w.Persona("Teo Marsh", "teo@example.test").Laptop()
			kai := w.Persona("Kai Berg", "kai@example.test").Laptop()
			repo := w.Remote("github.com/acme-co/app")
			ic := ida.Clone(repo, "app")
			w.Step("day1/ida-sets-up-the-repo", func() {
				ic.WriteFile("README.md", "# app\n")
				ic.WriteFile("src/main.go", "package main\n")
				fpCommitPush(t, ic, "app")
				ida.LoreIn(ic, "init", "--name", "app", "--target", "claude_code").OK(t)
				ida.LoreIn(ic, "rule", "add", "--body", "run the tests before every push", "--severity", "must", "--yes").OK(t)
				ida.LoreIn(ic, "rule", "add", "--body", "keep handlers small", "--severity", "must", "--activation", "glob", "--globs", `["src/**"]`, "--yes").OK(t)
				ida.LoreIn(ic, "render").OK(t)
				fpCommitPush(t, ic, "lore set up")
				ida.LoreIn(ic, "policy", "unset", "--key", "context.targets", "--yes").OK(t)
				ic.WriteFile(".gitignore", ignTargetRead(t, ic, ".gitignore")+"CLAUDE.md\n")
				ic.Git("rm", "-q", "--cached", "CLAUDE.md")
				fpCommitPush(t, ic, "CLAUDE.md is per person")
				if _, ok := ic.ReadFile(pathFile); !ok {
					t.Fatalf("setup: %s is not committed", pathFile)
				}
			})
			// Kai's laptop is the one that differs, by one machine-level thing
			w.Step("day1/kai-laptop-differs-by-"+variant, func() {
				switch variant {
				case "home-cursor":
					kai.WriteHomeFile(".cursor/argv.json", "{}\n")
				case "home-claude":
					kai.WriteHomeFile(".claude/CLAUDE.md", "# my own notes\n")
				case "home-codex":
					kai.WriteHomeFile(".codex/config.toml", "model = \"x\"\n")
				case "config-policy":
					prev, _ := os.ReadFile(kai.LorePath("config.yaml")) //nolint:gosec // the test's own home
					kai.WriteHomeFile(".lore/config.yaml", string(prev)+"policies:\n  context.targets: [claude_code, codex, cursor]\n")
				case "setup-tools", "setup-tools-home-dirs": // devco:D-1179
					prev, _ := os.ReadFile(kai.LorePath("config.yaml")) //nolint:gosec // the test's own home
					kai.WriteHomeFile(".lore/config.yaml", string(prev)+"setups:\n  - name: agency\n    kind: solo\n    default: true\n    tools: [claude_code, codex, cursor, gemini_cli, copilot]\n    folders:\n      - "+kai.Home+"\n")
					if variant == "setup-tools-home-dirs" {
						kai.WriteHomeFile(".cursor/argv.json", "{}\n")
						kai.WriteHomeFile(".claude/CLAUDE.md", "# my own notes\n")
						kai.WriteHomeFile(".codex/config.toml", "model = \"x\"\n")
					}
				case "linked-store-folder":
					notes := w.Remote("github.com/acme-co/lore-notes")
					tools := jPlainRepo(t, kai, w.Remote("github.com/acme-co/tools"), filepath.Join(kai.Home, "work", "tools"))
					kai.LoreIn(tools, "store", "init", "--name", "notes", "--url", notes.SSHURL()).OK(t)
					kai.LoreIn(tools, "org", "create", "--org", "acme", "--store", notes.SSHURL(), "--own", "github.com/acme-co/*",
						"--key", "human:kai@example.test", "--name", "Kai", "--yes").OK(t)
					link := kai.Clone(repo, "app-link")
					kai.LoreIn(link, "org", "link", "--org", "acme", "--project", "app", "--yes").OK(t)
					kai.LoreIn(link, "policy", "set", "--key", "context.targets", "--value", "claude_code,codex,cursor", "--to", "acme/app", "--yes").OK(t)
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
				if _, ok := c.ReadFile(pathFile); !ok {
					t.Errorf("%s: lore %s deleted the committed %s\n%s", who, cmd, pathFile, out)
				}
				if _, err := os.Stat(filepath.Join(c.Dir, ".cursor")); err == nil {
					t.Errorf("%s: lore %s created .cursor/ in a repo that has none\n%s", who, cmd, out)
				}
				if _, ok := c.ReadFile("AGENTS.md"); ok {
					t.Errorf("%s: lore %s wrote AGENTS.md\n%s", who, cmd, out)
				}
			}
			for _, order := range []string{"different-laptop-first", "clean-laptop-first"} {
				for _, cmd := range []string{"fix", "render"} {
					w.Step("day2/"+order+"/both-run-"+cmd, func() {
						kc := kai.Clone(repo, "app-"+order+"-"+cmd)
						tc := teo.Clone(repo, "app-"+order+"-"+cmd)
						kc.WriteFile("CLAUDE.md", "# my notes\n")
						tc.WriteFile("CLAUDE.md", "# my notes\n")
						committed := ignTargetRead(t, tc, ".lore/LORE.md")
						type run struct {
							who string
							m   *Machine
							c   *teamharness.Clone
						}
						runs := []run{{"kai (" + variant + ")", kai, kc}, {"teo (clean)", teo, tc}}
						if order == "clean-laptop-first" {
							runs[0], runs[1] = runs[1], runs[0]
						}
						for _, r := range runs {
							res := r.m.LoreIn(r.c, cmd).OK(t)
							check(r.who, r.c, cmd, committed, res.Out())
						}
					})
				}
			}
			if variant == "config-policy" || variant == "linked-store-folder" {
				w.Step("day2/the-machine-only-value-is-named", func() {
					kc := kai.Clone(repo, "app-named")
					kc.WriteFile("CLAUDE.md", "# my notes\n")
					kai.LoreIn(kc, "render").OK(t).Says(t,
						"context.targets = claude_code, codex, cursor is set in", "not in the repo, so it does not choose the targets of the committed .lore/LORE.md",
						"lore render --add-target claude_code,codex,cursor")
				})
			}
		})
	}
}

// TestJourneyAddTargetInLinkedRepoReachesEveryCloneD1175 (devco:D-1175):
// in a repo that keeps its own notes in .lore/data and is linked to a
// store folder, `lore render --add-target` and `lore policy set --key
// context.targets` (no --to) save the row in the repo's own .lore/data,
// so the commit carries it and a clone on a laptop with no org entry
// renders the same targets; `lore doctor --fix` leaves that row in the
// repo. Before, both wrote the row into the store folder only.
func TestJourneyAddTargetInLinkedRepoReachesEveryCloneD1175(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	kai := w.Persona("Kai Berg", "kai@example.test").Laptop()
	teo := w.Persona("Teo Marsh", "teo@example.test").Laptop()
	repo := w.Remote("github.com/acme-co/app")
	notes := w.Remote("github.com/acme-co/lore-notes")
	kc := kai.Clone(repo, "app")
	w.Step("day1/kai-sets-up-and-links-the-repo", func() {
		kc.WriteFile("README.md", "# app\n")
		fpCommitPush(t, kc, "app")
		kai.LoreIn(kc, "init", "--name", "app", "--target", "generic").OK(t)
		kai.LoreIn(kc, "rule", "add", "--body", "run the tests before every push", "--severity", "must", "--yes").OK(t)
		kai.LoreIn(kc, "policy", "unset", "--key", "context.targets", "--yes").OK(t)
		fpCommitPush(t, kc, "lore set up")
		tools := jPlainRepo(t, kai, w.Remote("github.com/acme-co/tools"), filepath.Join(kai.Home, "work", "tools"))
		kai.LoreIn(tools, "store", "init", "--name", "notes", "--url", notes.SSHURL()).OK(t)
		kai.LoreIn(tools, "org", "create", "--org", "acme", "--store", notes.SSHURL(), "--own", "github.com/acme-co/*",
			"--key", "human:kai@example.test", "--name", "Kai", "--yes").OK(t)
		kai.LoreIn(kc, "org", "link", "--org", "acme", "--project", "app", "--yes").OK(t)
	})
	w.Step("day1/add-target-goes-to-the-repo", func() {
		kai.LoreIn(kc, "render", "--add-target", "codex").OK(t).Says(t, "added codex to context.targets")
		if st := kc.Git("status", "--porcelain", "--", ".lore/data/policies"); !strings.Contains(st, "policies/") {
			t.Fatalf("render --add-target in a linked repo wrote no policy row into .lore/data:\n%s", kc.Git("status", "--porcelain"))
		}
		kai.LoreIn(kc, "policy", "set", "--key", "context.targets", "--value", "codex", "--yes").OK(t).Says(t, "this repo")
		kai.LoreIn(kc, "doctor", "--fix").Never(t, "moved 1 policy row")
		if st := kc.Git("status", "--porcelain", "--", ".lore/data/policies"); !strings.Contains(st, "policies/") {
			t.Fatalf("doctor --fix took the repo's context.targets row out of .lore/data:\n%s", kc.Git("status", "--porcelain"))
		}
		fpCommitPush(t, kc, "list codex")
	})
	w.Step("day2/a-clone-without-the-org-renders-the-same", func() {
		tc := teo.Clone(repo, "app")
		committed := ignTargetRead(t, tc, ".lore/LORE.md")
		teo.LoreIn(tc, "fix").OK(t)
		if st := ignTargetTracked(tc); st != "" {
			t.Errorf("teo: lore fix changed tracked files:\n%s", st)
		}
		if got := ignTargetRead(t, tc, ".lore/LORE.md"); got != committed || !strings.Contains(got, "codex") {
			t.Errorf("teo: .lore/LORE.md differs from the commit or is not rendered for codex:\n%s", ignTargetHead(got))
		}
	})
}
