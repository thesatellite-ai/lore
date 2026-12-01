package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
)

// TestOutsideToolHint (devco D-1042, issue #226 item 3): a person-only
// refusal printed to a run lore took for a coding tool says the command
// must be run by a person in a terminal outside that tool, what lore saw,
// and the exact command; the other way out after errs.HintOr stays; an
// error that needs no person, or a run with no tool detected, is untouched.
func TestOutsideToolHint(t *testing.T) {
	claude := ToolSeen{Tool: "Claude Code", Seen: "CLAUDECODE=1 in the environment"}
	personOnly := func(hint string) *errs.Error {
		e := errs.New(errs.PolicyDenied, `rule approve: only a person approves a rule; this looks like the agent "agent:auto/claude_code/abc"`).WithHint(hint)
		e.NeedsPerson = true
		return e
	}
	args := []string{"rule", "approve", "--id", "rul_1"}

	var out, errOut bytes.Buffer
	code := PrintError(&out, &errOut, OutsideTool(personOnly("ask a person to run it in their own terminal"), claude, args), false)
	got := errOut.String()
	for _, want := range []string{
		"[E_POLICY_DENIED] rule approve: only a person approves a rule",
		"hint: this command must be run by a person in a terminal outside Claude Code",
		"lore saw CLAUDECODE=1 in the environment, so a command typed into Claude Code's own shell counts as Claude Code",
		"open a separate terminal in the same folder and run: `lore rule approve --id rul_1`",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "ask a person") || code != 23 {
		t.Errorf("the old hint stays or the exit changed (%d):\n%s", code, got)
	}

	// --json: the envelope's hint says the same, needs_person stays true.
	out.Reset()
	errOut.Reset()
	PrintError(&out, &errOut, OutsideTool(personOnly("a person runs it in their own terminal"), claude, append(args, "--json")), true)
	if j := out.String(); !strings.Contains(j, "outside Claude Code") || !strings.Contains(j, `"needs_person": true`) || !strings.Contains(j, "lore rule approve --id rul_1 --json") {
		t.Errorf("JSON envelope:\n%s", j)
	}

	// the other way out stays after the new sentence
	alt := personOnly("a person runs it in their own terminal" + errs.HintOr + "a person lets agents do it: `lore policy set --key agents.may_manage_people --value true`")
	if h := OutsideTool(alt, claude, args).(*errs.Error).Hint; !strings.HasSuffix(h, errs.HintOr+"a person lets agents do it: `lore policy set --key agents.may_manage_people --value true`") || strings.Contains(h, "own terminal") {
		t.Errorf("alternative lost or old part kept: %q", h)
	}

	// untouched: no tool detected, not person-only, not a lore error
	plain := personOnly("ask a person to run it in their own terminal")
	if OutsideTool(plain, ToolSeen{}, args) != error(plain) {
		t.Error("a run with no tool detected must keep its hint")
	}
	notPerson := errs.New(errs.InvalidInput, "bad")
	if OutsideTool(notPerson, claude, args) != error(notPerson) {
		t.Error("an error that needs no person must stay as it is")
	}
	confirm := errs.New(errs.NeedsConfirm, "confirm")
	if OutsideTool(confirm, claude, args) != error(confirm) {
		t.Error("a confirmation (needs_person by class only) must stay as it is")
	}
}

// TestCommandLineQuotes: the printed command pastes into a POSIX shell
// as the same words.
func TestCommandLineQuotes(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"rule", "approve", "--id", "rul_1"}, "lore rule approve --id rul_1"},
		{[]string{"memory", "add", "--body", "it's two words"}, `lore memory add --body 'it'\''s two words'`},
		{[]string{"x", ""}, "lore x ''"},
		{[]string{"--to", "acme/web", "--key=agents.person_only"}, "lore --to acme/web --key=agents.person_only"},
		{[]string{"a$b", "*"}, "lore 'a$b' '*'"},
	} {
		if got := CommandLine(c.args); got != c.want {
			t.Errorf("CommandLine(%q) = %q, want %q", c.args, got, c.want)
		}
	}
}
