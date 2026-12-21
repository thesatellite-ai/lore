//go:build journeys && !windows

package journeys

// ignoredtarget_test.go — devco:D-1164 (bug hunt H-425): a repo with no
// context.targets row, whose AGENTS.md git ignores and exists on Ida's
// machine only, next to a tracked GEMINI.md. The committed .lore/LORE.md
// (its budget and stamp) and the tracked GEMINI.md are the same whichever
// clone renders, in either order: Teo's render of Ida's commit changes no
// tracked file and Ida's next render does not change it back. Before the
// fix Ida rendered for codex (16000 bytes) and Teo for gemini_cli (32000)
// plus a pointer block in the tracked GEMINI.md, every render flipping it.
// devco:D-1179: since the repo commits lore files, the hand-written GEMINI.md
// is named with lore render --add-target gemini_cli, not wired: every clone
// renders generic.
// devco:D-1169: Ida's ignored AGENTS.md gets lore's pointer on her machine
// only, and the render says so.

import (
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneyIgnoredToolFileKeepsCommittedRenderD1164(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"ida-renders-first", "teo-renders-first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			w := NewWorld(t)
			ida := w.Persona("Ida Lund", "ida@example.test").Laptop()
			teo := w.Persona("Teo Marsh", "teo@example.test").Laptop()
			repo := w.Remote("github.com/acme-it/app")
			ic := ida.Clone(repo, "app")
			w.Step("day1/ida-sets-up-with-an-ignored-agents-md", func() {
				ic.WriteFile(".gitignore", "AGENTS.md\n")
				ic.WriteFile("GEMINI.md", "# Agent notes\n\nBuild with make.\n")
				fpCommitPush(t, ic, "app")
				ic.WriteFile("AGENTS.md", "# my own agent notes\n")
				ida.LoreIn(ic, "init", "--name", "app", "--target", "codex").OK(t)
				// a repo set up before context.targets existed keeps no row
				ida.LoreIn(ic, "policy", "unset", "--key", "context.targets", "--yes").OK(t)
				ida.LoreIn(ic, "rule", "add", "--body", "run the tests before every push", "--severity", "must", "--yes").OK(t)
				fpCommitPush(t, ic, "lore set up")
			})
			tc := teo.Clone(repo, "app")
			first, second := ic, tc
			firstP, secondP := ida, teo
			if order == "teo-renders-first" {
				first, second, firstP, secondP = tc, ic, teo, ida
			}
			var committed string
			w.Step("day1/first-render-is-committed", func() {
				firstP.LoreIn(first, "render").OK(t)
				fpCommitPush(t, first, "render")
				committed = ignTargetRead(t, first, ".lore/LORE.md")
				// devco:D-1179: a repo set up with lore wires no hand-written
				// tool file without a context.targets row: generic, and the
				// tracked GEMINI.md is named, not written
				if !strings.Contains(committed, "budget generic 16000 bytes") {
					t.Fatalf("the committed render chose its budget from more than the committed setting:\n%s", ignTargetHead(committed))
				}
				if got := ignTargetRead(t, first, "GEMINI.md"); strings.Contains(got, "lore:pointer:start") {
					t.Errorf("the first render wired the hand-written tracked GEMINI.md:\n%s", got)
				}
			})
			w.Step("day1/other-clone-renders-the-same-commit", func() {
				fpSync(t, second)
				r := secondP.LoreIn(second, "render").OK(t)
				if st := ignTargetTracked(second); st != "" {
					t.Errorf("a render of the committed state changed tracked files in the other clone:\n%s\n%s", st, r.Out())
				}
				if got := ignTargetRead(t, second, ".lore/LORE.md"); got != committed {
					t.Errorf("the other clone's render differs byte for byte:\n%s\nwant:\n%s", ignTargetHead(got), ignTargetHead(committed))
				}
			})
			w.Step("day2/ida-names-the-ignored-file-and-the-fix", func() {
				ida.LoreIn(ic, "render").OK(t).Says(t, "AGENTS.md is ignored by git, so lore's pointer in it is for this machine only and it does not choose the targets", "lore render --add-target codex",
					"found gemini_cli files in this repo", "lore render --add-target gemini_cli")
				if st := ignTargetTracked(ic); st != "" {
					t.Errorf("Ida's render changed tracked files:\n%s", st)
				}
			})
			w.Step("day2/the-printed-command-lists-codex-for-every-clone", func() {
				ida.LoreIn(ic, "render", "--add-target", "codex").OK(t)
				fpCommitPush(t, ic, "wire codex")
				committed = ignTargetRead(t, ic, ".lore/LORE.md")
				if !strings.Contains(committed, "budget codex 16000 bytes") {
					t.Errorf("after --add-target codex the render is not for codex:\n%s", ignTargetHead(committed))
				}
				fpSync(t, tc)
				teo.LoreIn(tc, "render").OK(t)
				if st := ignTargetTracked(tc); st != "" {
					t.Errorf("Teo's render after the row changed tracked files:\n%s", st)
				}
				if got := ignTargetRead(t, tc, ".lore/LORE.md"); got != committed {
					t.Errorf("Teo's render differs after the row:\n%s", ignTargetHead(got))
				}
			})
		})
	}
}

// ignTargetRead is rel's text in c, failing the test when it is missing.
func ignTargetRead(t *testing.T, c *teamharness.Clone, rel string) string {
	t.Helper()
	body, ok := c.ReadFile(rel)
	if !ok {
		t.Fatalf("%s missing in %s", rel, c.Dir)
	}
	return body
}

// ignTargetTracked is git status of c's tracked files: a teammate's first
// render stays untracked until someone commits it (N-7), which is not a
// change of the committed render.
func ignTargetTracked(c *teamharness.Clone) string {
	return c.Git("status", "--porcelain", "--untracked-files=no")
}

// ignTargetHead is the first lines of a render (its stamp and budget).
func ignTargetHead(body string) string {
	lines := strings.SplitN(body, "\n", 4)
	return strings.Join(lines[:min(3, len(lines))], "\n")
}
