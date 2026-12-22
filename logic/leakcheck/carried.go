package leakcheck

// carried.go — text a repo file repeats from the repo's own rows
// (devco:D-1180). `lore render` prints the repo's rows into tracked files
// (.lore/LORE.md, .lore/LORE.full.md, a folder's file). When a note of an
// internal store says the same words as one of those rows, the row file is
// where that is decided: it is checked itself, whatever commit or push
// carries it. The generated file repeats the row and adds nothing, so a
// finding in it that a row of the same tree already holds is not a second
// leak. Why: the guard refused lore's own render, a file nobody can edit
// by hand, for text whose real home it had already checked.

import (
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/logic/canonjson"
)

// Carried is what the rows of one tree say: the windows of their text and
// the ids they are known by or name. The zero value holds nothing.
type Carried struct {
	windows map[uint64]bool
	ids     map[string]bool
}

// AddText adds texts; a run of words counts only inside one of them.
func (c *Carried) AddText(texts ...string) {
	if c.windows == nil {
		c.windows = map[uint64]bool{}
	}
	for _, h := range TextWindows(texts) {
		c.windows[h] = true
	}
}

// AddRow adds a row file's content: its id, the ids it names, each of its
// texts, and its title with its body, which render prints one after the
// other. A deleted row, or a file that is no row, adds nothing.
func (c *Carried) AddRow(content []byte) {
	doc := decodeDoc(content)
	id := doc.Str(rowKeyID)
	if deletedDoc(doc) || id == "" {
		return
	}
	if c.ids == nil {
		c.ids = map[string]bool{}
	}
	c.ids[id] = true
	for _, ref := range refsIn(doc) {
		c.ids[ref] = true
	}
	for _, k := range carriedFields {
		c.AddText(doc.Str(k))
	}
	c.AddText(doc.Str("title") + " " + doc.Str("body"))
}

// RowDeleted reports whether content is a deleted row's file (a row moved
// to another store leaves one).
func RowDeleted(content []byte) bool { return deletedDoc(decodeDoc(content)) }

// deletedDoc is RowDeleted over a decoded row.
func deletedDoc(doc canonjson.Object) bool {
	deleted, _ := doc[rowKeyDeleted].AsBool()
	return deleted
}

// carriedFields are the row fields render prints.
var carriedFields = []string{"title", "name", "body", "summary", "description", "reason", "notes", "globs"}

// Row file keys AddRow reads (model/row KeyID, KeyDeleted; this layer
// reads documents, not rows).
const (
	rowKeyID      = "id"
	rowKeyDeleted = "_deleted"
)

// Holds reports whether the rows already say what finding f is about: every
// MinRunWords-word window of a text finding's passage, or the row id an id
// finding names. Any other rule (a person's address, a metadata value, a
// session id) is never carried: fail closed.
func (c *Carried) Holds(f Finding) bool {
	switch f.Rule {
	case RuleText:
		words := strings.Fields(f.Passage)
		ws := TextWindows([]string{f.Passage})
		return len(words) >= MinRunWords && len(ws) > 0 && !slices.ContainsFunc(ws, func(h uint64) bool { return !c.windows[h] })
	case RuleID:
		return IsRowID(f.Literal) && c.ids[f.Literal]
	case RuleRef, RuleSecret, RuleActor, RuleSession, RuleExactToken, RuleKeyPair, RuleKeyName, RuleForeignKey:
	}
	return false
}
