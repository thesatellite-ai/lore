package toolprofile

import (
	"strings"
	"testing"
	"testing/fstest"
)

// TestRepoTargetsLocalFilesD1164: devco:D-1164 (bug hunt H-425). With no
// context.targets row, a tool file git ignores in this clone (Local) never
// chooses the targets: a clone with an ignored AGENTS.md picks what a clone
// without it picks, so both render the same committed .lore/LORE.md. The
// ignored file is named in Selection.Local; a row still decides alone.
func TestRepoTargetsLocalFilesD1164(t *testing.T) {
	reg, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	ignored := func(files ...string) func(string) bool {
		return func(rel string) bool {
			for _, f := range files {
				if f == rel {
					return true
				}
			}
			return false
		}
	}
	// the report's shape: the ignored file is wired here, a tracked one is not
	here := mapProbe{"AGENTS.md": FileWired, "GEMINI.md": FilePresent}
	other := mapProbe{"GEMINI.md": FilePresent} // a clone without the ignored file
	a, err := reg.RepoTargets(RepoTargetsIn{Probe: here, Local: ignored("AGENTS.md")})
	if err != nil {
		t.Fatal(err)
	}
	b, err := reg.RepoTargets(RepoTargetsIn{Probe: other, Local: ignored("AGENTS.md")})
	if err != nil {
		t.Fatal(err)
	}
	if names(a.Profiles) != names(b.Profiles) || a.Reason != b.Reason || names(a.Profiles) != "gemini_cli" {
		t.Errorf("the two clones pick %s (%s) and %s (%s); want gemini_cli in both", names(a.Profiles), a.Reason, names(b.Profiles), b.Reason)
	}
	if got := names(a.Local); got != "codex" {
		t.Errorf("Local = %q, want codex (AGENTS.md is ignored here)", got)
	}
	if len(a.Unwired) != 0 || len(b.Local) != 0 {
		t.Errorf("unwired %s local(b) %s, want none", names(a.Unwired), names(b.Local))
	}
	if note := a.Local[0].LocalNote("lore render --add-target"); !strings.Contains(note, "AGENTS.md is ignored by git") || !strings.HasSuffix(note, "lore render --add-target codex") {
		t.Errorf("LocalNote = %q", note)
	}

	// only an ignored file: the fallback, as in a clone without it
	only := mapProbe{"CLAUDE.md": FilePresent}
	sel, err := reg.RepoTargets(RepoTargetsIn{Probe: only, Local: ignored("CLAUDE.md")})
	if err != nil {
		t.Fatal(err)
	}
	if names(sel.Profiles) != FallbackName || sel.Reason != ReasonFallback || names(sel.Local) != "claude_code" {
		t.Errorf("only an ignored CLAUDE.md: %s (%s) local %s; want the fallback", names(sel.Profiles), sel.Reason, names(sel.Local))
	}

	// a setup tool whose pointer file git ignores (present or not) is no
	// pick either: a clone without that setup would pick the fallback
	sel, err = reg.RepoTargets(RepoTargetsIn{Probe: mapProbe{}, Setup: []string{"claude_code"}, Local: ignored("CLAUDE.md")})
	if err != nil {
		t.Fatal(err)
	}
	if names(sel.Profiles) != FallbackName || sel.Reason != ReasonFallback {
		t.Errorf("setup claude_code with CLAUDE.md ignored: %s (%s); want the fallback", names(sel.Profiles), sel.Reason)
	}
	sel, err = reg.RepoTargets(RepoTargetsIn{Probe: mapProbe{}, Setup: []string{"claude_code", "cursor"}, Local: ignored("CLAUDE.md")})
	if err != nil {
		t.Fatal(err)
	}
	if names(sel.Profiles) != "cursor" || sel.Reason != ReasonSetup {
		t.Errorf("setup claude_code,cursor with CLAUDE.md ignored: %s (%s); want cursor", names(sel.Profiles), sel.Reason)
	}

	// a Detect file git ignores does not detect its tool
	cursorrules := fsProbe{fs: fstest.MapFS{".cursorrules": {Data: []byte("be terse\n")}}}
	if sel, err = reg.RepoTargets(RepoTargetsIn{Probe: cursorrules}); err != nil || names(sel.Profiles) != "cursor" {
		t.Fatalf("tracked .cursorrules: %s %v; want cursor", names(sel.Profiles), err)
	}
	sel, err = reg.RepoTargets(RepoTargetsIn{Probe: cursorrules, Local: ignored(".cursorrules")})
	if err != nil {
		t.Fatal(err)
	}
	if names(sel.Profiles) != FallbackName {
		t.Errorf("ignored .cursorrules: %s; want the fallback", names(sel.Profiles))
	}

	// the committed row decides alone: the ignored file's tool stays a target
	sel, err = reg.RepoTargets(RepoTargetsIn{Row: []string{"codex"}, RowSet: true, Probe: here, Local: ignored("AGENTS.md")})
	if err != nil {
		t.Fatal(err)
	}
	if names(sel.Profiles) != "codex" || sel.Reason != ReasonSetting || len(sel.Local) != 0 {
		t.Errorf("row codex: %s (%s) local %s", names(sel.Profiles), sel.Reason, names(sel.Local))
	}

	// no Local (lore init, which saves its pick as the row): as before
	sel, err = reg.RepoTargets(RepoTargetsIn{Probe: here})
	if err != nil {
		t.Fatal(err)
	}
	if names(sel.Profiles) != "codex" || sel.Reason != ReasonWired {
		t.Errorf("no Local: %s (%s); want the wired codex", names(sel.Profiles), sel.Reason)
	}
}

