package ask

import (
	"context"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/logic/factstale"
)

// elsewhereFacts is an env asked outside any code repo (FactChecker nil)
// that knows clones per store folder (bug hunt H-327).
type elsewhereFacts struct {
	countingFacts
	byPlace map[string]factstale.Elsewhere
	asked   map[string]int
}

func (e elsewhereFacts) FactChecker(context.Context) *factstale.Checker { return nil }

func (e elsewhereFacts) FactCheckerFor(_ context.Context, place, repo string) factstale.Elsewhere {
	e.asked[place+"|"+repo]++
	if repo != "" {
		return factstale.Elsewhere{Checker: e.countingFacts.FactChecker(context.Background()), Clone: repo}
	}
	return e.byPlace[place]
}

func (e elsewhereFacts) EvidenceRepo(_ context.Context, path string) (string, error) {
	return path, nil
}

// TestMarkStaleOutsideTheRepoUsesTheOneKnownClone (bug hunt H-327,
// devco:D-1064): asked outside the code repo, a row of a store folder
// whose linked repo has one clone here is checked in it and the mark names
// the clone; with several clones the row is unchecked and the clones and
// --evidence-repo are named; with none nothing is said. Each folder is
// looked up once, and a row naming no evidence looks nothing up.
func TestMarkStaleOutsideTheRepoUsesTheOneKnownClone(t *testing.T) {
	calls := 0
	cf := countingFacts{calls: &calls}
	env := elsewhereFacts{countingFacts: cf, asked: map[string]int{}, byPlace: map[string]factstale.Elsewhere{
		"acme/billing": {Checker: cf.FactChecker(context.Background()), Clone: "/home/alice/code/billing", Remote: "example.com/acme/billing"},
		"acme/shop":    {Clones: []string{"/home/alice/code/shop", "/home/alice/code/shop-review"}, Remote: "example.com/acme/shop"},
	}}
	rows := []textRow{
		{Table: "memories", ID: "mem_one", Place: "acme/billing"},
		{Table: "memories", ID: "mem_one2", Place: "acme/billing"},
		{Table: "memories", ID: "mem_two", Place: "acme/shop"},
		{Table: "memories", ID: "mem_none", Place: "acme/ops"},
	}
	facts := map[string]factItems{}
	for _, r := range rows {
		facts[r.ID] = factItems{evidence: []string{"svc/" + r.ID + ".go:1"}, verified: "2026-11-02"}
	}
	markStale(context.Background(), env, rows, facts, "")
	for _, r := range rows[:2] {
		if !strings.HasPrefix(r.Stale, "stale: evidence changed since 2026-11-02") || !strings.HasSuffix(r.Stale, ", checked in /home/alice/code/billing") || r.Reverify == "" {
			t.Fatalf("%s: one known clone must be checked and named, got stale %q reverify %q", r.ID, r.Stale, r.Reverify)
		}
	}
	if calls != 1 {
		t.Fatalf("git ran %d times for the folder's rows, want 1", calls)
	}
	two := rows[2]
	if two.Stale != "" || !strings.HasPrefix(two.Unchecked, factstale.SeveralLead+": several clones of example.com/acme/shop") ||
		!strings.Contains(two.Unchecked, "/home/alice/code/shop, /home/alice/code/shop-review") || !strings.Contains(two.Unchecked, "--evidence-repo <one of these paths>") {
		t.Fatalf("several clones must leave the row unchecked and name them: %+v", two)
	}
	if rows[3].Stale != "" || rows[3].Unchecked != "" {
		t.Fatalf("no known clone must say nothing: %+v", rows[3])
	}
	if env.asked["acme/billing|"] != 1 {
		t.Fatalf("folder looked up %d times, want once: %v", env.asked["acme/billing|"], env.asked)
	}
	out := Out{Rows: []Row{{ID: "mem_two", Unchecked: two.Unchecked}}, Cited: []string{"mem_two"}}
	if txt := out.uncheckedText(); !strings.HasPrefix(txt, "\nmem_two: "+factstale.SeveralLead) {
		t.Fatalf("the text names the row, then why: %q", txt)
	}

	// --evidence-repo: every row checked in the named clone, one lookup
	env.asked = map[string]int{}
	rows2 := []textRow{{ID: "mem_two", Place: "acme/shop"}, {ID: "mem_none", Place: "acme/ops"}}
	markStale(context.Background(), env, rows2, facts, "/home/alice/code/shop")
	for _, r := range rows2 {
		if !strings.HasSuffix(r.Stale, ", checked in /home/alice/code/shop") {
			t.Fatalf("--evidence-repo: %s not checked in the named clone: %+v", r.ID, r)
		}
	}
	if len(env.asked) != 1 {
		t.Fatalf("--evidence-repo looked up %v, want one lookup", env.asked)
	}

	// no row names evidence: no lookup at all
	env.asked = map[string]int{}
	markStale(context.Background(), env, []textRow{{ID: "mem_plain", Place: "acme/billing"}}, map[string]factItems{"mem_other": {}}, "")
	if len(env.asked) != 0 {
		t.Fatalf("a row with no evidence looked clones up: %v", env.asked)
	}
}

// otherRepoFacts is an env asked in a git repo that holds none of the
// rows' files (another repo of the org), knowing one clone of the repo the
// rows' folder is linked to.
type otherRepoFacts struct{ elsewhereFacts }

func (e otherRepoFacts) FactChecker(context.Context) *factstale.Checker {
	return factstale.NewChecker(func(context.Context, ...string) ([]byte, error) { return nil, nil }).
		WithFiles(func(string) bool { return false })
}

// TestMarkStaleInAnotherRepoUsesTheLinkedClone (bug hunt H-327): asked in
// another code repo, which holds none of a row's files, the row is checked
// in the one known clone of the repo its store folder is linked to (it
// read as fresh, said nothing), with one git log for all such rows.
func TestMarkStaleInAnotherRepoUsesTheLinkedClone(t *testing.T) {
	calls := 0
	cf := countingFacts{calls: &calls}
	env := otherRepoFacts{elsewhereFacts{countingFacts: cf, asked: map[string]int{}, byPlace: map[string]factstale.Elsewhere{
		"acme/billing": {Checker: cf.FactChecker(context.Background()), Clone: "/home/alice/code/billing", Remote: "example.com/acme/billing"},
	}}}
	var rows []textRow
	facts := map[string]factItems{}
	for _, id := range []string{"mem_a", "mem_b", "mem_c"} {
		rows = append(rows, textRow{Table: "memories", ID: id, Place: "acme/billing"})
		facts[id] = factItems{evidence: []string{"svc/" + id + ".go:1"}, verified: "2026-11-02"}
	}
	markStale(context.Background(), env, rows, facts, "")
	for _, r := range rows {
		if !strings.HasSuffix(r.Stale, ", checked in /home/alice/code/billing") {
			t.Fatalf("%s not checked in the linked clone: %+v", r.ID, r)
		}
	}
	if calls != 1 {
		t.Fatalf("the linked clone ran git %d times for %d rows, want 1", calls, len(rows))
	}
}
