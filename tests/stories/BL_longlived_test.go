//go:build stories && !windows

package stories

// BL_longlived_test.go — BL-26 (devco:D-1053): a long-lived shared code
// branch (stag, production, ...) writes to the shared notes with no
// setting, so a teammate on the default branch sees what a member wrote
// there; `lore branch mode` names the rule; a layer left on a branch that
// writes to the shared notes now is named by `lore branch share` and
// `lore doctor` with the land line that moves it, and that line works.

import "testing"

// TestStoryBL26LongLivedBranchesShare (BL-26).
func TestStoryBL26LongLivedBranchesShare(t *testing.T) {
	s := New(t, "BL")
	w := blStart(s)
	third, thirdApp := w.blJoin(blThird)

	s.Step("day1/a-note-on-stag-goes-to-the-shared-notes", func() {
		w.aapp.Git("switch", "-q", "-c", "stag")
		w.aapp.Git("push", "-q", "-u", "origin", "stag")
		w.admin.LoreIn(w.aapp, "branch", "mode").OK(t).Says(t, "mode       shared", "rule       long-lived branch name", "branches.main_like pattern stag")
		w.admin.LoreIn(w.aapp, "branch", "mode", "--json").OK(t).Says(t, `"rule": "long_lived_name"`, `"mode": "shared"`)
		w.admin.LoreIn(w.aapp, "memory", "add", "--body", "the staging deploy needs the cache warmed").OK(t).Never(t, "stag notes", "not shared with the default branch")
		w.admin.LoreIn(w.aapp, "sync").OK(t)
		for _, b := range []string{"production", "develop", "master"} {
			w.admin.LoreIn(w.aapp, "branch", "mode", "--branch", b).OK(t).Says(t, "mode       shared", "long-lived branch name")
		}
		w.admin.LoreIn(w.aapp, "branch", "mode", "--branch", "feat/login").OK(t).Says(t, "mode       isolated", "rule       feature branch default")
	})

	s.Step("day1/a-teammate-on-main-sees-it", func() {
		third.LoreIn(thirdApp, "sync").OK(t)
		third.LoreIn(thirdApp, "memory", "list").OK(t).Says(t, "cache warmed")
	})

	s.Step("day2/a-layer-left-on-a-branch-now-shared-is-named-and-lands", func() {
		s.AdvanceDays(1)
		w.aapp.Git("switch", "-q", "-c", "qa", "main")
		w.admin.LoreIn(w.aapp, "memory", "add", "--body", "qa runs against the seeded database").OK(t).Says(t, "qa notes of "+blFolder)
		w.admin.LoreIn(w.aapp, "branch", "share", "--branch", "qa", "--yes").OK(t).
			Says(t, "its branch layer still holds 1 memory", "lore branch land --branch qa")
		w.admin.LoreIn(w.aapp, "doctor").Says(t, "qa writes to the shared notes (explicit share qa)", "still holds 1 memory", "lore branch land --branch qa")
		w.admin.LoreIn(w.aapp, "branch", "show", "--branch", "qa").OK(t).Says(t, "seeded database")
		w.admin.LoreIn(w.aapp, "branch", "land", "--branch", "qa").OK(t).Says(t, "landed 1 memory")
		w.admin.LoreIn(w.aapp, "doctor").Never(t, "qa writes to the shared notes")
		third.LoreIn(thirdApp, "sync").OK(t)
		third.LoreIn(thirdApp, "memory", "list").OK(t).Says(t, "seeded database")
	})

	s.Step("day2/an-explicit-isolate-still-gives-stag-a-layer", func() {
		w.aapp.Git("switch", "-q", "stag")
		w.admin.LoreIn(w.aapp, "branch", "isolate", "--branch", "stag", "--yes").OK(t)
		w.admin.LoreIn(w.aapp, "branch", "mode").OK(t).Says(t, "mode       isolated", "rule       explicit isolate")
	})
}
