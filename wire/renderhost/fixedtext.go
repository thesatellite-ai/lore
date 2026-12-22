package renderhost

// fixedtext.go — the text of a render that comes from no row (devco:D-1180).

import (
	"slices"
	"time"

	"github.com/thesatellite-ai/lore/logic/toolprofile"
	opsdirective "github.com/thesatellite-ai/lore/ops/directive"
)

// FixedText is what lore writes into a repo's files on its own account:
// LORE.md, LORE.full.md and a folder's file as rendered with no rows, the
// agent directive and each tool's pointer block. The leak checks take it
// (wire.OrgResolution.LoreText): a personal note that quotes these lines
// (a note about lore, a copied CLAUDE.md) does not make every repo's render
// internal. It is built by the functions that write the files, so a changed
// line is never missing here.
func FixedText() []string {
	summary, _ := buildBudgetedStep("", renderInput{}, fitStep{KeepHigh: keepAll})
	folder, _ := buildDirFile(dirGroup{}, dirPlan{}, 0, 0)
	out := []string{summary, buildFullFile(nil, nil), folder, dirShowNote, pinnedAsOfLine(time.Unix(0, 0)),
		opsdirective.Block(false), opsdirective.Block(true)}
	link := toolprofile.Link{FromPointer: ".lore/LORE.md", FromRoot: ".lore/LORE.md"}
	for _, p := range toolprofile.Builtins() {
		if b := p.PointerBlock(link); b != "" && !slices.Contains(out, b) {
			out = append(out, b)
		}
	}
	return out
}