// TestRepoTargetsOwnProfilesD1167: devco:D-1167 (bug hunt H-428). With no
// context.targets row, a Shared choice (the committed render's targets)
// sees the built-in profiles only: a clone whose machine defines a profile
// for a tracked MYTOOL.md picks what a clone without that profile picks.
// The own tool is named in Selection.Own; lore init (not Shared) and a row
// still see every profile.
func TestRepoTargetsOwnProfilesD1167(t *testing.T) {
	mine, err := New([]Profile{{Name: "mytool", PointerFile: "MYTOOL.md", Import: ImportRead, Budget: 8000}})
	if err != nil {
		t.Fatal(err)
	}
	bare, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, probe := range []mapProbe{
		{"MYTOOL.md": FileWired, "GEMINI.md": FileWired},     // both wired by an earlier render
		{"MYTOOL.md": FilePresent, "GEMINI.md": FilePresent}, // a fresh repo: both detected
		{"MYTOOL.md": FileWired},                             // only the own tool: the fallback
	} {
		a, err := mine.RepoTargets(RepoTargetsIn{Probe: probe, Shared: true})
		if err != nil {
			t.Fatal(err)
		}
		b, err := bare.RepoTargets(RepoTargetsIn{Probe: probe, Shared: true})
		if err != nil {
			t.Fatal(err)
		}
		if names(a.Profiles) != names(b.Profiles) || a.Reason != b.Reason {
			t.Errorf("%v: the machine with the profile picks %s (%s), the one without %s (%s); want the same", probe, names(a.Profiles), a.Reason, names(b.Profiles), b.Reason)
		}
		if got := names(a.Own); got != "mytool" || len(b.Own) != 0 {
			t.Errorf("%v: Own = %q / %q, want mytool / none", probe, got, names(b.Own))
		}
	}
	// a setup listing the own tool in a repo with no tool file: the
	// committed default (devco:D-1169: generic, no tool file written)
	sel, err := mine.RepoTargets(RepoTargetsIn{Probe: mapProbe{}, Setup: []string{"mytool"}, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if names(sel.Profiles) != NameGeneric || names(sel.Own) != "mytool" {
		t.Errorf("setup of an own tool: %s own %s; want the default (generic) and mytool named", names(sel.Profiles), names(sel.Own))
	}
	if note := sel.Own[0].OwnNote("lore render --add-target"); !strings.Contains(note, "tool profile of your own config.yaml") || !strings.HasSuffix(note, "lore render --add-target mytool") {
		t.Errorf("OwnNote = %q", note)
	}
	// lore init's choice (not Shared) is saved as the row: every profile
	init, err := mine.RepoTargets(RepoTargetsIn{Probe: mapProbe{"MYTOOL.md": FilePresent}})
	if err != nil {
		t.Fatal(err)
	}
	if names(init.Profiles) != "mytool" || len(init.Own) != 0 {
		t.Errorf("init: %s own %s, want mytool", names(init.Profiles), names(init.Own))
	}
	// a row naming the own tool decides alone
	row, err := mine.RepoTargets(RepoTargetsIn{Row: []string{"mytool"}, RowSet: true, Probe: mapProbe{"MYTOOL.md": FileWired}, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if names(row.Profiles) != "mytool" || row.Reason != ReasonSetting {
		t.Errorf("row: %s (%s)", names(row.Profiles), row.Reason)
	}
}
