//go:build journeys && !windows

package journeys

// sharedprofile_test.go — devco:D-1168 (bug hunt H-429, issue #72's
// class): the committed context.targets row names mytool, a tool profile
// each person defines in their own ~/.lore/config.yaml, and the two
// machines define it differently (Ida MYTOOL.md, Teo TOOLS/AGENT.md).
// `lore render --add-target mytool` saves Ida's definition in the repo's
// committed context.profiles setting, so Teo's render of the same commit
// keeps MYTOOL.md and adds no file of his own; Uma, whose machine has no
// definition, renders it too. A repo whose row came before the setting
// says so and the printed command moves the definition into the repo.
// Before the fix Teo's render wired TOOLS/AGENT.md (a new file) and left
// MYTOOL.md to Ida's machine, and Uma's render was refused.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJourneySharedProfileWiresSameFilesD1168(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	ida := w.Persona("Ida Lund", "ida@example.test").Laptop()
	teo := w.Persona("Teo Marsh", "teo@example.test").Laptop()
	uma := w.Persona("Uma Reyes", "uma@example.test").Laptop()
	repo := w.Remote("github.com/acme-it/app")
	ic := ida.Clone(repo, "app")
	sharedProfileConfig(t, ida, "MYTOOL.md", "read")
	sharedProfileConfig(t, teo, "TOOLS/AGENT.md", "at")
	var committed string
	w.Step("day1/ida-lists-her-profile", func() {
		ic.WriteFile("AGENTS.md", "# Agent notes\n\nBuild with make.\n")
		fpCommitPush(t, ic, "app")
		ida.LoreIn(ic, "init", "--name", "app").OK(t)
		ida.LoreIn(ic, "rule", "add", "--body", "run the tests before every push", "--severity", "must", "--yes").OK(t)
		ida.LoreIn(ic, "render", "--add-target", "mytool").OK(t).Says(t, "saved mytool;pointer_file=MYTOOL.md;import=read in context.profiles")
		fpCommitPush(t, ic, "render")
		committed = ignTargetRead(t, ic, "MYTOOL.md")
	})
	for _, who := range []struct {
		name string
		m    *Machine
		says string
	}{
		{"teo-defines-it-differently", teo, "its other definition in your own config.yaml is used for nothing the repo tracks"},
		{"uma-defines-nothing", uma, ""},
	} {
		w.Step("day1/"+who.name, func() {
			c := who.m.Clone(repo, "app")
			r := who.m.LoreIn(c, "render").OK(t)
			if who.says != "" {
				r.Says(t, who.says)
			}
			if st := c.Git("status", "--porcelain", "--untracked-files=all"); sharedProfileChanged(st) {
				t.Errorf("a render of the committed state changed or added files:\n%s\n%s", st, r.Out())
			}
			if got := ignTargetRead(t, c, "MYTOOL.md"); got != committed {
				t.Errorf("MYTOOL.md differs:\n%s\nwant:\n%s", got, committed)
			}
			if _, err := os.Stat(filepath.Join(c.Dir, "TOOLS", "AGENT.md")); err == nil {
				t.Errorf("a machine's own definition wired TOOLS/AGENT.md:\n%s", r.Out())
			}
		})
	}
	w.Step("day2/a-row-from-before-the-setting-moves-its-definition", func() {
		ida.LoreIn(ic, "policy", "unset", "--key", "context.profiles", "--yes").OK(t)
		ida.LoreIn(ic, "render").OK(t).Says(t, "tool profile mytool is defined only in your own config.yaml", "lore render --add-target mytool")
		ida.LoreIn(ic, "render", "--add-target", "mytool").OK(t).Says(t, "saved mytool;pointer_file=MYTOOL.md;import=read in context.profiles", "mytool already in context.targets")
		r := ida.LoreIn(ic, "render").OK(t)
		if strings.Contains(r.Out(), "defined only in your own config.yaml") {
			t.Errorf("the definition is still machine-only after --add-target:\n%s", r.Out())
		}
	})
}

// sharedProfileChanged reports whether status names a file outside .lore/
// (a teammate's first render of .lore/ files stays untracked, N-7).
func sharedProfileChanged(status string) bool {
	for _, l := range strings.Split(strings.TrimSpace(status), "\n") {
		if l != "" && !strings.Contains(l, " .lore/") {
			return true
		}
	}
	return false
}

// sharedProfileConfig gives m's ~/.lore/config.yaml a tool profile mytool
// with pointer file file and import style imp: that machine's own.
func sharedProfileConfig(t *testing.T, m *Machine, file, imp string) {
	t.Helper()
	cfg := filepath.Join(m.Home, ".lore", "config.yaml")
	b, err := os.ReadFile(cfg)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "\ncontext:") || strings.HasPrefix(string(b), "context:") {
		t.Fatalf("%s already has a context key:\n%s", cfg, b)
	}
	if len(b) > 0 && !strings.HasSuffix(string(b), "\n") {
		b = append(b, '\n')
	}
	add := "context:\n  profiles:\n    - name: mytool\n      pointer_file: " + file + "\n      import: " + imp + "\n"
	if err = os.MkdirAll(filepath.Dir(cfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(cfg, append(b, add...), 0o600); err != nil {
		t.Fatal(err)
	}
}
