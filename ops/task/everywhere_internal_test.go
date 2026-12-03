package task

import (
	"testing"

	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/store"
)

// TestGatherListPlacesD1070: the merge of task list --everywhere keeps
// each place's rows in place order, lists a task two places hold once,
// names every row's place (its store label, else the place and folder)
// and labels a line that had no label (devco:D-1070).
func TestGatherListPlacesD1070(t *testing.T) {
	t.Parallel()
	got := gatherList([]op.Placed[ListOut]{
		{Place: "me", Out: ListOut{SchemaVersion: 1, Kind: "task.list", Data: []Brief{
			{ID: "tsk_a", Line: "○ tsk_a book the dentist", Store: store.SourceRef{Store: "me", Folder: "notes"}},
		}, Notes: []string{"2 proposed tasks hidden"}}},
		{Place: "acme", Out: ListOut{Data: []Brief{
			{ID: "tsk_b", Line: "○ tsk_b renew the cert  [acme/org]", Label: "[acme/org]"},
			{ID: "tsk_a", Line: "○ tsk_a book the dentist"},
		}, Notes: []string{"2 proposed tasks hidden"}}},
	})
	if got.Count != 2 || len(got.Data) != 2 || got.Kind != "task.list" {
		t.Fatalf("gathered %d rows (count %d, kind %q), want 2 once each", len(got.Data), got.Count, got.Kind)
	}
	if got.Data[0].Place != "me/notes" || got.Data[0].Line != "○ tsk_a book the dentist  [me/notes]" {
		t.Errorf("personal row = place %q line %q, want me/notes labelled", got.Data[0].Place, got.Data[0].Line)
	}
	if got.Data[1].Place != "acme/org" || got.Data[1].Line != "○ tsk_b renew the cert  [acme/org]" {
		t.Errorf("org row = place %q line %q, want its own label kept", got.Data[1].Place, got.Data[1].Line)
	}
	if len(got.Notes) != 1 {
		t.Errorf("notes = %q, want one copy", got.Notes)
	}
}
