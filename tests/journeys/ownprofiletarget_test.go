//go:build journeys && !windows

package journeys

// ownprofiletarget_test.go — devco:D-1167 (bug hunt H-428, issue #72's
// class): a repo with no context.targets row, a tracked GEMINI.md and a
// tracked MYTOOL.md, where only Ida's machine defines a tool profile for
// MYTOOL.md in its ~/.lore/config.yaml (budget 8000). The committed
// .lore/LORE.md is the same whichever clone renders, in either order: a
// profile of one machine's config.yaml neither chooses nor sizes it. Once
// the printed `lore render --add-target mytool` lists the tool in the
// committed row, Teo's machine defines mytool with another budget and
// still renders the commit byte for byte. Before the fix Ida rendered for
// mytool (8000 bytes) and Teo for gemini_cli (32000), then with the row
// Ida 8000 against Teo 20000, every render rewriting the committed file.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestJourneyOwnProfileKeepsCommittedRenderD1167(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"ida-renders-first", "teo-renders-first"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			w := NewWorld(t)
			ida := w.Persona("Ida Lund", "ida@example.test").Laptop()
			teo := w.Persona("Teo Marsh", "teo@example.test").Laptop()
			repo := w.Remote("github.com/acme-it/app")
			ic := ida.Clone(repo, "app")
			w.Step("day1/ida-sets-up-with-her-own-profile", func() {
				ownProfileConfig(t, ida, 8000)
				ic.WriteFile("GEMINI.md", "# Agent notes\n\nBuild with make.\n")
				ic.WriteFile("MYTOOL.md", "# my tool notes\n")
				fpCommitPush(t, ic, "app")
				ida.LoreIn(ic, "init", "--name", "app").OK(t).Says(t, "mytool (MYTOOL.md)")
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
				if !strings.Contains(committed, "budget gemini_cli 32000 bytes") {
					t.Fatalf("the committed render was chosen or sized by a machine's own profile:\n%s", ignTargetHead(committed))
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
			w.Step("day2/ida-names-her-profile-and-the-fix", func() {
				ida.LoreIn(ic, "render").OK(t).Says(t, "mytool (MYTOOL.md) is a tool profile of your own config.yaml", "lore render --add-target mytool")
				if st := ignTargetTracked(ic); st != "" {
					t.Errorf("Ida's render changed tracked files:\n%s", st)
				}
			})
			w.Step("day2/the-row-names-mytool-and-each-machine-states-another-budget", func() {
				ida.LoreIn(ic, "render", "--add-target", "mytool").OK(t)
				fpCommitPush(t, ic, "wire mytool")
				committed = ignTargetRead(t, ic, ".lore/LORE.md")
				if !strings.Contains(committed, "budget mytool 16000 bytes") {
					t.Errorf("with the row, the committed budget is not the repo's context.budget.default:\n%s", ignTargetHead(committed))
				}
				ownProfileConfig(t, teo, 20000)
				fpSync(t, tc)
				teo.LoreIn(tc, "render").OK(t)
				if st := ignTargetTracked(tc); st != "" {
					t.Errorf("Teo's render with his own budget changed tracked files:\n%s", st)
				}
				if got := ignTargetRead(t, tc, ".lore/LORE.md"); got != committed {
					t.Errorf("Teo's render differs with the row:\n%s\nwant:\n%s", ignTargetHead(got), ignTargetHead(committed))
				}
			})
		})
	}
}

// ownProfileConfig adds a tool profile mytool (MYTOOL.md, budget bytes) to
// m's ~/.lore/config.yaml: a profile that exists on that machine only.
func ownProfileConfig(t *testing.T, m *Machine, budget int) {
	t.Helper()
	cfg := filepath.Join(m.Home, ".lore", "config.yaml")
	b, err := os.ReadFile(cfg)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "\ncontext:") || strings.HasPrefix(string(b), "context:") {
		t.Fatalf("%s already has a context key:\n%s", cfg, b)
	}
	add := "context:\n  profiles:\n    - name: mytool\n      pointer_file: MYTOOL.md\n      import: read\n      budget: " + strconv.Itoa(budget) + "\n"
	if len(b) > 0 && !strings.HasSuffix(string(b), "\n") {
		b = append(b, '\n')
	}
	if err = os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(cfg, append(b, add...), 0o600); err != nil {
		t.Fatal(err)
	}
}
