package leakcheck

import (
	"strings"
	"testing"
	"time"
)

// TestRosterIDsAndEmailsBlockOutsideRowFiles (F-4): the org roster's actor
// ids and email addresses are internal details. A commit message or source
// file in a client repo naming them is refused like a rule or task id; a
// client row file may still carry the actor projection, and a git identity
// trailer (Signed-off-by:) names the commit's people by design.
func TestRosterIDsAndEmailsBlockOutsideRowFiles(t *testing.T) {
	idx := NewIndex([]IndexRow{
		{ID: actID, Table: "actors", Label: "store northwind/org", Emails: []string{"Alice@Northwind.example"}},
	}, nil)
	cases := []struct {
		name string
		item Item
		want bool // blocked
	}{
		{"actor id in a commit message", Item{Where: "commit message", Content: []byte("chore: ask " + actID)}, true},
		{"actor id in a source file", Item{Where: "src/a.ts", Path: "src/a.ts", Content: []byte("// owner " + actID)}, true},
		{"roster email in a commit message", Item{Where: "commit message", Content: []byte("chore: reviewed with Alice <alice@northwind.example>")}, true},
		{"roster email in a source file", Item{Where: "README.md", Path: "README.md", Content: []byte("contact ALICE@northwind.example")}, true},
		{"identity trailer", Item{Where: "commit message", Content: []byte("fix: x\n\nSigned-off-by: Alice <alice@northwind.example>\nCo-authored-by: Alice <alice@northwind.example>\n")}, false},
		{"another email", Item{Where: "commit message", Content: []byte("chore: ask bob@elsewhere.example")}, false},
		{"actor projection row file", Item{Where: "a", Path: ".lore/data/actors/" + actID + ".json", Content: []byte(`{"_table":"actors","id":"` + actID + `","display_name":"Alice","kind":"human"}`)}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fs := Check([]Item{c.item}, idx, Options{ClientRepo: true})
			if got := len(fs) > 0; got != c.want {
				t.Fatalf("blocked = %v (%+v), want %v", got, fs, c.want)
			}
			for _, f := range fs {
				if f.Label != "store northwind/org" {
					t.Fatalf("finding %+v, want it labelled by the roster's store", f)
				}
			}
		})
	}
}

// TestRosterIDInALiveRowIsTheProjection: a live-ref row file
// (<folder>/<table>/<id>.json, Item.LiveRow) names its author's actor id
// like any client row; the roster-id rule for text outside row files does
// not block it (a task added in a linked client repo was refused with
// "names a person on the roster"). The same text in a commit message
// still blocks.
func TestRosterIDInALiveRowIsTheProjection(t *testing.T) {
	idx := NewIndex([]IndexRow{{ID: actID, Table: "actors", Label: "store northwind/org"}}, nil)
	row := []byte(`{"_table":"tasks","id":"tsk_00000000000000000000000000000001","title":"fix totals","created_by":"` + actID + `"}`)
	if fs := Check([]Item{{Where: "live write _root/tasks/tsk_00000000000000000000000000000001.json", Path: "_root/tasks/tsk_00000000000000000000000000000001.json", Content: row, LiveRow: true}}, idx, Options{ClientRepo: true}); len(fs) != 0 {
		t.Fatalf("a live row naming its author was blocked: %+v", fs)
	}
	if fs := Check([]Item{{Where: "commit message", Content: row}}, idx, Options{ClientRepo: true}); len(fs) == 0 {
		t.Fatal("the same actor id in a commit message was not blocked")
	}
}

// TestRosterIDBesideItsProjectionIsNoLeak: a commit message naming a
// roster actor id is not refused when the same check carries that actor's
// row file (the projection the client repo receives with it): lore's own
// land commit lists the ids of the rows it lands, and its push was
// refused. Without the row file the id still blocks.
func TestRosterIDBesideItsProjectionIsNoLeak(t *testing.T) {
	idx := NewIndex([]IndexRow{{ID: actID, Table: "actors", Label: "store northwind/org"}}, nil)
	msg := Item{Where: "message of commit 1234567", Content: []byte("lore: land 2 rows (_root)\n\n" + actID + "\ntsk_00000000000000000000000000000001\n")}
	actor := Item{Where: ".lore/data/actors/" + actID + ".json", Path: ".lore/data/actors/" + actID + ".json", Content: []byte(`{"_table":"actors","id":"` + actID + `","display_name":"Alice","kind":"human"}`)}
	if fs := Check([]Item{msg, actor}, idx, Options{ClientRepo: true}); len(fs) != 0 {
		t.Fatalf("a land commit beside its actor copy was blocked: %+v", fs)
	}
	if fs := Check([]Item{msg}, idx, Options{ClientRepo: true}); len(fs) == 0 {
		t.Fatal("the actor id in a commit message without its projection was not blocked")
	}
}

