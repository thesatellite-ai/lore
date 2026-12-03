package search

// everywhere.go — the merge of `lore search --everywhere`
// (devco:D-1070): the composition root runs the search once per place of
// this machine (the personal store, each org's stores) and gatherRun
// makes one answer of them.

import (
	"slices"

	"github.com/thesatellite-ai/lore/op"
)

// placeHits is a hit with the comment hits listed under it (a comment is
// never separated from its row, D-942).
type placeHits []Hit

// tier orders groups as one search does: current rows, then history, then
// the trash tail.
func (g placeHits) tier() int {
	switch h := g[0]; {
	case h.InTrash:
		return 2
	case h.History != "":
		return 1
	}
	return 0
}

// gatherRun merges the per-place answers of search --everywhere: every
// hit once (by id, the first place's), each naming its place, ordered by
// tier then score across places (each row keeps the comments listed under
// it), cut to the largest --limit any place ran with.
func gatherRun(parts []op.Placed[RunOut]) RunOut {
	var out RunOut
	var groups []placeHits
	seen := map[string]bool{}
	for _, p := range parts {
		if out.Kind == "" {
			out.SchemaVersion, out.Kind, out.Data.Query = p.Out.SchemaVersion, p.Out.Kind, p.Out.Data.Query
			out.fullTop = p.Out.fullTop
		}
		out.limit = max(out.limit, p.Out.limit)
		out.matched = max(out.matched, p.Out.matched)
		out.fullCapped += p.Out.fullCapped
		out.Data.More = out.Data.More || p.Out.Data.More
		for _, h := range p.Out.Data.Hits {
			if seen[h.ID] {
				continue
			}
			seen[h.ID] = true
			h = placedHit(h, p.Place)
			if h.CommentOn.ID != "" && len(groups) > 0 {
				groups[len(groups)-1] = append(groups[len(groups)-1], h)
				continue
			}
			groups = append(groups, placeHits{h})
		}
	}
	slices.SortStableFunc(groups, func(x, y placeHits) int {
		if tx, ty := x.tier(), y.tier(); tx != ty {
			return tx - ty
		}
		switch {
		case x[0].Score > y[0].Score:
			return -1
		case x[0].Score < y[0].Score:
			return 1
		}
		return 0
	})
	for _, g := range groups {
		if out.limit > 0 && len(out.Data.Hits) >= out.limit {
			out.Data.More = true
			break
		}
		out.Data.Hits = append(out.Data.Hits, g...)
	}
	if out.Data.Hits == nil {
		out.Data.Hits = []Hit{}
	}
	if out.Data.External == nil {
		out.Data.External = []Hit{}
	}
	out.Data.Count = len(out.Data.Hits)
	out.Count = out.Data.Count
	return out
}

// placedHit is h with its place: its store and folder when its search
// named them, else the place it was found in plus its folder; a hit of
// the place's own store gets the place as its store, so its line is
// labelled like every other.
func placedHit(h Hit, place string) Hit {
	if h.Source.Store == "" {
		h.Source.Store = place
	}
	h.Place = h.Source.Store
	if f := h.Source.Folder; f != "" && f != "." {
		h.Place += "/" + f
	}
	return h
}
