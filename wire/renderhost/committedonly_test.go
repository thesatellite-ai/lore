package renderhost

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/toolprofile"
	"github.com/thesatellite-ai/lore/wire"
)

// writeUnder writes rel under root, making its folders.
func writeUnder(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestResolveTargetsCommittedOnlyD1174: devco:D-1174 (bug hunt H-435). With
// no context.targets row, a tool file git does not track (here an AGENTS.md
// and a .cursorrules some tool left in one clone, not ignored) never
// chooses the committed render's targets: every clone renders the default.
// It is named (Selection.Local) but not wired; an ignored one still is
// (devco:D-1169). Once committed, the same file chooses.
func TestResolveTargetsCommittedOnlyD1174(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	root := t.TempDir()
	gitIn(t, root, "init", "-q")
	writeUnder(t, root, ".gitignore", "CLAUDE.md\n")
	writeUnder(t, root, "CLAUDE.md", "# mine\n")
	writeUnder(t, root, "AGENTS.md", "# left by a tool\n")
	writeUnder(t, root, ".cursorrules", "be brief\n")
	gitIn(t, root, "add", ".gitignore")
	a, err := wire.New(wire.Options{RepoDir: root, Home: t.TempDir(), FlagActor: "human:alice@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	h := New(Options{App: a})
	none := func(context.Context) ([]string, bool, error) { return nil, false, nil }
	pick, err := h.resolveTargets(ctx, root, nil, none)
	if err != nil {
		t.Fatal(err)
	}
	if pick.sel.Reason != toolprofile.ReasonDefault || len(pick.targets) != 1 || pick.targets[0].profile.Name != toolprofile.NameGeneric {
		t.Fatalf("targets %s (%s), want generic by default: no tool file is committed", describeTargets(pick.targets), pick.sel.Reason)
	}
	var local, wired []string
	for _, p := range pick.sel.Local {
		local = append(local, p.Name)
	}
	for _, p := range pick.ignoredLocal() {
		wired = append(wired, p.Name)
	}
	if !slices.Contains(local, toolprofile.NameCodex) || !slices.Contains(local, toolprofile.NameClaudeCode) {
		t.Errorf("Local %v, want the untracked AGENTS.md and the ignored CLAUDE.md named", local)
	}
	if !slices.Equal(wired, []string{toolprofile.NameClaudeCode}) {
		t.Errorf("wired on this machine %v, want only the ignored CLAUDE.md (an untracked file is left as it is)", wired)
	}
	var w strings.Builder
	h.skippedLines(&w, pick)
	if !strings.Contains(w.String(), "AGENTS.md is not committed (git does not track it)") || !strings.Contains(w.String(), "lore render --add-target codex") {
		t.Errorf("notes do not name the untracked AGENTS.md and its command:\n%s", w.String())
	}
	gitIn(t, root, "add", "AGENTS.md")
	if pick, err = h.resolveTargets(ctx, root, nil, none); err != nil {
		t.Fatal(err)
	}
	if describeTargets(pick.targets) != "codex (AGENTS.md)" {
		t.Errorf("committed AGENTS.md: targets %s, want codex (AGENTS.md)", describeTargets(pick.targets))
	}
}

// TestWritePathRulesKeepsCommittedD1174: devco:D-1174 (bug hunt H-435).
// render never deletes a committed lore-path-* file of a tool that is not
// a target: it is left and named with the commands that keep it current or
// remove it. An uncommitted stale one still goes; since devco:D-1179 a
// committed one in the folder of a tool that IS a target stays too.
func TestWritePathRulesKeepsCommittedD1174(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	reg, err := toolprofile.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	claude, _ := reg.Lookup(toolprofile.NameClaudeCode)
	codex, _ := reg.Lookup(toolprofile.NameCodex)
	root := t.TempDir()
	gitIn(t, root, "init", "-q")
	committed := claude.PathRuleFile("src")
	stray := claude.PathRuleFile("old")
	writeUnder(t, root, committed, "---\npaths:\n  - \"src/**\"\n---\n")
	writeUnder(t, root, stray, "---\npaths:\n  - \"old/**\"\n---\n")
	gitIn(t, root, "add", "--", committed)
	h := New(Options{})
	var w strings.Builder
	if err := h.writePathRules(&w, root, nil, []contextTarget{{profile: codex, known: true}}, reg.Profiles(), fallbackPathFileBudget, false, wire.TrackedIn(ctx, root)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(committed))); err != nil {
		t.Errorf("the committed %s was deleted: %v", committed, err)
	}
	if !strings.Contains(w.String(), committed+" is committed, so render leaves it") || !strings.Contains(w.String(), "git rm -- "+committed) {
		t.Errorf("no note naming the kept %s:\n%s", committed, w.String())
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(stray))); !os.IsNotExist(err) {
		t.Errorf("the uncommitted stale %s was kept: %v", stray, err)
	}
	// devco:D-1179 (owner 2026-12-21, bug hunt H-440: never delete a
	// tracked rule file): claude_code a target again, beside codex (no path
	// loader, so the glob rules stay in LORE.md): the committed file in the
	// target's own folder is kept and named too; an uncommitted stale one
	// there still goes
	writeUnder(t, root, stray, "---\npaths:\n  - \"old/**\"\n---\n")
	w.Reset()
	if err := h.writePathRules(&w, root, nil, []contextTarget{{profile: claude, known: true}, {profile: codex, known: true}}, reg.Profiles(), fallbackPathFileBudget, false, wire.TrackedIn(ctx, root)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(committed))); err != nil {
		t.Errorf("the committed %s in a target's folder was deleted: %v", committed, err)
	}
	if !strings.Contains(w.String(), "the glob rules are in .lore/LORE.md for every target") || !strings.Contains(w.String(), "git rm -- "+committed) {
		t.Errorf("no note naming the kept %s in a target's folder:\n%s", committed, w.String())
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(stray))); !os.IsNotExist(err) {
		t.Errorf("the uncommitted stale %s in a target's folder was kept: %v", stray, err)
	}
}

