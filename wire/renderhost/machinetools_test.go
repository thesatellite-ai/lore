package renderhost

import (
	"testing"

	"github.com/thesatellite-ai/lore/logic/toolprofile"
)

// TestMachineToolsD1171: devco:D-1171 (bug hunt H-432). In a repo rendered
// with the default (no context.targets row, no tool file) the setup's tools
// no longer choose the committed render, but they still get their private
// import files on this machine (a setup is this machine's); in a repo that
// uses other tools, a skipped setup tool gets none (D-711).
func TestMachineToolsD1171(t *testing.T) {
	reg, err := toolprofile.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	prof := func(n string) toolprofile.Profile {
		p, ok := reg.Lookup(n)
		if !ok {
			t.Fatalf("no profile %s", n)
		}
		return p
	}
	names := func(ps []toolprofile.Profile) []string {
		out := make([]string, 0, len(ps))
		for _, p := range ps {
			out = append(out, p.Name)
		}
		return out
	}
	def := targetPick{
		targets: []contextTarget{{profile: prof(toolprofile.NameGeneric), known: true}},
		sel:     toolprofile.Selection{Reason: toolprofile.ReasonDefault, Skipped: []toolprofile.Profile{prof("claude_code")}},
	}
	if got := names(machineTools(def)); len(got) != 2 || got[1] != "claude_code" {
		t.Errorf("default: machine tools %v, want generic and the setup's claude_code", got)
	}
	used := targetPick{
		targets: []contextTarget{{profile: prof("codex"), file: "AGENTS.md", known: true}},
		sel:     toolprofile.Selection{Reason: toolprofile.ReasonDetected, Skipped: []toolprofile.Profile{prof("claude_code")}},
	}
	if got := names(machineTools(used)); len(got) != 1 || got[0] != "codex" {
		t.Errorf("a repo using codex: machine tools %v, want codex only (D-711)", got)
	}
}
