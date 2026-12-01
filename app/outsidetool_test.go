package app

import (
	"regexp"
	"strings"
	"testing"
)

// ruleIDRe finds a rule id in an output.
var ruleIDRe = regexp.MustCompile(`rul_[0-9a-f]+`)

// TestPersonOnlyRefusalSaysRunOutsideTool (devco D-1042, issue #226 item
// 3): a person who types a person-only command into a coding tool's own
// shell is detected as that tool and refused, as before; the refusal now
// says the command must be run by a person in a terminal outside the tool,
// names the signal lore saw and prints the exact command, for each kind
// of person-only refusal (rule approve, agents.person_only) and each tool
// signal. An agent named by LORE_ACTOR (no tool detected) keeps the old
// hint; a person runs the printed command.
func TestPersonOnlyRefusalSaysRunOutsideTool(t *testing.T) {
	envScopeRepo(t)
	asClaude(t, "sess-d1042")
	code, out, errOut := runCaptured(t, "rule", "add", "--body", "Run the linter before every push.", "--json")
	id := ruleIDRe.FindString(out)
	if code != 0 || id == "" {
		t.Fatalf("agent rule add: exit %d out %s err %s", code, out, errOut)
	}
	asCodex := func() {
		asPerson(t)
		t.Setenv("LORE_HUMAN", "")
		t.Setenv("CODEX_THREAD_ID", "thread-d1042")
	}
	refused := func(name string, args []string, want ...string) {
		t.Helper()
		code, out, errOut := runCaptured(t, args...)
		if code != 23 {
			t.Fatalf("%s: exit %d, want 23 (E_POLICY_DENIED)\nout %s\nerr %s", name, code, out, errOut)
		}
		for _, w := range want {
			if !strings.Contains(out+errOut, w) {
				t.Errorf("%s: missing %q in\nout %s\nerr %s", name, w, out, errOut)
			}
		}
	}

	approve := []string{"rule", "approve", "--id", id}
	refused("claude marker", approve,
		"this command must be run by a person in a terminal outside Claude Code",
		"lore saw CLAUDE_CODE_CHILD_SESSION=1 in the environment",
		"open a separate terminal in the same folder and run: `lore rule approve --id "+id+"`")
	asCodex()
	refused("codex marker", approve,
		"outside Codex (lore saw CODEX_THREAD_ID set in the environment", "`lore rule approve --id "+id+"`")
	refused("codex --json", append(approve, "--json"), `"needs_person": true`, "outside Codex", "lore rule approve --id "+id+" --json")

	// LORE_ACTOR names an agent: no coding tool to leave, the old hint stays.
	asPerson(t)
	t.Setenv("LORE_HUMAN", "")
	t.Setenv("LORE_ACTOR", "agent:release-bot")
	refused("LORE_ACTOR agent", approve, "ask a person to run lore rule approve --id "+id+" in their own terminal")
	t.Setenv("LORE_ACTOR", "")

	// agents.person_only (the engine's check) says the same.
	asPerson(t)
	if code, _, errOut := runCaptured(t, "policy", "set", "agents.person_only", "memory.add", "--yes"); code != 0 {
		t.Fatalf("policy set: exit %d %s", code, errOut)
	}
	asCodex()
	refused("person_only list", []string{"memory", "add", "--body", "a note for the d1042 test"},
		"agents.person_only lists memory.add", "outside Codex", "`lore memory add --body 'a note for the d1042 test'`")

	// the person runs the printed command in their own terminal
	asPerson(t)
	if code, out, errOut := runCaptured(t, approve...); code != 0 || !strings.Contains(out, "approved") {
		t.Fatalf("person approve: exit %d out %s err %s", code, out, errOut)
	}
}
