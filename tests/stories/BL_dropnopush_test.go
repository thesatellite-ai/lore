//go:build stories && !windows

package stories

// BL_dropnopush_test.go — devco D-1054: `lore branch drop` always pushed
// the drop, so a person could not discard a branch's notes on their own
// machine only, and its help did not say what it pushes.

import (
	"strings"
	"testing"
)

// TestStoryBLDropNoPush (devco:D-1054): drop --no-push discards notes no
// sync has shared yet and sends nothing (lore sync does not send it
// later either); once lore sync shared a branch's notes --no-push is
// refused with the plain drop's line; the help and the plain drop's
// output name the refs it changes on the store's remote.
func TestStoryBLDropNoPush(t *testing.T) {
	s := New(t, "BL")
	w := blStart(s)

	s.Step("day1/drop-no-push-discards-unsynced-notes-on-this-machine-only", func() {
		w.aapp.Git("switch", "-q", "-c", "feat/spike")
		w.admin.LoreIn(w.aapp, "memory", "add", "--body", "the spike tried a second cache").OK(t).Says(t, "feat/spike notes of "+blFolder)
		before := w.storeRefs("refs/lore/")
		w.admin.LoreIn(w.aapp, "branch", "drop", "--branch", "feat/spike", "--no-push").OK(t).
			Says(t, "dropped the notes of feat/spike (1 memory)", "on this machine only", "nothing was pushed", "lore branch restore --branch feat/spike")
		if got := w.storeRefs("refs/lore/"); got != before {
			t.Fatalf("drop --no-push changed the store's remote:\nbefore %q\nafter %q", before, got)
		}
		w.admin.LoreIn(w.aapp, "sync").OK(t)
		if got := w.storeRefs("refs/lore/"); strings.Contains(got, "feat%2Fspike") {
			t.Fatalf("lore sync sent the local-only drop: %q", got)
		}
		w.admin.LoreIn(w.aapp, "branch", "list").OK(t).Never(t, "feat/spike")
		w.admin.LoreIn(w.aapp, "branch", "list", "--trash").OK(t).Says(t, "feat/spike")
	})

	s.Step("day1/drop-no-push-refuses-notes-sync-shared", func() {
		w.aapp.Git("switch", "-q", "-c", "feat/shared")
		w.admin.LoreIn(w.aapp, "memory", "add", "--body", "the shared spike keeps a warm cache").OK(t)
		w.admin.LoreIn(w.aapp, "sync").OK(t)
		w.admin.LoreIn(w.aapp, "branch", "drop", "--branch", "feat/shared", "--no-push").Refused(t, "E_REFUSED", "lore sync shared them", "lore branch drop --branch feat/shared")
		if got := w.storeRefs("refs/lore/layer/"); !strings.Contains(got, "feat%2Fshared") {
			t.Fatalf("a refused drop --no-push removed the layer from the store's remote: %q", got)
		}
	})

	s.Step("day1/help-and-plain-drop-say-what-is-pushed", func() {
		w.admin.LoreIn(w.aapp, "branch", "drop", "--help").OK(t).
			Says(t, "deletes the branch's layer ref there and adds its trash ref", "--no-push", "send nothing to the store's remote")
		w.admin.LoreIn(w.aapp, "branch", "drop", "--branch", "feat/shared", "--dry-run").OK(t).
			Says(t, "would drop the notes of feat/shared", "delete refs/lore/layer/", "nothing changed")
		w.admin.LoreIn(w.aapp, "branch", "drop", "--branch", "feat/shared").OK(t).
			Says(t, "pushed it to the store's remote: deleted refs/lore/layer/", "feat%2Fshared there and added the trash ref")
		if got := w.storeRefs("refs/lore/layer/"); strings.Contains(got, "feat%2Fshared") {
			t.Fatalf("a plain drop left the layer on the store's remote: %q", got)
		}
		if got := w.storeRefs("refs/lore/layer-trash/"); !strings.Contains(got, "feat%2Fshared") {
			t.Fatalf("a plain drop pushed no trash ref: %q", got)
		}
	})
}
