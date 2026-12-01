package trust

import (
	"strings"
	"unicode"
)

// OnlyRemoves reports whether after is before with words or punctuation
// deleted and nothing added, reworded or reordered (case and whitespace
// ignored), and no deleted word turns or limits what a rule says
// (TurnWords). An agent's edit of that shape keeps a rule's approval
// (#226 item 2): taking a quoted passage out of an approved rule asked
// a person to approve it again, nine rules took nine calls. Removing a
// word like "not" or "only" flips or widens the rule, so such an edit
// goes back to review like any rewrite. Words are compared whole, so
// "unsafe" -> "safe" is a change, not a removal. An after without a
// single word is never "only a removal" (the rule would say nothing).
func OnlyRemoves(before, after string) bool {
	b, a := tokens(before), tokens(after)
	if !hasWord(a) {
		return false
	}
	i := 0
	for _, t := range a {
		for i < len(b) && b[i] != t {
			i++
		}
		if i == len(b) {
			return false
		}
		i++
	}
	// The deleted tokens are before's minus after's as multisets, whatever
	// alignment matched them, so the turn-word check counts.
	left := map[string]int{}
	for _, t := range b {
		left[t]++
	}
	for _, t := range a {
		left[t]--
	}
	for t, n := range left {
		if n > 0 && turns(t) {
			return false
		}
	}
	return true
}

// TurnWords are the words whose removal changes what a rule says rather
// than shortening it: negations (a rule's "never" or "not" dropped flips
// it), the words that limit where it applies or what it allows (dropping
// "only" or "unless" widens it) and the severity words. Any word ending
// in "n't" counts as a negation too.
var TurnWords = []string{
	"not", "no", "never", "none", "nor", "neither", "nothing", "nobody", "nowhere", "without", "cannot",
	"only", "except", "unless", "but",
	"must", "should", "shall", "may", "always",
}

// turns reports whether removing the word t needs a person's review.
func turns(t string) bool {
	if strings.HasSuffix(t, "n't") {
		return true
	}
	for _, w := range TurnWords {
		if t == w {
			return true
		}
	}
	return false
}

// tokens splits s into lower-case words (letters, digits, _ and -, with
// an apostrophe inside: "don't") and single punctuation runes; whitespace
// separates and is dropped. A curly apostrophe reads as a straight one.
func tokens(s string) []string {
	var out []string
	var w strings.Builder
	flush := func() {
		if w.Len() > 0 {
			out = append(out, w.String())
			w.Reset()
		}
	}
	rs := []rune(strings.ToLower(strings.ReplaceAll(s, "’", "'")))
	for i, r := range rs {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-':
			w.WriteRune(r)
		case r == '\'' && w.Len() > 0 && i+1 < len(rs) && unicode.IsLetter(rs[i+1]):
			w.WriteRune(r)
		case unicode.IsSpace(r):
			flush()
		default:
			flush()
			out = append(out, string(r))
		}
	}
	flush()
	return out
}

// hasWord reports whether ts holds at least one word token.
func hasWord(ts []string) bool {
	for _, t := range ts {
		for _, r := range t {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return true
			}
		}
	}
	return false
}
