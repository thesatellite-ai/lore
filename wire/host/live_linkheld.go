package host

// live_linkheld.go — a repo linked to a store folder never lands the live
// rows it held from before the link on its own branch (devco:D-1095, #1).
// Its rows belong in the store folder it is linked to (every write with no
// --to goes there). Before, the landing pass copied rows written before the
// link onto the default branch once they passed live.max_age and pushed
// that commit straight to the code repo's remote, though the session had
// only written to the store. A row written into the repo AFTER the link
// was asked for (`--to repo`, a client repo's own row): its live block
// carries to_repo (live_backend.go Write) and it lands like any repo row,
// through the landing pass's leak check, lore/land or the ride-along
// (devco:D-1097: holding those too broke the protected-main ride-along of
// a linked client repo). Now:
//
//	landing pass / pre-push fold / ride-along
//	  ─▶ repo not linked                ─▶ lands as before (live_land.go)
//	  ─▶ repo linked to <store>/<f>
//	       ─▶ row marked to_repo        ─▶ lands as before
//	       ─▶ row from before the link  ─▶ stays live, never pushed to the
//	            branch; one line names the command that moves it to the
//	            folder (lore store adopt … --move)
//
// Companion rows (an actor beside a note) land only beside a landing row.
// Doctor and `lore sync status` say the same instead of "waiting to land".

import (
	"context"
	"fmt"

	"github.com/thesatellite-ai/lore/adapters/live"
)

// linkHeldMoveFallback is the move step when cmd/lore passes no
// LinkedMove (tests, an embedding without org resolution).
const linkHeldMoveFallback = "lore store adopt --target <store>/<folder> --move --yes"

// landLinkHeldLine is landLines' line for rows a linked repo keeps off its
// branch: prefix, count, branch, the move command.
const landLinkHeldLine = "%s%d live row(s) of this repo stay off %s: the repo is linked to a store folder, where its rows belong, so lore never lands them on its branch; move them there with: %s"

// linkHeldWhy is `lore sync status`'s reason for such a row: branch, the
// move command.
const linkHeldWhy = "stays off %s: this repo is linked to a store folder; move it there with: %s"

// doctorLinkHeldWarning is doctor's line: count, branch, the move command.
const doctorLinkHeldWarning = "%d live row(s) of this repo never land on %s: the repo is linked to a store folder, where its rows belong; move them there with: %s"

// linkHeld reports whether this repo is linked to a store folder, so its
// live rows never land on the branch, and the command that moves them to
// the folder.
func (s *liveSession) linkHeld(ctx context.Context) (bool, string) {
	if s.h.cfg.RepoLinked == nil || !s.h.cfg.RepoLinked(ctx) {
		return false, ""
	}
	cmd := ""
	if s.h.cfg.LinkedMove != nil {
		cmd = s.h.cfg.LinkedMove(ctx)
	}
	if cmd == "" {
		cmd = linkHeldMoveFallback
	}
	return true, cmd
}

// lazyLinked answers s.linkHeld's first value, asked once per call site
// and only when needed (the link lookup reads the org's stores).
func lazyLinked(ctx context.Context, s *liveSession) func() bool {
	asked, linked := false, false
	return func() bool {
		if !asked {
			asked = true
			linked, _ = s.linkHeld(ctx)
		}
		return linked
	}
}

// linkKept reports whether a linked repo still lands f: a row written into
// the repo after the link (to_repo) or a companion row, which lands only
// beside one (withoutLoneSupporting).
func linkKept(f live.File) bool {
	return f.Block.ToRepo || f.Block.Companion
}

// linkFilter is the row filter of this repo's landing: nil when the repo
// is not linked (every row lands), else linkKept.
func (s *liveSession) linkFilter(ctx context.Context) func(live.File) bool {
	if held, _ := s.linkHeld(ctx); !held {
		return nil
	}
	return linkKept
}

// splitLinkHeld splits items into the rows that land and the number of
// content rows a linked repo keeps off its branch (keep nil: none held).
func splitLinkHeld(items []live.LandItem, keep func(live.File) bool) ([]live.LandItem, int) {
	if keep == nil {
		return items, 0
	}
	var out []live.LandItem
	held := 0
	for _, it := range items {
		if keep(it.File) {
			out = append(out, it)
			continue
		}
		held++
	}
	return out, held
}

// linkHeldLine is landLines' line for out (empty when nothing was held).
func linkHeldLine(out landOutcome, branch string) []string {
	if out.LinkHeld == 0 {
		return nil
	}
	return []string{fmt.Sprintf(landLinkHeldLine, liveLogPrefix, out.LinkHeld, branch, out.LinkMove)}
}

// linkHeldCount is how many rows of plan a linked repo keeps live that are
// its own notes from before the link: not deleted, not on the branch
// already, not written to the repo on purpose since (to_repo), not a
// companion row (an actor row that went live beside a note; it never
// lands alone).
func linkHeldCount(plan []landPlanRow) int {
	n := 0
	for _, p := range plan {
		if !p.File.Deleted() && !p.Decision.OnMain() && !linkKept(p.File) {
			n++
		}
	}
	return n
}
