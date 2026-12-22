package leakcheck

import "testing"

// TestCarriedHolds is devco:D-1180: a finding in a file lore generated is
// carried only when the repo's own live rows hold every word of it.
func TestCarriedHolds(t *testing.T) {
	t.Parallel()
	const (
		id   = "rul_0190aaaa0000700080000000000000a1"
		gone = "rul_0190aaaa0000700080000000000000b2"
		text = "keep every receipt of the garden project in one folder and sort them by month"
	)
	var c Carried
	c.AddRow([]byte(`{"_table":"rules","id":"` + id + `","title":"receipts of the garden","body":"Keep every receipt of the garden project in one folder, and sort them by month."}`))
	c.AddRow([]byte(`{"_table":"rules","_deleted":true,"id":"` + gone + `","body":"the spare key of the shed is with the neighbour two doors down"}`))
	c.AddRow([]byte("not a row"))
	for _, tc := range []struct {
		name string
		f    Finding
		want bool
	}{
		{"a passage of a row", Finding{Rule: RuleText, Passage: text}, true},
		{"a run from a title into its body", Finding{Rule: RuleText, Passage: "receipts of the garden keep every receipt of the garden project"}, true},
		{"one word more than the row holds", Finding{Rule: RuleText, Passage: text + " paid"}, false},
		{"a deleted row's text", Finding{Rule: RuleText, Passage: "the spare key of the shed is with the neighbour two doors down"}, false},
		{"no passage", Finding{Rule: RuleText}, false},
		{"the id of a row", Finding{Rule: RuleID, Literal: id}, true},
		{"the id of a deleted row", Finding{Rule: RuleID, Literal: gone}, false},
		{"an address", Finding{Rule: RuleID, Literal: "bob@example.com"}, false},
		{"a metadata value", Finding{Rule: RuleExactToken, Passage: text}, false},
		{"a secret", Finding{Rule: RuleSecret, Passage: text}, false},
	} {
		if got := c.Holds(tc.f); got != tc.want {
			t.Errorf("%s: Holds = %v, want %v", tc.name, got, tc.want)
		}
	}
	if (&Carried{}).Holds(Finding{Rule: RuleText, Passage: text}) {
		t.Error("no rows hold a passage")
	}
}

// TestCheckLoreTextIsNotInternal is devco:D-1180: a note that quotes lore's
// own fixed text does not make that text internal; the note's own words are.
func TestCheckLoreTextIsNotInternal(t *testing.T) {
	t.Parallel()
	const lore, own = "read this file before answering it holds the rules of the project", "the boat is moored behind the old mill until the end of may"
	idx := NewIndex([]IndexRow{{ID: "mem_0190aaaa0000700080000000000000c3", Table: "memories", Texts: []string{lore + "\n" + own}}}, nil)
	item := []Item{{Where: "commit AGENTS.md", Path: "AGENTS.md", Content: []byte(lore + "\n\nx\n\n" + own + "\n")}}
	if n := len(Check(item, idx, Options{})); n != 2 {
		t.Fatalf("without LoreText: %d findings, want both passages", n)
	}
	c := &Carried{}
	c.AddText(lore)
	fs := Check(item, idx, Options{LoreText: c})
	if len(fs) != 1 || fs[0].Passage != own {
		t.Fatalf("with LoreText: %+v, want the note's own passage only", fs)
	}
}
