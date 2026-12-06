package leakcheck

import (
	"strings"
	"testing"
	"time"
)

// #261 (devco:D-1075): a file that names a row of an internal or personal
// store on purpose (a provenance line citing the prompt row it was built
// from) had no allow: the finding carried no hash, so `lore leaks allow`
// could not name it and --from-refusal never kept it. Now the row id
// finding carries RowNameHash, an allow of that row, hash and file clears
// it there only, and a person's roster id still never gets one.
func TestRowNameFindingIsAllowable(t *testing.T) {
	const (
		prompt = "prm_0000000000000000000000000000b001"
		other  = "prm_0000000000000000000000000000b002"
		person = "act_0000000000000000000000000000b003"
	)
	idx := NewIndex([]IndexRow{
		{ID: prompt, Table: "prompts", Label: "store me", Texts: []string{"weekly review"}},
		{ID: other, Table: "prompts", Label: "store me", Texts: []string{"monthly review"}},
		{ID: person, Table: "actors", Label: "store me"},
	}, nil)
	check := func(path, content string, allows ...TextAllow) (blocking, allowed []Finding) {
		for _, f := range Check([]Item{{Where: "commit " + path, Path: path, Content: []byte(content)}}, idx, Options{TextAllows: allows}) {
			if f.Warn {
				allowed = append(allowed, f)
			} else {
				blocking = append(blocking, f)
			}
		}
		return blocking, allowed
	}
	doc := "---\nsource_row: " + prompt + "\n---\n"

	b, _ := check("docs/weekly.md", doc)
	if len(b) != 1 || b[0].Rule != RuleID || b[0].RowID != prompt || b[0].Line != 2 {
		t.Fatalf("the row id must block once on line 2, got %+v", b)
	}
	if b[0].Hash == 0 || b[0].Hash != RowNameHash(prompt) || b[0].Hash != PassageHashText(prompt) {
		t.Fatalf("the finding carries no hash an allow (--match-hash or --phrase <id>) can name: %d", b[0].Hash)
	}
	if !Allowable(b[0]) {
		t.Fatalf("a row id named in a file is not allowable: %+v", b[0])
	}
	r := NewRefusal("commit", b, true, time.Unix(0, 0))
	if len(r.Passages) != 1 || r.Passages[0].Note != prompt || r.Passages[0].File != "docs/weekly.md" || r.Passages[0].Rule != RuleID {
		t.Fatalf("the refusal does not keep the row id finding for --from-refusal: %+v", r)
	}

	allow := TextAllow{ID: "sal_1", RowID: prompt, Hash: RowNameHash(prompt), Path: "docs/weekly.md", Reason: "provenance", By: "Ann"}
	b, a := check("docs/weekly.md", doc, allow)
	if len(b) != 0 || len(a) != 1 || !strings.Contains(a[0].Describe(false), "names a row of store me, allowed by sal_1 (provenance; by Ann)") {
		t.Fatalf("the allowed row id still blocks or is not named: blocking %+v allowed %+v", b, a)
	}
	if b, _ = check("docs/other.md", doc, allow); len(b) != 1 {
		t.Fatalf("an allow narrowed to docs/weekly.md let the id through in docs/other.md: %+v", b)
	}
	if b, _ = check("docs/weekly.md", doc+"see "+other+"\n", allow); len(b) != 1 || b[0].RowID != other {
		t.Fatalf("an allow of one row id hid another row id in the same file: %+v", b)
	}

	// a person on the roster is never allowed out by a row allow
	b, _ = check("docs/weekly.md", "owner: "+person+"\n", TextAllow{ID: "sal_2", RowID: person, Hash: RowNameHash(person), Reason: "x"})
	if len(b) != 1 || b[0].Hash != 0 || Allowable(b[0]) {
		t.Fatalf("a roster id became allowable: %+v", b)
	}
}

func TestIsRowID(t *testing.T) {
	for s, want := range map[string]bool{
		"prm_0000000000000000000000000000b001":     true,
		"prm_0000000000000000000000000000b001 ":    false,
		"prm_b001":                                 false,
		"see prm_0000000000000000000000000000b001": false,
		"weekly review":                            false,
	} {
		if got := IsRowID(s); got != want {
			t.Errorf("IsRowID(%q) = %v, want %v", s, got, want)
		}
	}
}
