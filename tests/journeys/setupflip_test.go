//go:build journeys && !windows

package journeys

// setupflip_test.go — devco:D-1171 (bug hunt H-432, issue #72; owner
// 2026-12-20: the committed render's targets come from committed inputs
// only). Two machines whose guided setups list different tools (Ida:
// claude_code, with a CLAUDE.md git ignores; Teo: codex) share a repo with
// no context.targets row and no tracked tool file. Whichever machine runs
// `lore render` or `lore fix` first, every machine renders the same
// committed .lore/LORE.md (the generic default), no tracked file changes and
// no tool file appears; each render names the setup's tool and the
// --add-target command that commits it. After Ida runs that command, both
// machines render for claude_code, byte for byte. Before the fix (lore
// 0.1.105) a machine's setup tool list chose the targets: Teo's codex setup
// created AGENTS.md and sized the committed render for codex, and Ida's next
// render flipped it back.

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/tests/teame2e/teamharness"
)

func TestJourneySetupToolsNeverFlipD1171(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"ida-first", "teo-first"} {
		for _, cmd := range []string{"render", "fix"} {
			t.Run(order+"/"+cmd, func(t *testing.T) {
				t.Parallel()
				setupFlipJourney(t, order, cmd)
			})
		}
	}
}

// setupFlipJourney is one order and command of
// TestJourneySetupToolsNeverFlipD1171.
func setupFlipJourney(t *testing.T, order, cmd string) {
	w := NewWorld(t)
	ida := w.Persona("Ida Lund", "ida@example.test").Laptop()
	teo := w.Persona("Teo Marsh", "teo@example.test").Laptop()
	repo := w.Remote("github.com/acme-it/app")
	ic := ida.Clone(repo, "app")
	setup := func(tool, folder string) string {
		return "setups:\n  - name: mine\n    kind: solo\n    default: true\n    tools:\n      - " + tool + "\n    folders:\n      - " + folder + "\n"
	}
	ida.WriteHomeFile(".lore/config.yaml", setup("claude_code", filepath.Dir(ic.Dir)))
	w.Step("day1/ida-sets-up-with-an-ignored-claude-md", func() {
		ic.WriteFile(".gitignore", "CLAUDE.md\n")
		ic.WriteFile("README.md", "# app\n")
		fpCommitPush(t, ic, "app")
		ic.WriteFile("CLAUDE.md", "# my own agent notes\n")
		ida.LoreIn(ic, "init", "--name", "app", "--target", "claude_code").OK(t)
		ida.LoreIn(ic, "rule", "add", "--body", "run the tests before every push", "--severity", "must", "--yes").OK(t)
		// a repo set up before context.targets existed keeps no row
		ida.LoreIn(ic, "policy", "unset", "--key", "context.targets", "--yes").OK(t)
		ida.LoreIn(ic, "render").OK(t)
		fpCommitPush(t, ic, "lore set up")
	})
	tc := teo.Clone(repo, "app")
	teo.WriteHomeFile(".lore/config.yaml", setup("codex", filepath.Dir(tc.Dir)))
	type turn struct {
		name string
		c    *teamharness.Clone
		run  func() string
	}
	idaTurn := turn{"ida", ic, func() string { return ida.LoreIn(ic, cmd).OK(t).Out() }}
	teoTurn := turn{"teo", tc, func() string { return teo.LoreIn(tc, cmd).OK(t).Out() }}
	turns := []turn{idaTurn, teoTurn, idaTurn, teoTurn}
	if order == "teo-first" {
		turns = []turn{teoTurn, idaTurn, teoTurn, idaTurn}
	}
	committed := ignTargetRead(t, ic, ".lore/LORE.md")
	for i, tn := range turns {
		w.Step("day1/"+tn.name+"-runs-lore-"+cmd+"-"+string(rune('1'+i)), func() {
			c := tn.c
			fpSync(t, c)
			out := tn.run()
			if st := c.Git("status", "--porcelain", "--untracked-files=all", "--", "AGENTS.md", "GEMINI.md", ".cursor", ".github", ".claude"); strings.Contains(st, "??") {
				t.Errorf("%s's lore %s added a tool file the repo did not ask for:\n%s\n%s", tn.name, cmd, st, out)
			}
			if st := ignTargetTracked(c); st != "" {
				t.Errorf("%s's lore %s of the committed state changed tracked files:\n%s\n%s", tn.name, cmd, st, out)
			}
			body := ignTargetRead(t, c, ".lore/LORE.md")
			if !strings.Contains(body, "budget generic 16000 bytes") {
				t.Errorf("%s's render is not the default generic one:\n%s\n%s", tn.name, ignTargetHead(body), out)
			}
			if body != committed {
				t.Errorf("%s's render differs byte for byte:\n%s\nwant:\n%s", tn.name, ignTargetHead(body), ignTargetHead(committed))
			}
			if cmd == "render" && tn.name == "teo" {
				// the setup's tool is named with the command that commits it
				for _, want := range []string{"skipped codex (AGENTS.md)", "lore render --add-target codex"} {
					if !strings.Contains(out, want) {
						t.Errorf("Teo's render does not say %q:\n%s", want, out)
					}
				}
			}
			fpCommitPush(t, c, "lore "+cmd+" on "+tn.name)
		})
	}
	w.Step("day2/the-printed-command-commits-claude-code-for-every-machine", func() {
		fpSync(t, ic)
		ida.LoreIn(ic, "render", "--add-target", "claude_code").OK(t)
		fpCommitPush(t, ic, "list claude_code")
		committed = ignTargetRead(t, ic, ".lore/LORE.md")
		if !strings.Contains(committed, "budget claude_code 32000 bytes") {
			t.Errorf("after --add-target claude_code the render is not sized for claude_code:\n%s", ignTargetHead(committed))
		}
		for _, m := range []turn{teoTurn, idaTurn} {
			fpSync(t, m.c)
			out := m.run()
			if st := ignTargetTracked(m.c); st != "" {
				t.Errorf("%s's lore %s after the row changed tracked files:\n%s\n%s", m.name, cmd, st, out)
			}
			if got := ignTargetRead(t, m.c, ".lore/LORE.md"); got != committed {
				t.Errorf("%s's render differs after the row:\n%s", m.name, ignTargetHead(got))
			}
		}
		if _, has := tc.ReadFile("AGENTS.md"); has {
			t.Errorf("Teo's clone got an AGENTS.md no committed setting asks for")
		}
	})
}
