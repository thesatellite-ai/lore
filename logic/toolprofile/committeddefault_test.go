package toolprofile

import (
	"path"
	"testing"
)

// globProbe is a mapProbe that is also a Finder over its own file list.
type globProbe struct {
	mapProbe
	files []string
}

// Matches implements Finder.
func (g globProbe) Matches(pattern string) []string {
	var out []string
	for _, f := range g.files {
		if ok, _ := path.Match(pattern, f); ok {
			out = append(out, f)
		}
	}
	return out
}

// TestCommittedChoiceD1169: devco:D-1169 (bug hunt H-430, the reopen of
// D-1164). With no context.targets row, a Shared choice (the committed
// render) is the same in a clone with an ignored CLAUDE.md and in one
// without it: with no tool file in the repo, the default generic (no tool
// file written or created) instead of the codex fallback that created
// AGENTS.md; the setup's tools named (Skipped), never chosen (D-1171); the repo's own tool files and a
// tracked file carrying lore's pointer choose as before; the ignored file
// is named (Local), never chosen.
func TestCommittedChoiceD1169(t *testing.T) {
	reg, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	claudeIgnored := func(rel string) bool { return rel == "CLAUDE.md" }
	shared := func(p Probe, setup ...string) Selection {
		t.Helper()
		sel, err := reg.RepoTargets(RepoTargetsIn{Probe: p, Local: claudeIgnored, Setup: setup, Shared: true})
		if err != nil {
			t.Fatal(err)
		}
		return sel
	}
	cases := []struct {
		name                  string
		here, other           Probe // the clone with the ignored CLAUDE.md, and one without it
		setup                 []string
		want                  string
		reason                Reason
		unwired, skipped, loc string
	}{
		{name: "only an ignored CLAUDE.md (variant A)",
			here: mapProbe{"CLAUDE.md": FileWired}, other: mapProbe{},
			want: NameGeneric, reason: ReasonDefault, loc: "claude_code"},
		{name: "only an ignored CLAUDE.md, the setup lists it",
			here: mapProbe{"CLAUDE.md": FileWired}, other: mapProbe{}, setup: []string{"claude_code"},
			want: NameGeneric, reason: ReasonDefault, loc: "claude_code"},
		{name: "plus tracked hand-written AGENTS.md and GEMINI.md (variant B)",
			here:  mapProbe{"CLAUDE.md": FilePresent, "AGENTS.md": FilePresent, "GEMINI.md": FilePresent},
			other: mapProbe{"AGENTS.md": FilePresent, "GEMINI.md": FilePresent}, setup: []string{"claude_code", "cursor"},
			want: "codex,gemini_cli", reason: ReasonDetected, skipped: "cursor", loc: "claude_code"},
		// devco:D-1171 (owner 2026-12-20): the setup's tools no longer
		// choose (A-9 now holds for lore init only, which saves the row)
		{name: "no tool file: generic, the setup's tools named",
			here: mapProbe{"CLAUDE.md": FilePresent}, other: mapProbe{}, setup: []string{"claude_code", "cursor", "gemini_cli"},
			want: NameGeneric, reason: ReasonDefault, skipped: "cursor,gemini_cli", loc: "claude_code"},
		{name: "a tool seen by its folders",
			here:  globProbe{mapProbe{"CLAUDE.md": FilePresent}, []string{".cursor/rules/style.mdc"}},
			other: globProbe{mapProbe{}, []string{".cursor/rules/style.mdc"}},
			want:  "cursor", reason: ReasonDetected, loc: "claude_code"},
		{name: "a tracked file carrying lore's pointer keeps its tool",
			here:  mapProbe{"CLAUDE.md": FileWired, "AGENTS.md": FileWired, "GEMINI.md": FilePresent},
			other: mapProbe{"AGENTS.md": FileWired, "GEMINI.md": FilePresent}, setup: []string{"gemini_cli"},
			want: "codex", reason: ReasonWired, unwired: "gemini_cli", loc: "claude_code"},
	}
	for _, c := range cases {
		a, b := shared(c.here, c.setup...), shared(c.other, c.setup...)
		if names(a.Profiles) != c.want || a.Reason != c.reason {
			t.Errorf("%s: %s (%s), want %s (%s)", c.name, names(a.Profiles), a.Reason, c.want, c.reason)
		}
		if names(a.Profiles) != names(b.Profiles) || a.Reason != b.Reason {
			t.Errorf("%s: the clone with the ignored file picks %s (%s), the one without %s (%s); want the same", c.name, names(a.Profiles), a.Reason, names(b.Profiles), b.Reason)
		}
		if names(a.Unwired) != c.unwired || names(a.Skipped) != c.skipped || names(a.Local) != c.loc {
			t.Errorf("%s: unwired %q skipped %q local %q, want %q %q %q", c.name,
				names(a.Unwired), names(a.Skipped), names(a.Local), c.unwired, c.skipped, c.loc)
		}
		if len(b.Local) != 0 {
			t.Errorf("%s: the clone without the file has local %s", c.name, names(b.Local))
		}
	}
	// lore init (not Shared) still picks from the files it finds: it saves
	// its pick as the committed row
	init, err := reg.RepoTargets(RepoTargetsIn{Probe: mapProbe{"AGENTS.md": FilePresent}})
	if err != nil {
		t.Fatal(err)
	}
	if names(init.Profiles) != "codex" || init.Reason != ReasonDetected {
		t.Errorf("init: %s (%s), want codex (detected)", names(init.Profiles), init.Reason)
	}
	// a row decides alone
	row, err := reg.RepoTargets(RepoTargetsIn{Row: []string{"claude_code"}, RowSet: true, Probe: mapProbe{}, Local: claudeIgnored, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if names(row.Profiles) != "claude_code" || row.Reason != ReasonSetting {
		t.Errorf("row: %s (%s), want claude_code (setting)", names(row.Profiles), row.Reason)
	}
}

// TestCommittedChoiceD1171: devco:D-1171 (bug hunt H-432, issue #72; owner
// 2026-12-20: the committed render's targets come from committed inputs
// only). With no context.targets row and no tool file in the repo, two
// machines whose setups list different tools (or none) make the same
// Shared choice: generic, with each machine's setup tools named (Skipped)
// so render prints the --add-target command. lore init (not Shared) still
// takes the setup's tools: it saves them as the committed row.
func TestCommittedChoiceD1171(t *testing.T) {
	reg, err := New(nil)
	if err != nil {
		t.Fatal(err)
	}
	ignored := func(rel string) bool { return rel == "CLAUDE.md" }
	setups := []struct {
		name    string
		probe   Probe
		setup   []string
		skipped string
	}{
		{"machine A: claude_code, ignored CLAUDE.md", mapProbe{"CLAUDE.md": FileWired}, []string{"claude_code"}, ""},
		{"machine B: codex", mapProbe{}, []string{"codex"}, "codex"},
		{"machine C: two tools", mapProbe{}, []string{"gemini_cli", "cursor"}, "cursor,gemini_cli"},
		{"machine D: no setup", mapProbe{}, nil, ""},
	}
	for _, m := range setups {
		sel, err := reg.RepoTargets(RepoTargetsIn{Probe: m.probe, Local: ignored, Setup: m.setup, Shared: true})
		if err != nil {
			t.Fatal(err)
		}
		if names(sel.Profiles) != NameGeneric || sel.Reason != ReasonDefault {
			t.Errorf("%s: %s (%s), want %s (%s) on every machine", m.name, names(sel.Profiles), sel.Reason, NameGeneric, ReasonDefault)
		}
		if names(sel.Skipped) != m.skipped {
			t.Errorf("%s: skipped %q, want %q (named with the --add-target command)", m.name, names(sel.Skipped), m.skipped)
		}
	}
	init, err := reg.RepoTargets(RepoTargetsIn{Probe: mapProbe{}, Setup: []string{"codex"}})
	if err != nil {
		t.Fatal(err)
	}
	if names(init.Profiles) != "codex" || init.Reason != ReasonSetup {
		t.Errorf("init: %s (%s), want codex (setup): init saves it as the row", names(init.Profiles), init.Reason)
	}
}
