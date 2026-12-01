//go:build journeys && !windows

package journeys

// agent_rule_approve_many_test.go — a lead approves a batch of rules a
// teammate's coding agent wrote, and the agent later trims one
// (#226 item 2, devco:D-1044). Before the fix every rule took its own
// `lore rule approve` call (a comma list was "not a rule id") and an agent
// edit that only took a quoted sentence out of an approved must rule put
// it back to trust 0.25 "agent-written, not approved". Now one call
// approves them all (--id a,b and --ids-from), all or nothing, and a
// removal-only edit keeps the approval while deleting "Never" does not.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The trimmed rule and its quoted sentence (placeholders).
const (
	jApproveManyQuoted = `Never log tokens. As the security note says: "tokens in logs leak to every viewer".`
	jApproveManyShort  = "Never log tokens."
)

func TestJourneyApproveManyAndTrim(t *testing.T) {
	t.Parallel()
	w := NewWorld(t)
	remote := w.Remote("github.com/review-co/many")
	lead := w.Persona(jReviewLead, jReviewLeadMail).Laptop()
	jReviewIdentity(t, lead, jReviewLead, jReviewLeadMail)
	app := lead.Clone(remote, "many")
	var ids []string

	w.Step("agent-adds-three-must-rules", func() {
		lead.LoreIn(app, "init").OK(t)
		for i, body := range []string{"Run the linter before every push", "Pin every tool version", jApproveManyQuoted} {
			r := jAgentsRun(lead, app, &jClaude, "cc-many", "rule", "add", "--body", body, "--severity", "must", "--yes", "--json").OK(t)
			var out struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal([]byte(r.Stdout), &out); err != nil || !strings.HasPrefix(out.ID, "rul_") {
				t.Fatalf("rule add %d --json: %v\n%s", i, err, r)
			}
			ids = append(ids, out.ID)
		}
	})

	w.Step("a-typo-approves-nothing", func() {
		typo := "rul_" + strings.Repeat("0", 32)
		lead.LoreIn(app, "rule", "approve", "--id", ids[0]+","+typo, "--yes").Refused(t, typo, "1 of 2 ids cannot be approved")
		lead.LoreIn(app, "rule", "list").OK(t).Says(t, ids[0]+" [must/always] Run the linter before every push [agent-written, not approved]")
	})

	w.Step("one-call-approves-them-all", func() {
		lead.LoreIn(app, "rule", "approve", "--id", ids[0]+","+ids[1], "--yes").OK(t).Says(t, ids[0]+" approved: trust 0.25 → 0.50", ids[1]+" approved", "2 of 2 rule(s) approved")
		lead.LoreIn(app, "rule", "approve", "--id", ids[0]+","+ids[1], "--yes").OK(t).Says(t, "none of the 2 rules needed approval")
		file := filepath.Join(t.TempDir(), "ids.txt")
		if err := os.WriteFile(file, []byte(strings.Join(ids, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		lead.LoreIn(app, "rule", "approve", "--ids-from", file, "--yes").OK(t).Says(t, ids[2]+" approved", ids[0]+" needs no approval", "1 of 3 rule(s) approved")
		lead.LoreIn(app, "rule", "list").OK(t).Never(t, "agent-written, not approved")
	})

	w.Step("agent-trims-a-quote-and-it-stays-approved", func() {
		jAgentsRun(lead, app, &jClaude, "cc-many", "rule", "edit", "--id", ids[2], "--body", jApproveManyShort, "--yes").OK(t)
		lead.LoreIn(app, "rule", "show", "--id", ids[2]).OK(t).Says(t, jApproveManyShort).Never(t, "agent-written, not approved")
	})

	w.Step("agent-deletes-never-and-it-goes-back-to-review", func() {
		jAgentsRun(lead, app, &jClaude, "cc-many", "rule", "edit", "--id", ids[2], "--body", "log tokens.", "--yes").OK(t)
		lead.LoreIn(app, "rule", "show", "--id", ids[2]).OK(t).Says(t, "agent-written, not approved")
	})
}
