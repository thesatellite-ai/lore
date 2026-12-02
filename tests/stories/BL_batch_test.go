//go:build stories && !windows

package stories

// BL_batch_test.go — story BL-27 (tests/stories/BL-branch-layers.md): a
// batch apply on a code branch with a layer names where it writes before it
// writes, takes --no-layer like every add and edit, and its undo puts the
// rows back where the batch wrote them (devco:D-1052).

import (
	"testing"
)

// TestStoryBL27BatchApplyNoLayer (BL-27): on feat/notes (a branch with a
// layer) `lore batch apply --dry-run` names the branch's notes as the
// target and the --no-layer command; the apply says so too; --no-layer
// sends the file to the shared notes, which main reads at once; a line's
// own "no_layer" is refused naming the flag; `lore batch undo` run on the
// branch takes the shared rows out of the shared notes, not the layer; the
// undo of a folder's first batch keeps the folder's project row, so the
// folder still takes notes.
func TestStoryBL27BatchApplyNoLayer(t *testing.T) {
	s := New(t, "BL")
	w := blStart(s)
	shared := `{"op": "memory add", "input": {"body": "the staging db is read only"}}` + "\n" +
		`{"op": "memory add", "input": {"body": "deploys freeze on fridays"}}` + "\n"
	var batch string
	s.Step("day1/the-target-is-named-before-writing", func() {
		w.aapp.Git("switch", "-q", "-c", "feat/notes")
		w.aapp.WriteFile("shared.jsonl", shared)
		w.aapp.WriteFile("branch.jsonl", `{"op": "memory add", "input": {"body": "the new parser drops tabs"}}`+"\n")
		w.admin.LoreIn(w.aapp, "batch", "apply", "--file", "shared.jsonl", "--dry-run").OK(t).
			Says(t, "feat/notes notes of "+blFolder, "lore batch apply --file shared.jsonl --no-layer", "nothing written")
		w.admin.LoreIn(w.aapp, "memory", "list").OK(t).Never(t, "the staging db is read only")
		w.admin.LoreIn(w.aapp, "batch", "apply", "--file", "branch.jsonl").OK(t).
			Says(t, "feat/notes notes of "+blFolder, "lore batch apply --file branch.jsonl --no-layer")
	})
	s.Step("day1/no-layer-writes-the-shared-notes", func() {
		r := w.admin.LoreIn(w.aapp, "batch", "apply", "--file", "shared.jsonl", "--no-layer").OK(t).
			Says(t, "shared notes").Never(t, "feat/notes notes")
		batch = idIn(t, blBatchID, r)
		w.aapp.Git("switch", "-q", "main")
		w.admin.LoreIn(w.aapp, "memory", "list").OK(t).
			Says(t, "the staging db is read only", "deploys freeze on fridays").Never(t, "the new parser drops tabs")
	})
	s.Step("day1/a-lines-own-no-layer-is-refused", func() {
		w.aapp.Git("switch", "-q", "feat/notes")
		w.aapp.WriteFile("line.jsonl", `{"op": "memory add", "input": {"body": "one line for all", "no_layer": true}}`+"\n")
		w.admin.LoreIn(w.aapp, "batch", "apply", "--file", "line.jsonl").Refused(t, "E_INVALID_INPUT", "lore batch apply --file line.jsonl --no-layer")
	})
	s.Step("day1/undo-on-the-branch-takes-them-out-of-the-shared-notes", func() {
		w.admin.LoreIn(w.aapp, "batch", "undo", "--id", batch, "--yes").OK(t)
		w.aapp.Git("switch", "-q", "main")
		w.admin.LoreIn(w.aapp, "memory", "list").OK(t).Never(t, "the staging db is read only", "deploys freeze on fridays")
		w.aapp.Git("switch", "-q", "feat/notes")
		w.admin.LoreIn(w.aapp, "memory", "list").OK(t).Says(t, "the new parser drops tabs").Never(t, "the staging db is read only")
	})
	s.Step("day1/undo-of-a-folders-first-batch-keeps-its-project-row", func() {
		// the first write into a folder makes its project row under the
		// batch; the undo trashed it and every later write there was
		// E_NOT_FOUND (devco:D-1052)
		w.admin.LoreIn(w.home, "store", "folder", "add", "--store", blOrg, "--folder", "scratch").OK(t)
		w.aapp.Git("switch", "-q", "main")
		w.aapp.WriteFile("first.jsonl", `{"op": "memory add", "input": {"to": "`+blOrg+`/scratch", "body": "a first note of scratch"}}`+"\n")
		first := idIn(t, blBatchID, w.admin.LoreIn(w.aapp, "batch", "apply", "--file", "first.jsonl").OK(t))
		w.admin.LoreIn(w.aapp, "batch", "undo", "--id", first, "--yes").OK(t).Says(t, "the folder's project row")
		w.admin.LoreIn(w.aapp, "memory", "add", "--to", blOrg+"/scratch", "--body", "scratch still takes notes").OK(t)
	})
}
