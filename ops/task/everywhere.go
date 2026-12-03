package task

// everywhere.go — the merge of `lore task list --everywhere`
// (devco:D-1070): the composition root runs the list once per place of
// this machine (the personal store, each org's stores) and gatherList
// makes one list of the answers.

import (
	"slices"

	"github.com/thesatellite-ai/lore/op"
)

// gatherList merges the per-place answers of task list --everywhere: the
// rows in place order (each place in its usual order), a task listed by
// two places once (the first), each row naming its place in --json
// (place) and, where its line had no store label, in text.
func gatherList(parts []op.Placed[ListOut]) ListOut {
	var out ListOut
	seen := map[string]bool{}
	for _, p := range parts {
		if out.Kind == "" {
			out.SchemaVersion, out.Kind = p.Out.SchemaVersion, p.Out.Kind
		}
		if len(out.Columns) == 0 {
			out.Columns = p.Out.Columns
		}
		for _, n := range p.Out.Notes {
			if !slices.Contains(out.Notes, n) {
				out.Notes = append(out.Notes, n)
			}
		}
		for _, b := range p.Out.Data {
			if seen[b.ID] {
				continue
			}
			seen[b.ID] = true
			out.Data = append(out.Data, placed(b, p.Place))
		}
	}
	out.Count = len(out.Data)
	return out
}

// placed is b with its place: the store label its own read gave it
// (<store>/<folder>), else the place it was read in plus its folder.
func placed(b Brief, place string) Brief {
	b.Place = placeOf(b, place)
	if b.Label == "" {
		b.Label = "[" + b.Place + "]"
		b.Line += storeLabel(b.Label)
	}
	return b
}

// placeOf is where b lives: its store label without the brackets when its
// read labelled it, else place/<folder> (place alone at a store's root).
func placeOf(b Brief, place string) string {
	if l := b.Label; len(l) > 2 && l[0] == '[' && l[len(l)-1] == ']' {
		return l[1 : len(l)-1]
	}
	if f := b.Store.Folder; f != "" && f != "." {
		return place + "/" + f
	}
	return place
}