// TestPrivateFileWantedD1174: devco:D-1174. A setup-only tool's private
// file is written only where its folder already is: no new .cursor/rules/
// for it; a committed target, a file already there, or a root file (its
// folder is the repo) still get it; a tool not of this machine never.
func TestPrivateFileWantedD1174(t *testing.T) {
	root := t.TempDir()
	const cursorPrivate, claudePrivate = ".cursor/rules/lore-private.mdc", "CLAUDE.local.md"
	if privateFileWanted(root, cursorPrivate, "", true, false) {
		t.Error("a setup-only tool's private file would create .cursor/rules/")
	}
	if !privateFileWanted(root, cursorPrivate, "", true, true) {
		t.Error("a committed target lost its private file")
	}
	if !privateFileWanted(root, claudePrivate, "", true, false) {
		t.Error("a root private file (no new folder) was refused")
	}
	if privateFileWanted(root, claudePrivate, "", false, true) {
		t.Error("a tool not of this machine got the import lines")
	}
	writeUnder(t, root, ".cursor/rules/team.mdc", "x\n")
	if !privateFileWanted(root, cursorPrivate, "", true, false) {
		t.Error("the folder exists, yet the setup tool's private file was refused")
	}
}

// TestResolveTargetsSetUpRepoD1179: devco:D-1179 (bug hunt H-440, issues
// #79 #81). The real shape: a repo set up with lore commits
// .lore/LORE.full.md, git-ignores CLAUDE.md (the only file carrying lore's
// pointer) and commits a hand-written AGENTS.md and .cursorrules. With no
// context.targets row, render wires none of them: generic, codex and
// cursor named with lore render --add-target (before: detected, so render
// wrote AGENTS.md's pointer and created .cursor/rules/lore.mdc on every
// machine that rendered). Before the repo commits lore files, the same
// tool files are its first render's targets as before.
func TestResolveTargetsSetUpRepoD1179(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	root := t.TempDir()
	gitIn(t, root, "init", "-q")
	writeUnder(t, root, ".gitignore", "CLAUDE.md\n.lore/LORE.md\n")
	writeUnder(t, root, "CLAUDE.md", "<!-- lore:pointer:start -->\n@.lore/LORE.md\n<!-- lore:pointer:end -->\n")
	writeUnder(t, root, "AGENTS.md", "# how we work\n")
	writeUnder(t, root, ".cursorrules", "be brief\n")
	gitIn(t, root, "add", ".gitignore", "AGENTS.md", ".cursorrules")
	a, err := wire.New(wire.Options{RepoDir: root, Home: t.TempDir(), FlagActor: "human:alice@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	h := New(Options{App: a})
	none := func(context.Context) ([]string, bool, error) { return nil, false, nil }
	pick, err := h.resolveTargets(ctx, root, nil, none)
	if err != nil {
		t.Fatal(err)
	}
	if got := describeTargets(pick.targets); got != "codex (AGENTS.md), cursor (.cursor/rules/lore.mdc)" {
		t.Errorf("a repo not set up yet: targets %s, want its committed tool files", got)
	}
	writeUnder(t, root, ".lore/LORE.full.md", "# full\n")
	gitIn(t, root, "add", ".lore/LORE.full.md")
	if pick, err = h.resolveTargets(ctx, root, nil, none); err != nil {
		t.Fatal(err)
	}
	if pick.sel.Reason != toolprofile.ReasonDefault || describeTargets(pick.targets) != toolprofile.NameGeneric {
		t.Fatalf("set-up repo: targets %s (%s), want generic: no committed file carries lore's pointer", describeTargets(pick.targets), pick.sel.Reason)
	}
	var w strings.Builder
	h.printTargetPick(&w, pick)
	for _, want := range []string{toolprofile.FoundReason, "found codex files", "lore render --add-target codex", "found cursor files", "lore render --add-target cursor"} {
		if !strings.Contains(w.String(), want) {
			t.Errorf("render notes do not say %q:\n%s", want, w.String())
		}
	}
	if strings.Contains(w.String(), "found claude_code files") {
		t.Errorf("claude_code named twice (it is the ignored CLAUDE.md's):\n%s", w.String())
	}
}
