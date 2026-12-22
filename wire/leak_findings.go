package wire

// leak_findings.go — a leak refusal's findings one by one (devco:D-1180).
// `lore check leaks --json` answered one error string and --explain named
// no hash, so nobody could script `lore leaks allow --match-hash` for a
// refusal of many findings.
//
//	leakBlockedIn ─▶ leakDetails     ─▶ error.details.leaks (--json)
//	              └▶ leakExplainLine ─▶ "match hash …, matched: …" (--explain)

import (
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/model/errs"
)

// leakAllowPrintable reports whether the refusal of where offers an allow
// line for f: nothing about to be moved is approved, only taken out.
func leakAllowPrintable(f leakcheck.Finding, where string) bool {
	return where != leakWhereMove && leakcheck.Allowable(f)
}

// leakPhrase is the words f matched, "" when it has none or when this is a
// CI run, whose log others may read. They stand in the checked file as they
// are, so on the person's own machine they tell nothing new.
func leakPhrase(f leakcheck.Finding) string {
	if inCIEnv() {
		return ""
	}
	return f.Passage
}

// leakExplainLine is what --explain adds under finding f: the hash an allow
// names it by, and the matched words.
func leakExplainLine(f leakcheck.Finding) string {
	var parts []string
	if leakcheck.Allowable(f) {
		parts = append(parts, "match hash "+strconv.FormatUint(uint64(f.Hash), 10))
	}
	if p := leakPhrase(f); p != "" {
		parts = append(parts, `matched: "`+p+`"`)
	}
	if len(parts) == 0 {
		return ""
	}
	return "\n      " + strings.Join(parts, ", ")
}

// leakDetails is fs as the --json error carries it.
func leakDetails(fs []leakcheck.Finding, where string, explain bool) *errs.Details {
	if len(fs) == 0 {
		return nil
	}
	out := make([]errs.LeakFinding, 0, len(fs))
	for _, f := range fs {
		l := errs.LeakFinding{Where: f.Where, File: f.Path, Line: f.Line, Rule: string(f.Rule), RowID: f.RowID,
			Store: strings.TrimPrefix(f.Label, leakStoreLabelPrefix), Words: f.Words, Detail: f.Describe(explain)}
		if f.Path == where {
			l.File = "" // a PR body or a row's text is no file
		}
		if leakAllowPrintable(f, where) {
			h := f.Hash
			l.MatchHash, l.Allow = &h, leakAllowCmd(f, where)
		}
		if explain {
			l.Phrase = leakPhrase(f)
		}
		out = append(out, l)
	}
	return &errs.Details{Leaks: slices.Clip(out)}
}
