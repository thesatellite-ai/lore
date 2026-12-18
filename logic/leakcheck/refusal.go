package leakcheck

// refusal.go — the last leak refusal of a repo, kept so `lore leaks allow
// --from-refusal` approves every passage it listed in one command (#226:
// a rewrite of 150 kept rows needed three rounds of 124 one-by-one
// `lore leaks allow --match-hash` lines). The host keeps it in the repo's
// git folder (never tracked, never shared); it holds ids and hashes only,
// never the passage text.

import (
	"strconv"
	"strings"
	"time"
)

// Refusal is one leak refusal: the action it refused and every passage it
// listed that `lore leaks allow` can approve.
type Refusal struct {
	// Where is the refused action ("commit", "push", "repo write", …).
	Where string `json:"where"`
	// At is when it was refused.
	At time.Time `json:"at"`
	// Passages are the allowable findings, in the refusal's order.
	Passages []RefusedPassage `json:"passages"`
}

// RefusedPassage is one allowable finding of a refusal: what one `lore
// leaks allow --note <Note> --match-hash <Hash> [--file <File>]` names.
type RefusedPassage struct {
	// Note is the internal row the passage matched.
	Note string `json:"note"`
	// Hash is the finding's PassageHash (text rule) or value hash
	// (exact-token, key-pair rules).
	Hash uint32 `json:"hash"`
	// File narrows the allow to one repo file (a commit or push); "" for
	// a live write, whose row file is not a repo file.
	File string `json:"file,omitempty"`
	// At is where the refusal found it (shown before approving).
	At string `json:"at"`
	// Rule is the finding's rule; Words the run length of a text finding.
	Rule  Rule `json:"rule"`
	Words int  `json:"words,omitempty"`
	// Address marks the email rule's finding (devco:D-1121): Note is the
	// person's actor and Hash their address's EmailHash, so the approval
	// names it as an address, not as a row id.
	Address bool `json:"address,omitempty"`
}

// Allowable reports whether `lore leaks allow` can approve f: a text,
// exact-token or key-pair finding naming its row and hash, a row id
// named in a file (id rule with RowNameHash, #261), or a roster address
// in a file (EmailHash, devco:D-1121); a person's roster id and a row file
// carry no hash, so they never are.
func Allowable(f Finding) bool {
	return f.RowID != "" && f.Hash != 0 && (f.Rule == RuleText || f.Rule == RuleExactToken || f.Rule == RuleKeyPair || f.Rule == RuleID)
}

// NewRefusal is the Refusal of the blocking findings fs of the action
// where; withFile says whether the action's allow names the file (a commit
// or push). Each (note, hash, file) is listed once.
func NewRefusal(where string, fs []Finding, withFile bool, at time.Time) Refusal {
	out := Refusal{Where: where, At: at}
	seen := map[string]bool{}
	for _, f := range fs {
		if !Allowable(f) || f.Warn {
			continue
		}
		p := RefusedPassage{Note: f.RowID, Hash: f.Hash, Rule: f.Rule, Words: f.Words, At: f.Where, Address: f.Rule == RuleID && strings.HasPrefix(f.Detail, DetailRosterEmail)}
		if f.Line > 0 {
			p.At += ":" + strconv.Itoa(f.Line)
		}
		if withFile {
			p.File = f.Path
		}
		k := p.Note + "\x00" + strconv.FormatUint(uint64(p.Hash), 10) + "\x00" + p.File
		if !seen[k] {
			seen[k] = true
			out.Passages = append(out.Passages, p)
		}
	}
	return out
}
