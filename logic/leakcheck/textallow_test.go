package leakcheck

import (
	"strings"
	"testing"
)

// #129 (devco:D-906): a text allow lets exactly one passage of one note
// through, in one file when it names one; any other run of the same note,
// another note, another file or a changed passage still blocks.
func TestTextAllowCoversOnlyItsPassage(t *testing.T) {
	const (
		note    = "dec_0000000000000000000000000000a001"
		other   = "dec_0000000000000000000000000000a002"
		copyTxt = "Your order has been received and a support agent will contact you within two business days."
		secret  = "the client pays the reseller margin of twelve percent on every renewal quietly"
	)
	idx := NewIndex([]IndexRow{
		{ID: note, Table: "decisions", Label: "[acme]", Texts: []string{"Approved wording: \"" + copyTxt + "\" Also: " + secret + "."}},
		{ID: other, Table: "decisions", Label: "[acme]", Texts: []string{"Banner, again: " + copyTxt}},
	}, nil)
	allow := TextAllow{ID: "sal_1", RowID: note, Hash: PassageHashText(copyTxt), Path: "copy.txt", Reason: "approved public copy", By: "Ann"}
	check := func(path, content string, allows ...TextAllow) (blocking, allowed []Finding) {
		fs := Check([]Item{{Where: "commit " + path, Path: path, Content: []byte(content)}}, idx, Options{TextAllows: allows})
		for _, f := range fs {
			if f.Rule != RuleText {
				continue
			}
			if f.Warn {
				allowed = append(allowed, f)
			} else {
				blocking = append(blocking, f)
			}
		}
		return blocking, allowed
	}
	onlyNote := TextAllow{ID: "sal_2", RowID: other, Hash: PassageHashText(copyTxt), Reason: "approved public copy"}

	b, _ := check("copy.txt", copyTxt+"\n")
	if len(b) != 2 {
		t.Fatalf("without an allow the passage blocks for both notes, got %+v", b)
	}
	if b[0].Hash != PassageHashText(copyTxt) {
		t.Fatalf("the finding's hash is not the passage hash an allow names: %d", b[0].Hash)
	}
	b, a := check("copy.txt", copyTxt+"\n", allow, onlyNote)
	if len(b) != 0 || len(a) != 2 || !strings.Contains(a[0].Describe(false)+a[1].Describe(false), "allowed by sal_1 (approved public copy; by Ann)") {
		t.Fatalf("the allowed passage still blocks or is not named: blocking %+v allowed %+v", b, a)
	}
	if b, _ = check("other.txt", copyTxt+"\n", allow, onlyNote); len(b) != 1 || b[0].RowID != note {
		t.Fatalf("an allow narrowed to copy.txt let the passage through in other.txt: %+v", b)
	}
	if b, _ = check("copy.txt", copyTxt+"\n", allow); len(b) != 1 || b[0].RowID != other {
		t.Fatalf("an allow for one note hid another note holding the same words: %+v", b)
	}
	// a second run of the same note in the same file, shorter than the
	// allowed one, still blocks (the allowed run must not hide it)
	if b, _ = check("copy.txt", copyTxt+"\n\nInternal: "+secret+"\n", allow, onlyNote); len(b) != 1 || b[0].RowID != note || b[0].Line != 3 {
		t.Fatalf("an uncovered run of the allowed note was hidden: %+v", b)
	}
	// the shipped passage grows by words the note also has: another run,
	// another hash, so the allow stops applying
	if b, _ = check("copy.txt", "Approved wording: "+copyTxt+"\n", allow, onlyNote); len(b) != 1 || b[0].RowID != note {
		t.Fatalf("a changed passage was still allowed: %+v", b)
	}
}

