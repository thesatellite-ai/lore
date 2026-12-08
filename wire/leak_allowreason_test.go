package wire

import (
	"slices"
	"testing"

	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/schema"
)

// TestLeakIndexSkipsAllowReason (public issue #268, devco:D-1080): an
// allow's reason says which text is public and naturally repeats it, so a
// secret_allows row is never a note the text rule matches: the commit the
// allow approved passes, instead of being refused again naming the allow
// (each allow asking for another one). The allow's id stays indexed (a
// client repo naming it is still refused), and the note the allow covers
// still blocks the same words elsewhere. Break-verified: with
// leakApprovalTables empty, the allow's reason is indexed text and the
// first check refuses naming the allow.
func TestLeakIndexSkipsAllowReason(t *testing.T) {
	const (
		allowID = "sal_01a1a67a33b7777587cca0cfc9e5d811"
		decID   = "dec_01a1a67a33b7777587cca0cfc9e5d812"
		names   = "widget.favicon_ico, widget.apple_touch_icon, widget.icon_192, widget.icon_512"
	)
	allows := leakIndexRows([]row.Row{leakTestRow(t, allowID, map[string]string{
		"reason": "the setting names " + names + " are public, documented in docs/config.md", "rule_id": leakcheck.TextAllowRule, "path": "docs/config.md",
	})}, schema.TableSecretAllows, "acme/app", leakStoreLabelPrefix+"acme/app", nil, true)
	if len(allows) != 1 || len(allows[0].Texts) != 0 || allows[0].ID != allowID {
		t.Fatalf("an allow must be indexed by id with no text: %+v", allows)
	}
	doc := []leakcheck.Item{{Where: "docs/config.md", Content: []byte("The icon settings: " + names + ".\n")}}
	if fs := leakcheck.Blocking(leakcheck.Check(doc, leakcheck.NewIndex(allows, nil), leakcheck.Options{ClientRepo: true})); len(fs) != 0 {
		t.Fatalf("the passage an allow approves was refused as a leak of the allow: %+v", fs)
	}
	named := []leakcheck.Item{{Where: "docs/config.md", Content: []byte("see " + allowID + "\n")}}
	if fs := leakcheck.Blocking(leakcheck.Check(named, leakcheck.NewIndex(allows, nil), leakcheck.Options{ClientRepo: true})); len(fs) != 1 || fs[0].Rule != leakcheck.RuleID {
		t.Fatalf("a client repo naming the allow's id must still block: %+v", fs)
	}
	decs := leakIndexRows([]row.Row{leakTestRow(t, decID, map[string]string{"body": "Chosen: four uploads, settings " + names + ", stored like the logo."})},
		schema.TableDecisions, "acme/app", leakStoreLabelPrefix+"acme/app", nil, true)
	fs := leakcheck.Blocking(leakcheck.Check(doc, leakcheck.NewIndex(slices.Concat(allows, decs), nil), leakcheck.Options{ClientRepo: true}))
	if len(fs) != 1 || fs[0].RowID != decID {
		t.Fatalf("the decision's words must still block, and only for the decision: %+v", fs)
	}
}
