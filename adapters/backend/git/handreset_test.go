package git

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/store"
)

// handCommit commits everything staged in dir as a plain git commit.
func handCommit(t *testing.T, dir, subject string) string {
	t.Helper()
	gitIn(t, dir, "", "-c", "user.name=alice", "-c", "user.email=alice@example.com", "commit", "-q", "--no-verify", "-m", subject)
	return strings.TrimSpace(gitIn(t, dir, "", "rev-parse", "HEAD"))
}

// TestSettleHandResetPutsBackWhatTheResetLeft (bug hunt H-322,
// devco:D-1059): after a mixed `git reset` onto a newer commit the rows
// that commit added, edited and deleted are put as it holds them, a file
// really deleted by hand stays a hand delete, and the same reset is never
// judged twice.
func TestSettleHandResetPutsBackWhatTheResetLeft(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"--mixed", "--soft"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			b, g, ctx := clone(t, newRemote(t, true)), newGen(t), context.Background()
			dir := b.Dir()
			kept, edited, dropped := g.row(newID(t), "kept", hlc.HLC{}), g.row(newID(t), "first text", hlc.HLC{}), g.row(newID(t), "dropped later", hlc.HLC{})
			write(t, b, store.Change{Row: kept}, store.Change{Row: edited}, store.Change{Row: dropped})
			old := b.HeadCommit(ctx)
			added, later := g.row(newID(t), "added later", hlc.HLC{}), g.row(edited.ID, "second text", edited.HLC)
			write(t, b, store.Change{Row: added}, store.Change{Row: later, Expect: edited.HLC})
			gitIn(t, dir, "", "rm", "-q", "--", rootRowPath(dropped.ID))
			newer := handCommit(t, dir, "drop a row")
			at := func(r store.Row) string { return filepath.Join(dir, filepath.FromSlash(rootRowPath(r.ID))) }

			gitIn(t, dir, "", "reset", "-q", "--hard", old)
			gitIn(t, dir, "", "reset", "-q", mode, newer) // by hand: HEAD moves, the files stay
			if err := os.Remove(at(kept)); err != nil {   // a real hand delete
				t.Fatal(err)
			}
			if rep, err := b.HandChanges(ctx); err != nil || len(rep.Rows) != 4 {
				t.Fatalf("before the settle the reset must show as 4 changed rows, got %+v %v", rep.Rows, err)
			}
			res, err := b.SettleHandReset(ctx)
			if err != nil {
				t.Fatal(err)
			}
			wantBack := []string{rootRowPath(added.ID), rootRowPath(edited.ID)}
			slices.Sort(wantBack)
			slices.Sort(res.Restored)
			if !res.Found() || res.From != old || res.To != newer || !slices.Equal(res.Restored, wantBack) || !slices.Equal(res.Removed, []string{rootRowPath(dropped.ID)}) {
				t.Fatalf("settle = %+v, want from %s to %s restored %v removed %s", res, old, newer, wantBack, rootRowPath(dropped.ID))
			}
			if got, _ := os.ReadFile(at(added)); string(got) != string(added.Doc) {
				t.Errorf("the row the newer commit added is not back: %q", got)
			}
			if got, _ := os.ReadFile(at(edited)); string(got) != string(later.Doc) {
				t.Errorf("the row the newer commit edited still holds the old text: %q", got)
			}
			if _, err := os.Stat(at(dropped)); !os.IsNotExist(err) {
				t.Errorf("the row the newer commit deleted is still a file: %v", err)
			}
			rep, err := b.HandChanges(ctx)
			if err != nil || len(rep.Rows) != 1 || rep.Rows[0].ID != kept.ID || rep.Rows[0].Kind != HandDeleted {
				t.Fatalf("after the settle only the real hand delete is left, got %+v %v", rep.Rows, err)
			}
			// settled: a file of the newer commit deleted by hand now is a hand delete
			if err := os.Remove(at(added)); err != nil {
				t.Fatal(err)
			}
			if again, err := b.SettleHandReset(ctx); err != nil || again.Found() {
				t.Fatalf("the same reset was judged twice: %+v %v", again, err)
			}
			if _, err := os.Stat(at(added)); !os.IsNotExist(err) {
				t.Fatalf("a hand delete made after the settle was put back: %v", err)
			}
		})
	}
}

// TestSettleHandResetLeavesOwnLostCommits: a reset back onto an older
// commit leaves this clone's own newer rows in the working tree; they are
// the clone's own changes, not the other side's, and stay for the pick-up.
// A clone with no reset is not looked at.
func TestSettleHandResetLeavesOwnLostCommits(t *testing.T) {
	t.Parallel()
	b, g, ctx := clone(t, newRemote(t, true)), newGen(t), context.Background()
	dir := b.Dir()
	first := g.row(newID(t), "first", hlc.HLC{})
	write(t, b, store.Change{Row: first})
	old := b.HeadCommit(ctx)
	if res, err := b.SettleHandReset(ctx); err != nil || res.Found() {
		t.Fatalf("no reset was made: %+v %v", res, err)
	}
	// lore's own move of the clone is not a reset made by hand
	second := g.row(newID(t), "second", hlc.HLC{})
	write(t, b, store.Change{Row: second})
	newer := b.HeadCommit(ctx)
	if err := b.resetTo(ctx, old); err != nil {
		t.Fatal(err)
	}
	if err := b.resetTo(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(rootRowPath(second.ID)))); err != nil {
		t.Fatal(err)
	}
	if res, err := b.SettleHandReset(ctx); err != nil || res.Found() {
		t.Fatalf("lore's own reset was taken for a hand reset: %+v %v", res, err)
	}
	gitIn(t, dir, "", "checkout", "--", rootRowPath(second.ID))
	mine := g.row(newID(t), "written here, never pushed", hlc.HLC{})
	write(t, b, store.Change{Row: mine})
	gitIn(t, dir, "", "reset", "-q", old)
	res, err := b.SettleHandReset(ctx)
	if err != nil || !res.Found() || len(res.Restored)+len(res.Removed) != 0 {
		t.Fatalf("settle = %+v %v, want the reset found and no file touched", res, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rootRowPath(mine.ID)))); string(got) != string(mine.Doc) {
		t.Fatalf("the clone's own row file was touched: %q", got)
	}
}
