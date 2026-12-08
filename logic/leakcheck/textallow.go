package leakcheck

// textallow.go — the allow for text-rule findings (#129): public text (an
// approved product wording, a release note, an error message) that an
// internal note quotes verbatim. Narrow by design, never a blanket bypass:
// an allow names one internal note and the hash of one exact passage
// (PassageHash of the matched run of words), optionally one repo file.
//
// #226: the allow covers the passage, not the exact run it was made from.
// ResolveTextAllows finds the passage in the note by its hash and keeps
// its MinRunWords-word windows; a later run of that note is covered when
// every one of its words lies in an approved window. So a re-render, a
// reflow, a word dropped or a sentence added outside the passage keep the
// allow, and words of the note the passage does not hold (the run grows
// into unapproved text) still block: an allow never widens past the words
// it approved. A note that no longer holds the passage leaves only the
// exact run (the old rule) covered.

import (
	"fmt"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/logic/scan"
)

// TextAllowRule is the rule_id a secret_allows row carries when it is a
// text allow: the row lives in the internal note's own store (never in the
// client repo), row_id names the note, match_hash the passage, path the
// file when narrowed to one. No secret rule has this id, so the secret
// scanner never matches it.
const TextAllowRule = "internal-note"

// TextAllow is one text allow as the check reads it.
type TextAllow struct {
	// ID is the allow row's id (sal_…), named when it covers a finding.
	ID string
	// RowID is the internal note whose text may appear.
	RowID string
	// Hash is the PassageHash of the allowed passage.
	Hash uint32
	// Path narrows the allow to one repo-relative slash path ("" = any).
	Path string
	// Reason and By are shown with every finding it covers (auditable).
	Reason string
	By     string
	// windows are the normalised MinRunWords-word windows of the approved
	// passage as the note holds it (ResolveTextAllows); empty when the note
	// no longer holds it.
	windows map[string]bool
}

// maxPassageWords bounds the passage ResolveTextAllows looks for in a note,
// so a long note costs O(words x maxPassageWords), never O(words²); a
// longer passage is matched by its exact run only.
const maxPassageWords = 1000

// FNV-1a 32 (scan.HashMatch), computed word by word in ResolveTextAllows.
const (
	fnvOffset32 = 2166136261
	fnvPrime32  = 16777619
)

// ResolveTextAllows returns allows with each one's approved windows: the
// note (an IndexRow of rows with the allow's RowID) is searched for a run
// of at least MinRunWords words whose PassageHash is the allow's Hash, and
// every window of each such run is approved. An allow whose passage is not
// found keeps no windows and covers only an exactly equal run.
func ResolveTextAllows(allows []TextAllow, rows []IndexRow) []TextAllow {
	want := map[string]map[uint32][]int{} // note → hash → allow indexes
	for i, a := range allows {
		if want[a.RowID] == nil {
			want[a.RowID] = map[uint32][]int{}
		}
		want[a.RowID][a.Hash] = append(want[a.RowID][a.Hash], i)
	}
	out := slices.Clone(allows)
	for _, r := range rows {
		hashes := want[r.ID]
		if len(hashes) == 0 || r.RepoKey {
			continue
		}
		for _, t := range r.Texts {
			words := Words(t)
			for i := range words {
				h := uint32(fnvOffset32)
				for j := i; j < len(words) && j-i < maxPassageWords; j++ {
					if j > i {
						h = fnvAdd(h, " ")
					}
					h = fnvAdd(h, words[j])
					if j-i+1 < MinRunWords {
						continue
					}
					for _, k := range hashes[h] {
						if out[k].windows == nil {
							out[k].windows = map[string]bool{}
						}
						for w := i; w+MinRunWords <= j+1; w++ {
							out[k].windows[strings.Join(words[w:w+MinRunWords], " ")] = true
						}
					}
				}
			}
		}
	}
	return out
}

// fnvAdd is FNV-1a 32 of s appended to the state h.
func fnvAdd(h uint32, s string) uint32 {
	for i := 0; i < len(s); i++ {
		h ^= uint32(s[i])
		h *= fnvPrime32
	}
	return h
}

// coveringAllow is the allow that lets run (the words of one run of note
// row, in the item at path) through, if any: one whose hash is the run's
// own (the exact passage), else the first of the allows of that note and
// path whose approved windows together hold every word of the run.
func coveringAllow(allows []TextAllow, row string, run []string, h uint32, path string) (TextAllow, bool) {
	if a, ok := matchTextAllow(allows, row, h, path); ok {
		return a, true
	}
	covered := make([]bool, len(run))
	first := -1
	for ai, a := range allows {
		if a.RowID != row || (a.Path != "" && a.Path != path) || len(a.windows) == 0 {
			continue
		}
		for k := 0; k+MinRunWords <= len(run); k++ {
			if !a.windows[strings.Join(run[k:k+MinRunWords], " ")] {
				continue
			}
			if first < 0 {
				first = ai
			}
			for j := k; j < k+MinRunWords; j++ {
				covered[j] = true
			}
		}
	}
	if first < 0 || slices.Contains(covered, false) {
		return TextAllow{}, false
	}
	return allows[first], true
}

// AllowCoversRun reports whether a text allow of any note lets run (a
// normalised run of words) through in the item at path: the check that a
// copy of a passage in that file may be one an allow let in, not text the
// repo holds on its own (#267).
func AllowCoversRun(allows []TextAllow, run []string, path string) bool {
	h := PassageHash(run)
	seen := map[string]bool{}
	for _, a := range allows {
		if seen[a.RowID] {
			continue
		}
		seen[a.RowID] = true
		if _, ok := coveringAllow(allows, a.RowID, run, h, path); ok {
			return true
		}
	}
	return false
}

// PassageHash is the hash a text allow keys a passage by: the normalised
// words (Words) joined by one space, hashed as secret matches are
// (scan.HashMatch), so reflowing, case and punctuation do not change it.
func PassageHash(words []string) uint32 {
	return scan.HashMatch(strings.Join(words, " "))
}

// PassageHashText is PassageHash of a passage given as text (`lore leaks
// allow --phrase`).
func PassageHashText(s string) uint32 { return PassageHash(Words(s)) }

// matchTextAllow is the allow covering a run of note row with hash h in
// the item at path, if any.
func matchTextAllow(allows []TextAllow, row string, h uint32, path string) (TextAllow, bool) {
	for _, a := range allows {
		if a.RowID == row && a.Hash == h && (a.Path == "" || a.Path == path) {
			return a, true
		}
	}
	return TextAllow{}, false
}

// AllowedDetail is the line of a text finding a text allow covers: the
// note, the run, and which allow let it through, with its reason and
// author, so the passage that ships is always accounted for.
func AllowedDetail(rowID string, words int, a TextAllow) string {
	return fmt.Sprintf("matches internal note %s (%d words in a row), allowed by %s", rowID, words, a.ID) + allowedWhy(a)
}

// allowedWhy is " (<reason>; by <author>)" of an allow, "" when it has
// neither.
func allowedWhy(a TextAllow) string {
	var why []string
	if a.Reason != "" {
		why = append(why, a.Reason)
	}
	if a.By != "" {
		why = append(why, "by "+a.By)
	}
	if len(why) == 0 {
		return ""
	}
	return " (" + strings.Join(why, "; ") + ")"
}
