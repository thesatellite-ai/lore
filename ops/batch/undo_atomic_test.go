package batch_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/internal/opstest"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/ops/batch"
	"github.com/thesatellite-ai/lore/ops/settings"
	"github.com/thesatellite-ai/lore/wire"
)

// TestBatchUndoAsksBeforeWriting pins devco:D-1051 (bug hunt H-314): the
// undo of a batch that both added and edited rows asked its question
// (moving the added rows to the trash) only after it had put the edited
// rows back, so a refused or unanswered question left the edits written
// behind an E_NEEDS_CONFIRM, and the CLI's re-run after "yes" found the
// undo's own put-backs. Now the question comes first, names both parts,
// and nothing is written until it is answered; the answered undo does
// every part, and a second undo has nothing left to do.
func TestBatchUndoAsksBeforeWriting(t *testing.T) {
	h := opstest.New(t)
	h.MustYes(settings.OpMetaAdd, `{"name":"team","type":"text"}`)
	a := h.ID(h.MustYes(memAdd, `{"body":"alpha before"}`))
	b := h.ID(h.MustYes(memAdd, `{"body":"bravo stays"}`))
	c := h.ID(h.MustYes(memAdd, `{"body":"charlie tagged"}`))
	file := applyFile(t,
		`{"op": "memory add", "input": {"body": "delta new"}}`,
		`{"op": "memory add", "input": {"body": "echo new"}}`,
		`{"op": "memory edit", "input": {"id": "`+a+`", "body": "alpha after"}}`,
		`{"op": "memory archive", "input": {"id": "`+b+`"}}`,
		`{"op": "meta set", "input": {"id": "`+c+`", "pair": "team=core"}}`,
	)
	bat := batchOf(t, opstest.Text(h.MustYes(batch.OpApply, `{"file":"`+file+`"}`)))
	priors := filepath.Join(h.Home, filepath.FromSlash(wire.BatchDir))
	before := dirNames(t, priors)

	msg := h.Fails(batch.OpUndo, `{"id":"`+bat+`"}`, errs.NeedsConfirm)
	if !strings.Contains(msg, "puts back the 3 rows it edited and moves the 2 rows it created to the trash") {
		t.Errorf("the question does not name both parts: %q", msg)
	}
	if got := opstest.Text(h.Must(memShow, `{"id":"`+a+`"}`)); !strings.Contains(got, "alpha after") {
		t.Fatalf("an unanswered undo put an edit back: %q", got)
	}
	if got := metaOf(h, c); !strings.Contains(got, "team\tcore") {
		t.Fatalf("an unanswered undo put a metadata value back: %q", got)
	}
	if after := dirNames(t, priors); after != before {
		t.Errorf("an unanswered undo wrote into the batch log:\nbefore %s\nafter  %s", before, after)
	}

	undo := h.MustYes(batch.OpUndo, `{"id":"`+bat+`"}`)
	// the check-only pass before the write records no batch of its own:
	// only the put-backs' batch (itself undoable) gets a before-image file
	if got := strings.Count(dirNames(t, priors), ".prior") - strings.Count(before, ".prior"); got != 1 {
		t.Errorf("the undo left %d new before-image files, want 1 (its own put-backs):\n%s", got, dirNames(t, priors))
	}
	text := opstest.Text(undo)
	if !strings.Contains(text, "moved 2 rows") || !strings.Contains(text, "restored 3 rows") || strings.Contains(text, "skipped") {
		t.Fatalf("answered undo: %q, want 2 added rows trashed and 3 edited rows put back, none skipped", text)
	}
	var out batch.UndoOut
	if err := json.Unmarshal([]byte(h.JSON(undo)), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Reverted) != 3 || len(out.Trashed) != 2 || out.Reverts == "" || out.Into == "" || len(out.Skipped) != 0 {
		t.Errorf("--json envelope %+v", out)
	}
	if got := opstest.Text(h.Must(memShow, `{"id":"`+a+`"}`)); !strings.Contains(got, "alpha before") {
		t.Errorf("undo did not put the edit back: %q", got)
	}
	again := opstest.Text(h.MustYes(batch.OpUndo, `{"id":"`+bat+`"}`))
	if strings.Contains(again, "moved") || strings.Contains(again, "restored") {
		t.Errorf("a second undo wrote again: %q", again)
	}
}

// TestBatchUndoStaleWritesNoPart: a row of the batch edited by someone
// else after it refuses the whole undo, the added rows included
// (devco:D-1051: one atomic step), and says so.
func TestBatchUndoStaleWritesNoPart(t *testing.T) {
	h := opstest.New(t)
	a := h.ID(h.MustYes(memAdd, `{"body":"alpha before"}`))
	file := applyFile(t,
		`{"op": "memory add", "input": {"body": "delta new"}}`,
		`{"op": "memory edit", "input": {"id": "`+a+`", "body": "alpha after"}}`,
	)
	out := opstest.Text(h.MustYes(batch.OpApply, `{"file":"`+file+`"}`))
	h.MustYes("memory.edit", `{"id":"`+a+`","body":"alpha later"}`)
	msg := h.Fails(batch.OpUndo, `{"id":"`+batchOf(t, out)+`"}`, errs.Stale)
	if !strings.Contains(msg, a) || !strings.Contains(msg, "nothing written") {
		t.Errorf("stale refusal %q", msg)
	}
	if list := opstest.Text(h.Must(memList, `{}`)); !strings.Contains(list, "delta new") {
		t.Errorf("a refused undo trashed an added row: %q", list)
	}
	if got := opstest.Text(h.Must(memShow, `{"id":"`+a+`"}`)); !strings.Contains(got, "alpha later") {
		t.Errorf("a refused undo overwrote the later edit: %q", got)
	}
}

// dirNames is the sorted names of the files in dir, one line ("" when
// the folder does not exist).
func dirNames(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return strings.Join(names, " ")
}