// TestRosterEmailCarriesItsAllow (devco:D-1121, hunt H-383): a roster
// address in a file is refused naming the person's actor, the address's
// EmailHash (what `lore leaks allow --match-hash` takes) and the address
// itself as the finding's Literal (never in the detail); an allow of that
// actor and hash in that file lets it through as a warning naming the
// allow, while the same address in another file still blocks.
// Break-verified: with emailHits back to no RowID/Hash the allow cannot
// match and the first check fails.
func TestRosterEmailCarriesItsAllow(t *testing.T) {
	idx := NewIndex([]IndexRow{
		{ID: actID, Table: "actors", Label: "store northwind/org", Emails: []string{"Alice@Northwind.example"}},
	}, nil)
	item := func(path string) Item {
		return Item{Where: "commit " + path, Path: path, Content: []byte("name: deploy\nowner: Alice@Northwind.example  # v2\n")}
	}
	fs := Blocking(Check([]Item{item("deploy.yaml")}, idx, Options{ClientRepo: true}))
	if len(fs) != 1 {
		t.Fatalf("findings %+v, want the one address", fs)
	}
	f := fs[0]
	if f.RowID != actID || f.Hash != EmailHash("alice@northwind.example") || f.Literal != "alice@northwind.example" || f.Line != 2 || !Allowable(f) {
		t.Fatalf("finding %+v, want actor %s, the address's hash and literal on line 2, allowable", f, actID)
	}
	if strings.Contains(strings.ToLower(f.Detail), "alice") {
		t.Fatalf("detail %q names the address", f.Detail)
	}
	allows := []TextAllow{{ID: "sal_x", RowID: actID, Hash: EmailHash("ALICE@northwind.example "), Path: "deploy.yaml", Reason: "owner line"}}
	got := Check([]Item{item("deploy.yaml")}, idx, Options{ClientRepo: true, TextAllows: allows})
	if len(Blocking(got)) != 0 || len(got) != 1 || got[0].Allowed.ID != "sal_x" || !strings.Contains(got[0].Detail, "allowed by sal_x") {
		t.Fatalf("with the allow: %+v, want one warning naming sal_x", got)
	}
	if b := Blocking(Check([]Item{item("other.yaml")}, idx, Options{ClientRepo: true, TextAllows: allows})); len(b) != 1 {
		t.Fatalf("an allow for deploy.yaml let the address into other.yaml: %+v", b)
	}
	if !AllowCoversLiteral(allows, actID, f.Hash, "deploy.yaml") || AllowCoversLiteral(allows, actID, f.Hash, "other.yaml") || AllowCoversLiteral(allows, actID, 0, "deploy.yaml") {
		t.Fatal("AllowCoversLiteral does not follow the allow's row, hash and file")
	}
}

// TestLiteralIn (devco:D-1121): an address is found as a whole address,
// case folded; a longer address holding it, and a row id inside a longer
// token, are not it.
func TestLiteralIn(t *testing.T) {
	for _, c := range []struct {
		content, lit string
		want         bool
	}{
		{"owner: Alice@Northwind.example  # v1", "alice@northwind.example", true},
		{"owner: <alice@northwind.example>.", "alice@northwind.example", true},
		{"owner: malice@northwind.example", "alice@northwind.example", false},
		{"owner: alice@northwind.example.org", "alice@northwind.example", false},
		{"see " + actID + " here", actID, true},
		{"see " + actID + "0 here", actID, false},
		{"nothing", "", false},
	} {
		if got := LiteralIn(c.content, c.lit); got != c.want {
			t.Errorf("LiteralIn(%q, %q) = %v, want %v", c.content, c.lit, got, c.want)
		}
	}
	if !IsEmail("alice@northwind.example") || IsEmail("alice at northwind") || IsEmail(" alice@northwind.example") {
		t.Fatal("IsEmail does not take exactly one whole address")
	}
}

// TestRefusalMarksAnAddress (devco:D-1121): the kept refusal lists a
// roster address with its actor and hash, marked as an address, so `lore
// leaks allow --from-refusal` names it as one; a row id named in a file is
// not marked.
func TestRefusalMarksAnAddress(t *testing.T) {
	email := Finding{Rule: RuleID, Where: "commit deploy.yaml", Path: "deploy.yaml", Line: 1, RowID: actID, Hash: EmailHash("alice@northwind.example"), Detail: DetailRosterEmail + "store northwind/org"}
	row := Finding{Rule: RuleID, Where: "commit notes.md", Path: "notes.md", Line: 1, RowID: "mem_00000000000000000000000000000001", Hash: 7, Detail: "names a row of store me"}
	r := NewRefusal("commit", []Finding{email, row}, true, time.Time{})
	if len(r.Passages) != 2 || !r.Passages[0].Address || r.Passages[0].Note != actID || r.Passages[0].File != "deploy.yaml" || r.Passages[1].Address {
		t.Fatalf("passages %+v, want the address marked and the row id not", r.Passages)
	}
}
