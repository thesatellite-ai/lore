package renderhost

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/logic/toolprofile"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
)

// budgetRules makes n must rules with long bodies (summary on the even
// ones, activation always on the first).
func budgetRules(n int) []pinnedRule {
	out := make([]pinnedRule, n)
	for i := range out {
		out[i] = pinnedRule{ID: fmt.Sprintf("rul_%032d", i+1), Severity: "must", TrustScore: 0.9,
			Body:    fmt.Sprintf("rule %d: ", i) + strings.Repeat("always check the payment ledger before refunds ", 8),
			Updated: time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC)}
		if i%2 == 0 {
			out[i].Summary = fmt.Sprintf("rule %d short form", i)
		}
	}
	if n > 0 {
		out[0].Activation = schema.RuleActivationAlways
	}
	return out
}

// TestBuildBudgetedFileMatrix (CONTEXT_BUDGET 6.3-6.6, CQ3, OV18/OV25):
// across budgets from tiny to unlimited and 0..12 must rules, every must
// rule is in the file (full or one line, never dropped); a critical hotfix
// is always in full and a high one always one line; MustFull+MustLine is
// the rule count; a big budget shows every rule in full; the budget flags
// say whether the file went over; the same input renders byte-identical
// output twice.
func TestBuildBudgetedFileMatrix(t *testing.T) {
	crit := pinnedHotfix{ID: "hfx_" + strings.Repeat("1", 32), Severity: "critical", Title: "Prod DB read-only", Body: strings.Repeat("do not write to prod ", 10)}
	high := pinnedHotfix{ID: "hfx_" + strings.Repeat("2", 32), Severity: "high", Title: "Cache stale", Summary: "flush cache after deploy", Body: strings.Repeat("flush ", 40)}
	for _, n := range []int{0, 1, 5, 12} {
		for _, budget := range []int{500, 2000, 6000, 1 << 20} {
			t.Run(fmt.Sprintf("rules=%d/budget=%d", n, budget), func(t *testing.T) {
				in := renderInput{
					Settings: contextSettings{Budget: budget, Profile: toolprofile.NameCodex, EntryMax: fallbackEntryMax, WarnPct: fallbackWarnPct},
					Rules:    budgetRules(n), Hotfixes: []pinnedHotfix{crit, high},
					Topics: []topicLine{{Name: "payments", Counts: map[string]int{"rules": n}}},
				}
				body, rep := buildBudgetedFile("c1", in)
				body2, _ := buildBudgetedFile("c1", in)
				if body != body2 {
					t.Fatal("render is not deterministic")
				}
				for _, r := range in.Rules {
					if !strings.Contains(body, r.ID) {
						t.Fatalf("must rule %s dropped from the file", r.ID)
					}
				}
				if rep.MustFull+rep.MustLine != n || len(rep.Lines) != rep.MustLine {
					t.Fatalf("full %d + line %d != %d (lines %d)", rep.MustFull, rep.MustLine, n, len(rep.Lines))
				}
				if !strings.Contains(body, hotfixFull(crit)) {
					t.Fatal("a critical hotfix must be in full")
				}
				if strings.Contains(body, hotfixFull(high)) {
					t.Fatal("a high hotfix must never be in full")
				}
				// G-6: a high hotfix is one line, or, when the budget is too
				// tight, left out and named once in the footer.
				if rep.HighLine == 1 && !strings.Contains(body, hotfixBrief(high, 0)) && !strings.Contains(body, "- `"+high.ID+"` ") {
					t.Fatal("a high hotfix must be one line")
				}
				if rep.HighLine == 0 && !strings.Contains(body, "1 high hotfix is left out to fit the budget: `lore render --report` names them") {
					t.Fatal("a left-out high hotfix is not named in the footer")
				}
				if budget == 1<<20 && rep.MustLine != 0 {
					t.Fatalf("an unlimited budget shortened %d rules", rep.MustLine)
				}
				if rep.After != len(body) || rep.Over != (len(body) > budget) {
					t.Fatalf("report after=%d over=%v for %d bytes, budget %d", rep.After, rep.Over, len(body), budget)
				}
				if !strings.HasPrefix(body, "<!-- lore render stamp c1 ") {
					t.Fatal("canary not on the first line")
				}
				if strings.Contains(body, "No pinned knowledge yet") {
					t.Fatal("the empty-state line shows while hotfixes are pinned")
				}
			})
		}
	}
}

