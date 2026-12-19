package lint

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestCopiedSettlesOnePerPair pins devco:D-1162 (bug hunt H-423): lint and
// doctor name ONE bulk move per pair of stores holding copies, not only
// one `--where id=` move per row (~5,000 after a 0.1.17 adopt). The rows
// go from the repo into the store whichever copy lists show (the move
// keeps the newest text, --copied); between two stores, from the one
// holding most stale copies. Lint's text and JSON carry the line.
func TestCopiedSettlesOnePerPair(t *testing.T) {
	created := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	var actor ids.ID[ids.Actor]
	n := byte(0)
	pair := func(a, b store.Source, aNewer bool) []sourced {
		n++
		at := func(newer bool) time.Time {
			if newer {
				return created.Add(time.Hour)
			}
			return created
		}
		mk := func(newer bool) row.Row {
			return row.Row{Table: schema.TableMemories, ID: id(t, ids.PrefixMemory, n), CreatedAt: created,
				HLC: hlc.Next(hlc.HLC{}, at(newer), actor), Fields: map[string]value.Value{fBody: tx(t, fmt.Sprint("note ", n))}}
		}
		return []sourced{{src: a, r: mk(aNewer)}, {src: b, r: mk(!aNewer)}}
	}
	var mems []sourced
	mems = append(mems, pair(store.SourceRepo, "notes/shop", true)...)  // stale copy in notes/shop
	mems = append(mems, pair(store.SourceRepo, "notes/shop", false)...) // stale copy in repo
	mems = append(mems, pair("notes/a", "notes/b", true)...)            // stale in notes/b, twice
	mems = append(mems, pair("notes/a", "notes/b", true)...)
	mems = append(mems, pair("notes/a", "notes/b", false)...) // stale in notes/a once
	found := copiedIDs(map[row.Table][]sourced{schema.TableMemories: mems})
	if len(found) != 5 {
		t.Fatalf("findings %d, want 5: %+v", len(found), found)
	}
	got := CopiedSettles(found)
	want := []string{
		"lore row move --from notes/b --to notes/a --copied --yes",
		"lore row move --from repo --to notes/shop --copied --yes",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("[devco:D-1162] CopiedSettles = %q, want %q", got, want)
	}
	out := RunOut{Findings: found, Count: len(found), Settle: got}
	if txt := out.Text(); !strings.Contains(txt, "every copied_id between two stores at once (--dry-run lists them first): "+want[1]) {
		t.Fatalf("lint text names no bulk settle:\n%s", txt)
	}
	if len(CopiedSettles(nil)) != 0 || len(CopiedSettles([]Finding{{Code: "near_duplicate", Store: "repo"}})) != 0 {
		t.Fatal("no copied_id finding: want no settle line")
	}
}