// #226 (devco:D-1045): an allow covers the approved passage, not the one
// run it was made from. Rows kept in a client repo quote a note moved out;
// the allow made from the first refusal keeps covering the kept text after
// a re-render (list markers, bold, reflow), a word dropped inside it and a
// sentence added outside it, and two approved passages printed side by
// side (a LORE.md render). It never widens: the run growing into words of
// the note the passage does not hold blocks again, and every run of a note
// is its own finding, so one round of allows names them all.
func TestTextAllowCoversThePassageNotTheRun(t *testing.T) {
	const (
		note  = "tsk_0000000000000000000000000000b001"
		ruleA = "Always reconcile the payroll export against the nightly settlement batch before anyone signs off the monthly close."
		ruleB = "Never rotate the vendor portal password without telling the support rota first."
		priv  = "Ping the finance lead about the vendor delay and the overdue invoice from last quarter."
	)
	rows := []IndexRow{{ID: note, Table: "tasks", Label: "[acme]", Texts: []string{"From the call: " + ruleA + " " + ruleB + " " + priv}}}
	idx := NewIndex(rows, nil)
	check := func(content string, allows ...TextAllow) (blocking, allowed []Finding) {
		fs := Check([]Item{{Where: "repo write a.json", Path: ".lore/data/decisions/a.json", Content: []byte(content)}}, idx, Options{TextAllows: allows})
		for _, f := range fs {
			if f.Rule == RuleText && f.Warn {
				allowed = append(allowed, f)
			} else if f.Rule == RuleText {
				blocking = append(blocking, f)
			}
		}
		return blocking, allowed
	}
	b, _ := check(ruleA + " Owners check the diff report.")
	if len(b) != 1 {
		t.Fatalf("the kept row quoting the note must block once before an allow, got %+v", b)
	}
	allowA := ResolveTextAllows([]TextAllow{{ID: "sal_a", RowID: note, Hash: b[0].Hash, Reason: "kept text"}}, rows)
	for _, c := range []struct{ name, content string }{
		{"the same text", ruleA + " Owners check the diff report."},
		{"a sentence added outside", ruleA + " Owners check the diff report every Friday."},
		{"a re-render", "- **" + strings.ReplaceAll(ruleA, " the ", "\n  the ") + "** (must)\n"},
		{"a word dropped inside", strings.Replace(ruleA, "anyone ", "", 1) + " Owners check it."},
	} {
		if b, a := check(c.content, allowA...); len(b) != 0 || len(a) == 0 || a[0].Allowed.ID != "sal_a" {
			t.Errorf("%s: the approved passage blocks again: blocking %+v allowed %+v", c.name, b, a)
		}
	}
	// two passages, each approved, printed side by side as a render does
	b, _ = check(ruleB)
	allowAB := ResolveTextAllows([]TextAllow{allowA[0], {ID: "sal_b", RowID: note, Hash: b[0].Hash}}, rows)
	if b, _ = check("- "+ruleA+"\n- "+ruleB+"\n", allowAB...); len(b) != 0 {
		t.Errorf("two approved passages side by side block: %+v", b)
	}
	// never wider than approved: the run grows into the note's own words
	for _, c := range []struct{ name, content string }{
		{"words of the note before the passage", "From the call: " + ruleA},
		{"words of the note after the passage", ruleB + " " + priv},
	} {
		if b, _ := check(c.content, allowAB...); len(b) != 1 || b[0].RowID != note {
			t.Errorf("%s: an allow covered text it did not approve: %+v", c.name, b)
		}
	}
	if b, _ := check(priv, allowAB...); len(b) != 1 {
		t.Errorf("an unapproved passage of the same note passed: %+v", b)
	}
	// unresolved (the note no longer holds the passage): only the exact run
	if b, _ := check(strings.Replace(ruleA, "anyone ", "", 1), TextAllow{ID: "sal_a", RowID: note, Hash: allowA[0].Hash}); len(b) != 1 {
		t.Errorf("an allow whose passage the note no longer holds covered a different run: %+v", b)
	}
	// every run is a finding: two passages of one note in one item
	if b, _ := check(ruleA + "\n\nunrelated words here\n\n" + priv); len(b) != 2 || b[0].Hash == b[1].Hash {
		t.Errorf("two passages of one note must be two findings with their own hashes, got %+v", b)
	}
}
