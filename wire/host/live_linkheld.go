package host

// live_linkheld.go — a repo linked to a store folder never lands live rows
// on its own branch (devco:D-1095, #1). Its rows belong in the store folder
// it is linked to (every write with no --to goes there), so a live row it
// still holds was written before the link (or with --to repo). Before, the
// landing pass copied such rows onto the default branch once they passed
// live.max_age and pushed that commit straight to the code repo's remote,
// though the session had only written to the store. Now:
//
//	landing pass / pre-push fold / ride-along
//	  ─▶ repo not linked            ─▶ lands as before (live_land.go)
//	  ─▶ repo linked to <store>/<f> ─▶ nothing lands, nothing is pushed to
//	        the branch; the rows stay live and one line names the command
//	        that moves them to the folder (lore store adopt … --move)
//
// Doctor and `lore sync status` say the same instead of "waiting to land".

import (
	"context"
	"fmt"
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

// linkHeldLine is landLines' line for out (empty when nothing was held).
func linkHeldLine(out landOutcome, branch string) []string {
	if out.LinkHeld == 0 {
		return nil
	}
	return []string{fmt.Sprintf(landLinkHeldLine, liveLogPrefix, out.LinkHeld, branch, out.LinkMove)}
}

// linkHeldCount is how many rows of plan a linked repo keeps live that are
// its own notes: not deleted, not on the branch already, not a companion
// row (an actor row that went live beside a note; it never lands alone).
func linkHeldCount(plan []landPlanRow) int {
	n := 0
	for _, p := range plan {
		if !p.File.Deleted() && !p.Decision.OnMain() && !p.File.Block.Companion {
			n++
		}
	}
	return n
}
