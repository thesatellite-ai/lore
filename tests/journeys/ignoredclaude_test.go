//go:build journeys && !windows

package journeys

// ignoredclaude_test.go — devco:D-1169 (bug hunt H-430, the reopen of
// devco:D-1164 on issue #72): a repo whose only tool file is a CLAUDE.md
// git ignores on Ida's machine, with no context.targets row. Variant
// "no-tool-file": no tracked tool file at all; variant "hand-written": a
// tracked, hand-written AGENTS.md and GEMINI.md without lore's pointer.
// Whichever clone runs `lore render` or `lore fix` first, every clone
// renders the same committed .lore/LORE.md: the default (generic, its fixed
// budget), no tool file created, and (devco:D-1179, owner 2026-12-21: a
// render wires no hand-written tool file unasked) the tracked hand-written
// files left exactly as they are, each named with lore render --add-target
// (before D-1179 they were wired once by whichever clone rendered). Ida's
// ignored CLAUDE.md gets the pointer on her machine only, and lore fix
// renders exactly when lore render would. Before the fix (lore 0.1.103) the
// first command created an AGENTS.md in a repo with no tool file, and
// lore fix said "current" where lore render then wrote.

import (
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

// ignClaudeNotes is the hand-written text of the tracked tool files of the
// hand-written variant.
const ignClaudeNotes = "# Agent notes\n\nBuild with make.\n"

func TestJourneyIgnoredClaudeOnlyD1169(t *testing.T) {
	t.Parallel()
	for _, variant := range []string{"no-tool-file", "hand-written"} {
		for _, order := range []string{"ida-first", "teo-first"} {
			for _, cmd := range []string{"render", "fix"} {
				t.Run(variant+"/"+order+"/"+cmd, func(t *testing.T) {
					t.Parallel()
					ignClaudeJourney(t, variant, order, cmd)
				})
			}
		}
	}
}

// ignClaudeJourney is one variant, order and command of
// TestJourneyIgnoredClaudeOnlyD1169.
func ignClaudeJourney(t *testing.T, variant, order, cmd string) {
	w := NewWorld(t)
	ida := w.Persona("Ida Lund", "ida@example.test").Laptop()
	teo := w.Persona("Teo Marsh", "teo@example.test").Laptop()
	repo := w.Remote("github.com/acme-it/app")
	ic := ida.Clone(repo, "app")
	toolFiles := map[string]string{}           // tracked tool file -> its committed text
	wantBudget := "budget generic 16000 bytes" // no wired committed tool file: the default (devco:D-1179)
	w.Step("day1/ida-sets-up-with-an-ignored-claude-md", func() {
		ic.WriteFile(".gitignore", "CLAUDE.md\n")
		ic.WriteFile("README.md", "# app\n")
		if variant == "hand-written" {
			for _, f := range []string{"AGENTS.md", "GEMINI.md"} {
				ic.WriteFile(f, ignClaudeNotes)
				toolFiles[f] = ignClaudeNotes
			}
		}
		fpCommitPush(t, ic, "app")
		ic.WriteFile("CLAUDE.md", "# my own agent notes\n")
		ida.LoreIn(ic, "init", "--name", "app", "--target", "claude_code").OK(t)
		ida.LoreIn(ic, "rule", "add", "--body", "run the tests before every push", "--severity", "must", "--yes").OK(t)
		// the committed render an earlier lore wrote for claude_code
		ida.LoreIn(ic, "render").OK(t)
		// a repo set up before context.targets existed keeps no row
		ida.LoreIn(ic, "policy", "unset", "--key", "context.targets", "--yes").OK(t)
		fpCommitPush(t, ic, "lore set up")
	})
	tc := teo.Clone(repo, "app")
	type turn struct {
		name string
		c    *teamharness.Clone
		run  func() string
	}
	idaTurn := turn{"ida", ic, func() string { return ida.LoreIn(ic, cmd).OK(t).Out() }}
	teoTurn := turn{"teo", tc, func() string { return teo.LoreIn(tc, cmd).OK(t).Out() }}
	turns := []turn{idaTurn, teoTurn, idaTurn}
	if order == "teo-first" {
		turns = []turn{teoTurn, idaTurn, teoTurn}
	}
	var committed string
	for i, tn := range turns {
		w.Step("day1/"+tn.name+"-runs-lore-"+cmd+"-"+string(rune('1'+i)), func() {
			c := tn.c
			fpSync(t, c)
			out := tn.run()
			// no tool file added: none appears that the repo does not track
			if st := c.Git("status", "--porcelain", "--untracked-files=all", "--", "AGENTS.md", "GEMINI.md", ".cursor", ".github", ".claude"); strings.Contains(st, "??") {
				t.Errorf("%s's lore %s added a tool file the repo did not ask for:\n%s\n%s", tn.name, cmd, st, out)
			}
			// devco:D-1179: the tracked, hand-written tool files are the
			// person's: never wired without a context.targets row
			for f, text := range toolFiles {
				if got := ignTargetRead(t, c, f); got != text {
					t.Errorf("%s's lore %s wrote into the hand-written tracked %s:\n%s", tn.name, cmd, f, got)
				}
			}
			body := ignTargetRead(t, c, ".lore/LORE.md")
			if !strings.Contains(body, wantBudget) {
				t.Errorf("%s's render is not %q:\n%s\n%s", tn.name, wantBudget, ignTargetHead(body), out)
			}
			if i > 0 {
				if st := ignTargetTracked(c); st != "" {
					t.Errorf("%s's lore %s of the committed state changed tracked files:\n%s\n%s", tn.name, cmd, st, out)
				}
				if body != committed {
					t.Errorf("%s's render differs byte for byte:\n%s\nwant:\n%s", tn.name, ignTargetHead(body), ignTargetHead(committed))
				}
			}
			// the ignored CLAUDE.md is wired on Ida's machine only
			claude, has := c.ReadFile("CLAUDE.md")
			switch {
			case tn.name == "ida" && !strings.Contains(claude, "lore:pointer:start"):
				t.Errorf("Ida's ignored CLAUDE.md has no lore pointer after lore %s:\n%s\n%s", cmd, claude, out)
			case tn.name == "teo" && has:
				t.Errorf("Teo's clone got a CLAUDE.md no committed setting asks for:\n%s", claude)
			}
			fpCommitPush(t, c, "lore "+cmd+" on "+tn.name)
			committed = ignTargetRead(t, c, ".lore/LORE.md")
		})
	}
	w.Step("day2/the-printed-command-sizes-the-render-for-claude-code-in-every-clone", func() {
		fpSync(t, ic)
		r := ida.LoreIn(ic, "render").OK(t).Says(t, "CLAUDE.md is ignored by git, so lore's pointer in it is for this machine only", "lore render --add-target claude_code")
		if variant == "hand-written" {
			r.Says(t, "found codex files in this repo", "lore render --add-target codex", "found gemini_cli files in this repo", "lore render --add-target gemini_cli")
		}
		ida.LoreIn(ic, "render", "--add-target", "claude_code").OK(t)
		fpCommitPush(t, ic, "list claude_code")
		committed = ignTargetRead(t, ic, ".lore/LORE.md")
		// the row lists claude_code alone (devco:D-1179: the hand-written
		// files are named, not listed)
		want := "budget claude_code 32000 bytes"
		if !strings.Contains(committed, want) {
			t.Errorf("after --add-target claude_code the render is not %q:\n%s", want, ignTargetHead(committed))
		}
		if !strings.Contains(ignTargetRead(t, ic, "CLAUDE.md"), "lore:pointer:start") {
			t.Errorf("Ida's CLAUDE.md lost lore's pointer after --add-target claude_code")
		}
		fpSync(t, tc)
		teo.LoreIn(tc, cmd).OK(t)
		if st := ignTargetTracked(tc); st != "" {
			t.Errorf("Teo's lore %s after the row changed tracked files:\n%s", cmd, st)
		}
		if got := ignTargetRead(t, tc, ".lore/LORE.md"); got != committed {
			t.Errorf("Teo's render differs after the row:\n%s", ignTargetHead(got))
		}
	})
}
