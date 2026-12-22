package renderhost

import (
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/leakcheck"
)

// TestFixedTextIsNoLeak is devco:D-1180: a note that copies a whole render
// makes no line lore wrote itself internal, and every line of its rows.
func TestFixedTextIsNoLeak(t *testing.T) {
	t.Parallel()
	const own = "Pump the tyres of both bikes on the first Sunday of the month before anyone rides"
	rule := pinnedRule{ID: "rul_0190aaaa0000700080000000000000a1", Severity: renderRuleSeverityMust, TrustScore: renderDefaultTrust, Body: own}
	summary, _ := buildBudgetedStep("rnd_1", renderInput{Rules: []pinnedRule{rule}}, fitStep{KeepHigh: keepAll})
	files := summary + "\n" + buildFullFile([]pinnedRule{rule}, nil)
	idx := leakcheck.NewIndex([]leakcheck.IndexRow{{ID: "mem_0190aaaa0000700080000000000000b2", Table: "memories", Texts: []string{files}}}, nil)
	c := &leakcheck.Carried{}
	c.AddText(FixedText()...)
	fixed, _ := buildBudgetedStep("rnd_2", renderInput{}, fitStep{KeepHigh: keepAll})
	item := func(s string) []leakcheck.Item {
		return []leakcheck.Item{{Where: "commit", Path: "x/LORE.md", Content: []byte(s)}}
	}
	if fs := leakcheck.Check(item(fixed), idx, leakcheck.Options{LoreText: c}); len(fs) != 0 {
		t.Errorf("lore's own lines are findings: %+v", fs)
	}
	if fs := leakcheck.Check(item(fixed), idx, leakcheck.Options{}); len(fs) == 0 {
		t.Error("the check matches nothing even without LoreText: the test proves nothing")
	}
	fs := leakcheck.Check(item(own), idx, leakcheck.Options{LoreText: c})
	if len(fs) != 1 || !strings.HasPrefix(fs[0].Passage, "pump the tyres") {
		t.Errorf("a rule's text is no finding: %+v", fs)
	}
}
