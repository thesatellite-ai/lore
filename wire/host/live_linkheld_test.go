package host

import (
	"context"
	"strings"
	"testing"
)

// TestLinkedRepoNeverLandsLiveRows (devco:D-1095, #1): in a repo linked to
// a store folder, `lore sync` landed a live row written before the link
// onto the code repo's main and pushed that commit straight to its remote.
// Now nothing reaches main, the row stays live, and the line names the
// command that moves it to the folder; the pre-push fold and the
// ride-along take nothing either. Unlinked, the same row lands as before.
func TestLinkedRepoNeverLandsLiveRows(t *testing.T) {
	const move = "lore store adopt --target acme/demo --move --own --yes"
	x := newLPRFixture(t, false, nil)
	x.f.s.h.cfg.RepoLinked = func(context.Context) bool { return true }
	x.f.s.h.cfg.LinkedMove = func(context.Context) string { return move }
	got := x.sync(t)
	if after := x.remoteRef(t, "refs/heads/main"); after != x.main {
		t.Fatalf("a linked repo's sync pushed to main (%s -> %s):\n%s", x.main, after, got)
	}
	if !strings.Contains(got, "stay off main") || !strings.Contains(got, move) {
		t.Fatalf("the sync does not say the row stays off main and how it moves:\n%s", got)
	}
	if n := x.liveRows(t); n != 1 {
		t.Fatalf("live rows after the sync = %d, want 1 (kept for the move)", n)
	}
	items, err := x.f.s.landableRows(context.Background())
	if err != nil || len(items) != 0 {
		t.Fatalf("landableRows in a linked repo = %d rows (%v), want none: the pre-push fold and the ride-along would carry them", len(items), err)
	}
	x.f.s.h.cfg.RepoLinked = func(context.Context) bool { return false }
	got = x.sync(t)
	if after := x.remoteRef(t, "refs/heads/main"); after == x.main {
		t.Fatalf("unlinked, the row did not land on main:\n%s", got)
	}
}

// TestLinkHeldLineFallback: with no LinkedMove the line still names a
// command shape with named flags.
func TestLinkHeldLineFallback(t *testing.T) {
	lines := landLines(landOutcome{Branch: "main", LinkHeld: 2, LinkMove: linkHeldMoveFallback})
	if len(lines) != 1 || !strings.Contains(lines[0], "2 live row(s) of this repo stay off main") || !strings.Contains(lines[0], "--target") {
		t.Fatalf("lines = %q", lines)
	}
}
