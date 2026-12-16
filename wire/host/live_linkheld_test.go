package host

import (
	"context"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/live"
	"github.com/thesatellite-ai/lore/store"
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

// ltComment2 is a second comment row, written after the repo was linked.
const ltComment2 = "cmt_01a1a6841fc0784d92a62b0acf148b3d"

// TestLinkedRepoLandsRowsWrittenToIt (devco:D-1097): D-1095 held every
// live row of a repo linked to a store folder, so a row written there on
// purpose (`--to repo`, a client repo's own task) never landed: not on
// main, not on lore/land, never on the protected-main ride-along. Now a
// row first written while the repo is linked carries to_repo and lands
// through each path; the row from before the link still stays off.
func TestLinkedRepoLandsRowsWrittenToIt(t *testing.T) {
	saved := ghOnPath
	ghOnPath = func() bool { return true }
	t.Cleanup(func() { ghOnPath = saved })
	const move = "lore store adopt --target acme/demo --move --own --yes"
	for _, client := range []bool{false, true} {
		name := map[bool]string{false: "own repo lands on main", true: "client repo lands on lore/land"}[client]
		t.Run(name, func(t *testing.T) {
			x := newLPRFixture(t, client, nil) // ltComment: written before the link
			x.f.s.h.cfg.RepoLinked = func(context.Context) bool { return true }
			x.f.s.h.cfg.LinkedMove = func(context.Context) string { return move }
			r := &liveRun{h: x.f.s.h, sessions: map[string]*liveSession{}, kind: live.FetchAlways, asked: true}
			ctx := withRun(context.Background(), r)
			b := &liveBackend{inner: x.f.inner, top: x.f.s.top, folder: live.RootFolder}
			if err := b.Write(ctx, []store.Change{{Row: ltRow(t, "comments", ltComment2, 2, "a note for the repo", false)}}); err != nil {
				t.Fatal(err)
			}
			r.finish(ctx)
			marks := map[string]bool{}
			for _, p := range strings.Split(gitOutT(t, x.f.s.top, "ls-tree", "-r", "--name-only", live.RefLive), "\n") {
				if !strings.HasSuffix(p, ".json") || strings.HasPrefix(p, "_live/") {
					continue
				}
				f, err := live.DecodeFile([]byte(gitOutT(t, x.f.s.top, "show", live.RefLive+":"+p)))
				if err != nil {
					t.Fatal(err)
				}
				marks[f.ID()] = f.Block.ToRepo
			}
			if !marks[ltComment2] || marks[ltComment] {
				t.Fatalf("to_repo marks = %v, want only the row written after the link", marks)
			}
			r = &liveRun{h: x.f.s.h, sessions: map[string]*liveSession{}, kind: live.FetchAlways, asked: true}
			ctx = withRun(context.Background(), r)
			sess := r.session(ctx, x.f.s.top)
			items, err := sess.landableRows(ctx)
			for id, want := range map[string]string{ltComment: "stays off main", ltComment2: "lands on main"} {
				ex, eerr := sess.explainLines(ctx, live.RootFolder, id)
				if eerr != nil || !strings.Contains(ex.Land.Text, want) {
					t.Fatalf("explain %s land = %q (%v), want %q", id, ex.Land.Text, eerr, want)
				}
			}
			r.finish(ctx)
			if err != nil || len(items) != 1 || items[0].Key.ID != ltComment2 {
				t.Fatalf("landableRows (pre-push fold, ride-along) = %v (%v), want only %s", items, err, ltComment2)
			}
			got := x.sync(t)
			if !strings.Contains(got, "1 live row(s) of this repo stay off main") || !strings.Contains(got, move) {
				t.Fatalf("the row from before the link is not named as held:\n%s", got)
			}
			ref := "refs/heads/main"
			if client {
				ref = "refs/heads/" + LandPRBranch
				if after := x.remoteRef(t, "refs/heads/main"); after != x.main {
					t.Fatalf("a client repo's sync pushed to main:\n%s", got)
				}
			}
			tip := x.remoteRef(t, ref)
			if tip == "" || tip == x.main {
				t.Fatalf("the row written to the repo did not land on %s:\n%s", ref, got)
			}
			files := gitOutT(t, x.bare, "ls-tree", "-r", "--name-only", tip)
			if !strings.Contains(files, ltComment2) || strings.Contains(files, ltComment+".json") {
				t.Fatalf("%s holds %q, want %s and not the row from before the link", ref, files, ltComment2)
			}
		})
	}
}
