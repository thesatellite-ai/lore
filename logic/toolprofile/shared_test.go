package toolprofile

import (
	"strings"
	"testing"
)

// TestSharedDefinitionWinsD1168: devco:D-1168 (bug hunt H-429). A profile
// the repo's committed context.profiles setting defines takes its tracked
// files from there whatever this machine's config.yaml says, and exists on
// a machine that defines nothing; a machine's own profile the repo does
// not define stays as it is.
func TestSharedDefinitionWinsD1168(t *testing.T) {
	item := "mytool;pointer_file=MYTOOL.md;import=read"
	shared, err := ParseShared([]string{item, item}) // two levels, the same item
	if err != nil {
		t.Fatal(err)
	}
	if len(shared) != 1 || SharedItem(shared[0]) != item {
		t.Fatalf("ParseShared = %+v, want one %q", shared, item)
	}
	for _, tc := range []struct {
		name    string
		user    []Profile
		differs bool
	}{
		{"defined differently here", []Profile{{Name: "mytool", PointerFile: "TOOLS/AGENT.md", Import: ImportAt, PrivateFile: "TOOLS/LOCAL.md", SkillDir: "~/.mytool/skills/lore"}}, true},
		{"defined the same here", []Profile{{Name: "mytool", PointerFile: "./MYTOOL.md", Import: ImportRead}}, false},
		{"not defined here", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, err := New(WithShared(tc.user, shared))
			if err != nil {
				t.Fatal(err)
			}
			p, ok := reg.Lookup("mytool")
			if !ok {
				t.Fatal("mytool missing from the registry")
			}
			if p.PointerFile != "MYTOOL.md" || p.Import != ImportRead || !p.Shared() || p.MachineOnly() {
				t.Errorf("mytool = %+v, want the committed MYTOOL.md (read), shared", p)
			}
			if p.LocalDiffers() != tc.differs {
				t.Errorf("LocalDiffers = %v, want %v", p.LocalDiffers(), tc.differs)
			}
			if _, ok := reg.ByPointerFile("TOOLS/AGENT.md"); ok {
				t.Error("this machine's own pointer file is still a target")
			}
			if len(tc.user) > 0 && tc.user[0].SkillDir != "" && p.SkillDir != tc.user[0].SkillDir {
				t.Errorf("the machine-only skill_dir was lost: %q", p.SkillDir)
			}
			sel, err := reg.RepoTargets(RepoTargetsIn{Row: []string{NameCodex, "mytool"}, RowSet: true, Probe: mapProbe{}, Shared: true})
			if err != nil {
				t.Fatal(err)
			}
			notes := strings.Join(sel.DefinitionNotes("lore render --add-target"), "\n")
			if tc.differs != strings.Contains(notes, "comes from the repo's context.profiles setting") {
				t.Errorf("notes = %q", notes)
			}
		})
	}
	// with no context.targets row a committed definition does not choose
	// the targets (the row alone lists them): the tool is named instead
	noRow, err := New(WithShared(nil, shared))
	if err != nil {
		t.Fatal(err)
	}
	sel, err := noRow.RepoTargets(RepoTargetsIn{Probe: mapProbe{"MYTOOL.md": FileWired, "AGENTS.md": FileWired}, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(sel.Profiles) != 1 || sel.Profiles[0].Name != NameCodex || len(sel.Own) != 1 ||
		!strings.Contains(sel.Own[0].OwnNote("lore render --add-target"), "the repo's context.profiles setting defines") {
		t.Errorf("no row: targets %+v, own %+v", sel.Profiles, sel.Own)
	}
	// a machine's own profile the repo does not define stays machine-only
	// and is named with the command that saves it
	reg, err := New(WithShared([]Profile{{Name: "other", PointerFile: "OTHER.md", Import: ImportRead}}, shared))
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := reg.Lookup("other"); !p.MachineOnly() || p.Shared() {
		t.Errorf("other = %+v, want machine-only", p)
	}
	sel, err = reg.RepoTargets(RepoTargetsIn{Row: []string{"other"}, RowSet: true, Probe: mapProbe{}, Shared: true})
	if err != nil {
		t.Fatal(err)
	}
	if notes := strings.Join(sel.DefinitionNotes("lore render --add-target"), "\n"); !strings.Contains(notes, "lore render --add-target other") {
		t.Errorf("notes = %q, want the command that saves other", notes)
	}
}

// TestParseSharedRefusesD1168: an item that is no valid definition, or one
// name defined twice differently across levels, is refused (fail closed).
func TestParseSharedRefusesD1168(t *testing.T) {
	for _, items := range [][]string{
		{"mytool;pointer_file=MYTOOL.md"},             // no import
		{"mytool;pointer_file=../x.md;import=read"},   // outside the repo
		{"codex;pointer_file=X.md;import=read"},       // a built-in's name
		{"mytool;pointer_file=AGENTS.md;import=read"}, // a built-in's file
		{"mytool;pointer=MYTOOL.md;import=read"},      // unknown key
		{"mytool;pointer_file=A.md;import=read", "mytool;pointer_file=B.md;import=read"},
	} {
		if _, err := ParseShared(items); err == nil {
			t.Errorf("ParseShared(%q) = nil error", items)
		}
	}
	p, err := ParseSharedItem("mytool;pointer_file=MYTOOL.md;import=at;path_rules.dir=.mytool/rules;path_rules.style=paths")
	if err != nil {
		t.Fatal(err)
	}
	if !p.HasPathRules() || SharedItem(p) != "mytool;pointer_file=MYTOOL.md;import=at;path_rules.dir=.mytool/rules;path_rules.style=paths" {
		t.Errorf("path rules round trip: %+v -> %q", p, SharedItem(p))
	}
}