// TestBuildBudgetedFileLinesWhenTight: with a budget that cannot hold the
// rules in full some become lines, the "Not in this file" footer counts
// them, and an always-on rule is the last to lose its full text.
func TestBuildBudgetedFileLinesWhenTight(t *testing.T) {
	rules := budgetRules(10)
	in := renderInput{Settings: contextSettings{Budget: 3000, Profile: toolprofile.NameCodex, EntryMax: fallbackEntryMax, WarnPct: fallbackWarnPct}, Rules: rules}
	body, rep := buildBudgetedFile("c", in)
	if rep.MustLine == 0 {
		t.Fatalf("expected line forms at budget 3000 (after %d)", rep.After)
	}
	if !strings.Contains(body, fmt.Sprintf("- %d pinned entries are shown here only as one line", rep.MustLine)) {
		t.Fatal("footer does not count the line forms")
	}
	if rep.MustFull > 0 && !strings.Contains(body, ruleFull(rules[0])) {
		t.Fatal("the always-on rule lost its full text while others kept theirs")
	}
}

// TestProfileBudget (CQ1, CQ6): context.budget.<profile> beats a
// built-in's own budget, which beats context.budget.default; without a
// policy the built-in's effective budget applies. devco:D-1167 (bug hunt
// H-428): a profile of the user's own config.yaml never sizes the committed
// render with its `budget:` there (another clone's machine states another
// number): it takes context.budget.default, else the default budget.
func TestProfileBudget(t *testing.T) {
	codex := toolprofile.Profile{Name: toolprofile.NameCodex}
	reg, err := toolprofile.New([]toolprofile.Profile{{Name: "windsurf", PointerFile: ".windsurfrules", Import: toolprofile.ImportRead, Budget: 7777}})
	if err != nil {
		t.Fatal(err)
	}
	own, _ := reg.Lookup("windsurf")
	if !own.Own() {
		t.Fatal("a config.yaml profile is not marked as the user's own")
	}
	set := func(t *testing.T, kv map[policy.Key]int64) policy.Set {
		t.Helper()
		var es []policy.Entry
		for k, v := range kv {
			es = append(es, policy.Entry{Level: policy.LevelRepo, Key: k, Value: value.Int(v)})
		}
		s, err := policy.Resolve(es)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := profileBudget(policy.Set{}, false, codex); got != codex.EffectiveBudget() {
		t.Fatalf("no policy: %d", got)
	}
	if got := profileBudget(policy.Set{}, false, own); got != toolprofile.DefaultBudget {
		t.Fatalf("no policy, own profile: %d, want the default budget %d (never the 7777 of this machine's config.yaml)", got, toolprofile.DefaultBudget)
	}
	s := set(t, map[policy.Key]int64{"context.budget.codex": 4000, policy.KeyContextBudgetDefault: 9000})
	if got := profileBudget(s, true, codex); got != 4000 {
		t.Fatalf("profile key: %d", got)
	}
	if got := profileBudget(s, true, own); got != 9000 {
		t.Fatalf("own profile: %d, want context.budget.default 9000 (never the 7777 of this machine's config.yaml)", got)
	}
	gem, _ := reg.Lookup(toolprofile.NameGeminiCLI)
	if got := profileBudget(s, true, gem); got != gem.Budget {
		t.Fatalf("a built-in's own budget: %d, want %d", got, gem.Budget)
	}
	if got := profileBudget(s, true, toolprofile.Profile{Name: "mine"}); got != 9000 {
		t.Fatalf("default key: %d", got)
	}
}

// TestBuildBudgetedFileEmpty: nothing pinned prints the empty-state line.
func TestBuildBudgetedFileEmpty(t *testing.T) {
	body, rep := buildBudgetedFile("c", renderInput{Settings: contextSettings{Budget: 4000, Profile: toolprofile.NameCodex, EntryMax: fallbackEntryMax, WarnPct: fallbackWarnPct}})
	if !strings.Contains(body, "No pinned knowledge yet") || rep.MustFull+rep.MustLine != 0 || rep.Over {
		t.Fatalf("empty render: %+v", rep)
	}
}

// TestEmptyStateNamesOnlyWhatPins (devco L-18): the empty-state line names
// the writes that put something in LORE.md (a must rule, a critical or
// high hotfix) and never memory add, whose rows stay search-only.
func TestEmptyStateNamesOnlyWhatPins(t *testing.T) {
	t.Parallel()
	body, _ := buildBudgetedFile("c", renderInput{Settings: contextSettings{Budget: 4000, Profile: toolprofile.NameCodex, EntryMax: fallbackEntryMax, WarnPct: fallbackWarnPct}})
	_, line, ok := strings.Cut(body, "_No pinned knowledge yet.")
	if !ok {
		t.Fatalf("no empty-state line: %q", body)
	}
	for _, w := range []string{"lore rule add --body", "lore hotfix add --title", "memories stay search-only"} {
		if !strings.Contains(line, w) {
			t.Errorf("empty-state line lacks %q: %q", w, line)
		}
	}
	if strings.Contains(line, "memory add") {
		t.Errorf("empty-state line tells people a memory pins: %q", line)
	}
}

// squeezeInput is devco:S-3's shape: many must rules without a summary and
// 20 high hotfixes under a 16000-byte budget.
func squeezeInput(rules, highs, budget int) renderInput {
	in := renderInput{Settings: contextSettings{Budget: budget, Profile: toolprofile.NameCursor, EntryMax: fallbackEntryMax, WarnPct: fallbackWarnPct}}
	for i := range rules {
		in.Rules = append(in.Rules, pinnedRule{ID: fmt.Sprintf("rul_%032d", i+1), Severity: "must",
			Body:    fmt.Sprintf("Rule %d of the service: ", i) + strings.Repeat("keep the handler small and log the request id ", 3),
			Updated: time.Date(2026, 1, 1, 0, i, 0, 0, time.UTC)})
	}
	for i := range highs {
		in.Hotfixes = append(in.Hotfixes, pinnedHotfix{ID: fmt.Sprintf("hfx_%032d", i+1), Severity: "high",
			Title: fmt.Sprintf("Recurring trap %d", i), Body: strings.Repeat("restart the worker after the cache flush ", 4)})
	}
	return in
}

// TestHighHotfixesOutrankMustLines (devco:S-3): with 101 must rules and 20
// high hotfixes under a 16000-byte budget, render shortened nothing and
// dropped every high hotfix at once (G-6), while 8 rules kept their full
// text and 93 stayed lines; --report said "high hotfixes 0" and named no
// hotfix. Now lines are shortened before any high hotfix goes, and when
// some must go, the fewest go and the report names each by id.
func TestHighHotfixesOutrankMustLines(t *testing.T) {
	body, rep := buildBudgetedFile("c", squeezeInput(101, 20, 16000))
	if rep.Over {
		t.Fatalf("over the budget: %d bytes", rep.After)
	}
	if rep.HighLine != 20 || len(rep.HighOut) != 0 {
		t.Fatalf("high hotfixes dropped while must lines could be shortened: %d kept, left out %v (%d full + %d line rules)", rep.HighLine, rep.HighOut, rep.MustFull, rep.MustLine)
	}
	for i := range 101 {
		if id := fmt.Sprintf("rul_%032d", i+1); !strings.Contains(body, id) {
			t.Fatalf("must rule %s dropped", id)
		}
	}

	// So tight that some must go: the first ones stay, the rest are named.
	body, rep = buildBudgetedFile("c", squeezeInput(101, 20, 12500))
	if len(rep.HighOut) == 0 || len(rep.HighOut) == 20 || rep.HighLine+len(rep.HighOut) != 20 {
		t.Fatalf("a squeeze must keep some high hotfixes and name the rest: %d kept, left out %v (after %d)", rep.HighLine, rep.HighOut, rep.After)
	}
	if !strings.Contains(body, "hfx_00000000000000000000000000000001") {
		t.Error("the first high hotfix in rank order is not the one kept")
	}
	text := rep.reportText()
	if !strings.Contains(text, fmt.Sprintf("high hotfixes       %4d  line (%d left out)", rep.HighLine, len(rep.HighOut))) {
		t.Errorf("--report does not count the left-out hotfixes:\n%s", text)
	}
	for _, id := range rep.HighOut {
		if !strings.Contains(text, id+"  high hotfix left out") {
			t.Errorf("--report does not name left-out hotfix %s", id)
		}
	}
	if !strings.Contains(body, fmt.Sprintf("%d high hotfixes are left out to fit the budget: `lore render --report` names them", len(rep.HighOut))) {
		t.Error("the footer does not say where the left-out hotfixes are named")
	}
}
