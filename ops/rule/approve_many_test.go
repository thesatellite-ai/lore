package rule_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/internal/opstest"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/ops/rule"
)

// agentRule adds a rule as a coding agent and returns its id (trust 0.25).
func agentRule(t *testing.T, h *opstest.H, body string) string {
	t.Helper()
	res, err := runAgent(t, h, rule.OpAdd, `{"body":"`+body+`","severity":"must"}`)
	if err != nil {
		t.Fatal(err)
	}
	return h.ID(res)
}

// TestApproveSeveralRules (#226 item 2, devco:D-1044): a person approves
// several agent-written rules in one call, from a comma list or a file of
// ids; one id that cannot be approved refuses the whole call, names that
// id and why, and approves nothing.
func TestApproveSeveralRules(t *testing.T) {
	h := opstest.New(t)
	a, b, c := agentRule(t, h, "Run the linter before every push"), agentRule(t, h, "Pin every tool version"), agentRule(t, h, "Never log tokens")
	mine := add(t, h, `{"body":"Review every migration"}`)

	// One bad id: nothing approved, the report names it.
	bad := "rul_" + strings.Repeat("0", 32)
	_, err := h.Run(rule.OpApprove, `{"id":"`+a+`, `+bad+`"}`)
	if err == nil || !strings.Contains(errs.EnvelopeOf(err).Error.Message, bad) || !strings.Contains(errs.EnvelopeOf(err).Error.Message, "1 of 2 ids cannot be approved") {
		t.Fatalf("approve with a missing id: %v, want a refusal naming %s", err, bad)
	}
	if d := showRule(t, h, a); !d.NeedsApproval {
		t.Fatal("a refused approve of several ids approved one of them")
	}

	out := opstest.Text(h.Must(rule.OpApprove, `{"id":"`+a+`,`+b+`,`+mine+`"}`))
	for _, want := range []string{a + " approved: trust 0.25 → 0.50", b + " approved: trust 0.25 → 0.50", mine + " needs no approval", "2 of 3 rule(s) approved"} {
		if !strings.Contains(out, want) {
			t.Fatalf("approve --id a,b,mine: %q missing in\n%s", want, out)
		}
	}
	for _, id := range []string{a, b} {
		if d := showRule(t, h, id); d.NeedsApproval || d.TrustScore != 0.5 {
			t.Fatalf("%s after approve --id a,b: trust %v", id, d.TrustScore)
		}
	}

	file := filepath.Join(t.TempDir(), "ids.txt")
	if err = os.WriteFile(file, []byte("# rules to approve\n"+c+"\n\n"+a+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out = opstest.Text(h.Must(rule.OpApprove, `{"ids_from":"`+file+`"}`))
	if !strings.Contains(out, c+" approved: trust 0.25 → 0.50") || !strings.Contains(out, "1 of 2 rule(s) approved") {
		t.Fatalf("approve --ids-from: %s", out)
	}
	if _, err = runAgent(t, h, rule.OpApprove, `{"ids_from":"`+file+`"}`); errs.CodeOf(err) != errs.PolicyDenied || !strings.Contains(errs.EnvelopeOf(err).Error.Hint, "lore rule approve --ids-from "+file) {
		t.Fatalf("an agent approving from a file: %v", err)
	}
	if _, err = h.Run(rule.OpApprove, `{}`); errs.CodeOf(err) != errs.InvalidInput {
		t.Fatalf("approve without ids: %v, want E_INVALID_INPUT", err)
	}
	if _, err = h.Run(rule.OpApprove, `{"ids_from":"`+file+`.missing"}`); errs.CodeOf(err) != errs.InvalidInput || !strings.Contains(err.Error(), "cannot read") {
		t.Fatalf("approve --ids-from a missing file: %v", err)
	}
}

// TestAgentRemovalKeepsApproval (#226 item 2, devco:D-1044): an agent edit
// that only deletes text from an approved rule keeps it approved; one that
// also adds text, rewords it or deletes a negation ("Never") puts it back
// in review.
func TestAgentRemovalKeepsApproval(t *testing.T) {
	h := opstest.New(t)
	id := add(t, h, `{"body":"Never log tokens. As the security note says: \"tokens in logs leak to every viewer\"."}`)
	edit := func(body string) rule.Record {
		t.Helper()
		if _, err := runAgent(t, h, rule.OpEdit, `{"id":"`+id+`","body":"`+strings.ReplaceAll(body, `"`, `\"`)+`"}`); err != nil {
			t.Fatal(err)
		}
		return showRule(t, h, id)
	}
	if d := edit("Never log tokens."); d.NeedsApproval || d.TrustScore != 0.5 {
		t.Fatalf("an agent removed a quoted sentence: trust %v needs_approval %v, want it kept at 0.50", d.TrustScore, d.NeedsApproval)
	}
	if d := edit("Never log tokens or secrets."); !d.NeedsApproval || d.TrustScore != 0.25 {
		t.Fatalf("an agent added text: trust %v, want back in review", d.TrustScore)
	}
	h.Must(rule.OpApprove, `{"id":"`+id+`"}`)
	if d := edit("log tokens or secrets."); !d.NeedsApproval {
		t.Fatal("an agent removed Never (the rule now says the opposite) and it stayed approved")
	}
	h.Must(rule.OpApprove, `{"id":"`+id+`"}`)
	if _, err := runAgent(t, h, rule.OpEdit, `{"id":"`+id+`","body":"log tokens","severity":"should"}`); err != nil {
		t.Fatal(err)
	}
	if d := showRule(t, h, id); !d.NeedsApproval {
		t.Fatal("an agent removed text and lowered the severity and the rule stayed approved")
	}
}
