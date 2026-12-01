package trust

import "testing"

// TestOnlyRemoves pins which agent edits keep a rule's approval (#226
// item 2, devco:D-1044): deleting text keeps it; adding, rewording,
// reordering or deleting a turn word (a negation, a limit, a severity
// word) does not.
func TestOnlyRemoves(t *testing.T) {
	quote := `Never log tokens. As the security note says: "tokens in logs leak to every viewer".`
	cases := []struct {
		name, before, after string
		want                bool
	}{
		{"a quoted passage removed", quote, "Never log tokens.", true},
		{"the same text", quote, quote, true},
		{"whitespace and case only", "Run the linter\nbefore every push", "run the linter before every push", true},
		{"a clause removed, curly apostrophe kept", "Don’t push to main; see the release note for why", "Don't push to main", true},
		{"a word added", "Pin every tool version", "Pin every tool version in go.mod", false},
		{"removes and adds", quote, "Never log tokens or secrets.", false},
		{"reworded", "Never log tokens", "Never print tokens", false},
		{"reordered", "Run lint then test", "Run test then lint", false},
		{"negation removed", "Never log tokens.", "log tokens.", false},
		{"not removed", "Do not commit secrets", "Do commit secrets", false},
		{"n't removed", "Don't push on Fridays", "push on Fridays", false},
		{"only removed", "Deploy only from the release branch", "Deploy from the release branch", false},
		{"unless removed", "Run every test unless the change is docs", "Run every test the change is docs", false},
		{"severity word removed", "You must sign commits", "You sign commits", false},
		{"part of a word removed", "Treat the input as unsafe", "Treat the input as safe", false},
		{"nothing left", "Never log tokens", ".", false},
		{"empty", "Never log tokens", "", false},
	}
	for _, c := range cases {
		if got := OnlyRemoves(c.before, c.after); got != c.want {
			t.Errorf("%s: OnlyRemoves(%q, %q) = %v, want %v", c.name, c.before, c.after, got, c.want)
		}
	}
}
