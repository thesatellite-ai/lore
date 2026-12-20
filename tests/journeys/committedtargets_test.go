//go:build journeys && !windows

package journeys

// committedtargets_test.go — devco:D-1174 (bug hunt H-435, issue #72). Two
// clones of the same commit, one on a laptop whose tools left files in the
// working tree that nobody committed (an AGENTS.md, a .cursorrules), one
// without them. Shape a: the repo commits the path rule file lore wrote
// into .claude/rules/lore/ and git-ignores CLAUDE.md, with no
// context.targets row; shape b: a plain repo with no row. In either order,
// `lore fix` and `lore render` in both clones change no tracked file,
// leave .lore/LORE.md byte-identical, delete no committed file, create no
// .cursor/ folder and write nothing into the stray AGENTS.md. Before the
// fix the laptop with the stray files rendered for codex and cursor
// (re-rendered LORE.md, wired the stray AGENTS.md, created
// .cursor/rules/lore.mdc) and every clone deleted the committed path rule
// file.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneyCommittedTargetsOnlyD1174(t *testing.T) {
	t.Parallel()
	const pathFile = ".claude/rules/lore/lore-path-src.md"
	for _, shape := range []string{"committed-path-rules", "plain"} {
		for _, order := range []string{"stray-clone-first", "clean-clone-first"} {
			for _, cmd := range []string{"fix", "render"} {
				t.Run(shape+"/"+order+"/"+cmd, func(t *testing.T) {
					t.Parallel()
					w := NewWorld(t)
					ida := w.Persona("Ida Lund", "ida@example.test").Laptop()
					teo := w.Persona("Teo Marsh", "teo@example.test").Laptop()
					repo := w.Remote("github.com/acme-it/app")
					ic := ida.Clone(repo, "app")
					w.Step("day1/teo-sets-up-the-repo", func() {
						ic.WriteFile("README.md", "# app\n")
						ic.WriteFile("src/main.go", "package main\n")
						fpCommitPush(t, ic, "app")
						if shape == "plain" {
							ida.LoreIn(ic, "init", "--name", "app", "--target", "generic").OK(t)
						} else {
							ida.LoreIn(ic, "init", "--name", "app", "--target", "claude_code").OK(t)
						}
						ida.LoreIn(ic, "rule", "add", "--body", "run the tests before every push", "--severity", "must", "--yes").OK(t)
						ida.LoreIn(ic, "rule", "add", "--body", "keep handlers small", "--severity", "must", "--activation", "glob", "--globs", `["src/**"]`, "--yes").OK(t)
						ida.LoreIn(ic, "render").OK(t)
						fpCommitPush(t, ic, "lore set up")
						// later: no context.targets row (a repo set up before it
						// existed), and CLAUDE.md is each person's own
						ida.LoreIn(ic, "policy", "unset", "--key", "context.targets", "--yes").OK(t)
						if shape != "plain" {
							ic.WriteFile(".gitignore", ignTargetRead(t, ic, ".gitignore")+"CLAUDE.md\n")
							ic.Git("rm", "-q", "--cached", "CLAUDE.md")
						}
						fpCommitPush(t, ic, "CLAUDE.md is per person")
						if _, ok := ic.ReadFile(pathFile); (shape != "plain") != ok {
							t.Fatalf("setup: %s present=%v in shape %s", pathFile, ok, shape)
						}
					})
					// two fresh clones of that commit; Ida's laptop has the stray files
					stray := ida.Clone(repo, "app-ida")
					clean := teo.Clone(repo, "app")
					for _, c := range []*teamharness.Clone{stray, clean} {
						if shape != "plain" {
							c.WriteFile("CLAUDE.md", "# my notes\n")
						}
					}
					stray.WriteFile("AGENTS.md", "# left by a tool\n")
					stray.WriteFile(".cursorrules", "be brief\n")
					committed := ignTargetRead(t, clean, ".lore/LORE.md")
					first, second := stray, clean
					firstP, secondP := ida, teo
					if order == "clean-clone-first" {
						first, second, firstP, secondP = clean, stray, teo, ida
					}
					check := func(who string, c *teamharness.Clone, out string) {
						t.Helper()
						if st := ignTargetTracked(c); st != "" {
							t.Errorf("%s: lore %s changed tracked files:\n%s\n%s", who, cmd, st, out)
						}
						if got := ignTargetRead(t, c, ".lore/LORE.md"); got != committed {
							t.Errorf("%s: .lore/LORE.md differs from the commit:\n%s\nwant:\n%s", who, ignTargetHead(got), ignTargetHead(committed))
						}
						if _, err := os.Stat(filepath.Join(c.Dir, ".cursor")); err == nil {
							t.Errorf("%s: lore %s created .cursor/ in a repo that has none", who, cmd)
						}
						if body, ok := c.ReadFile("AGENTS.md"); ok && strings.Contains(body, "lore") {
							t.Errorf("%s: lore %s wrote into the untracked AGENTS.md:\n%s", who, cmd, body)
						}
					}
					w.Step("day2/both-clones-run-"+cmd, func() {
						r := firstP.LoreIn(first, cmd).OK(t)
						check("first clone", first, r.Out())
						r = secondP.LoreIn(second, cmd).OK(t)
						check("second clone", second, r.Out())
					})
					if shape != "plain" && cmd == "render" {
						w.Step("day2/the-kept-file-and-the-stray-file-are-named", func() {
							ida.LoreIn(stray, "render").OK(t).Says(t,
								pathFile+" is committed, so render leaves it as it is", "git rm -- "+pathFile,
								"AGENTS.md is not committed (git does not track it)", "lore render --add-target codex")
						})
					}
				})
			}
		}
	}
}
