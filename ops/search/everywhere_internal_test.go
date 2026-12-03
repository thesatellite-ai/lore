package search

import (
	"testing"

	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/store"
)

// TestGatherRunOrdersAcrossPlacesD1070: the merge of search --everywhere
// ranks current hits by score across places, keeps a comment under its
// row, puts history and trash after, names each hit's place, lists a row
// once and cuts to --limit saying more match (devco:D-1070).
func TestGatherRunOrdersAcrossPlacesD1070(t *testing.T) {
	t.Parallel()
	got := gatherRun([]op.Placed[RunOut]{
		{Place: "me", Out: RunOut{Kind: "search.global", limit: 4, Data: RunData{Query: "deploy", Hits: []Hit{
			{ID: "mem_low", Score: 1},
			{ID: "cmt_on_low", Score: 9, CommentOn: CommentOn{ID: "mem_low"}},
			{ID: "mem_old", Score: 8, History: "superseded by mem_low"},
		}}}},
		{Place: "acme", Out: RunOut{limit: 4, Data: RunData{Hits: []Hit{
			{ID: "rul_top", Score: 5, Source: store.SourceRef{Store: "acme", Folder: "org"}},
			{ID: "mem_low", Score: 1},
			{ID: "rul_gone", Score: 7, InTrash: true, Source: store.SourceRef{Store: "acme", Folder: "org"}},
		}}}},
	})
	var order []string
	for _, h := range got.Data.Hits {
		order = append(order, h.ID+"@"+h.Place)
	}
	want := []string{"rul_top@acme/org", "mem_low@me", "cmt_on_low@me", "mem_old@me"}
	if len(order) != len(want) {
		t.Fatalf("hits = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("hits = %v, want %v", order, want)
		}
	}
	if !got.Data.More || got.Count != 4 || got.Data.Query != "deploy" {
		t.Errorf("more=%v count=%d query=%q, want a cut list of 4 for deploy", got.Data.More, got.Count, got.Data.Query)
	}
	if got.Data.Hits[1].Source.Store != "me" {
		t.Errorf("a hit of the place's own store has no store label: %+v", got.Data.Hits[1].Source)
	}
}
