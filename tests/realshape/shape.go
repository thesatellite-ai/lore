// Package realshape builds team stores of the shapes measured on real
// teams' laptops (devco:D-1124, hunt H-386), so every performance budget
// test runs on a store that has what the real ones have: thousands of rows
// in up to 19 folders, thousands of commits, a few very big commits (up
// to ~5,500 files), open and trashed branch layers and other remote refs,
// a history rewritten once (an epoch that re-signed the agent commits),
// and a clone reached through an access rule.
//
// H-369, H-370, H-374, H-376, H-380 and H-381 each passed a hand-made
// shape here and then missed on a laptop, because the hand-made store
// lacked one of those features. Only the counts of the real stores are
// kept (labels A to D); every name and every word in the generated rows
// is made up.
//
//	store clone lore made (store, org, folders, one seed note each)
//	   ─▶ Plan(shape, base)       how many commits of which size, exact
//	   ─▶ Write / Import          one git fast-import stream: the rows,
//	                              the big commits, agent-signed commits,
//	                              open and trashed layer refs
//	   ─▶ (caller) lore store compact --agent-commits  the epoch rewrite
//	   ─▶ TopUpRefs               the remote's other refs, to the count
//	   ─▶ Measure                 the counts, checked against the shape
//
// The generator needs no lore process per commit: shape A (~10,000
// commits) imports in a few seconds. Cache keeps an imported history per
// generator Version and base, so tests that share a world build it once.
package realshape

import (
	"fmt"
	"slices"
)

// Version is the generator's version: bump it whenever the generated
// history changes, so a cached fixture of an older generator is never
// reused.
const Version = 1

// Shape is the counts of one measured team store.
type Shape struct {
	// Label is the shape's name in test output: A, B, C or D.
	Label string
	// Folders is how many folders of the store hold rows.
	Folders int
	// Rows is how many row files the store's folders hold at the tip.
	Rows int
	// Commits is how many commits the store branch reaches at the tip,
	// the epoch commit of the history rewrite included.
	Commits int
	// RemoteRefs is how many refs the store's remote holds in all
	// (branches, layers, signals, live and archive refs).
	RemoteRefs int
	// LayerRefs is how many of them are branch layers, open and trashed.
	LayerRefs int
	// Biggest is the file counts of the store's biggest commits.
	Biggest []int
}

// The measured shapes (2026-12-17). Every real store was reached through
// an access rule on every remote, its client repos read up to 7 folders
// each, and its history was rewritten once (epoch 1, every agent commit
// re-signed).
var (
	// A is the busiest: many folders, one row per commit, many layers.
	A = Shape{Label: "A", Folders: 19, Rows: 9834, Commits: 9974, RemoteRefs: 231, LayerRefs: 96, Biggest: []int{217, 392, 971}}
	// B is one folder with few, very big commits (a re-signed import).
	B = Shape{Label: "B", Folders: 1, Rows: 7330, Commits: 1993, RemoteRefs: 55, LayerRefs: 43, Biggest: []int{5041, 5045, 5548}}
	// C is a small store of five folders with big commits.
	C = Shape{Label: "C", Folders: 5, Rows: 2048, Commits: 278, RemoteRefs: 48, LayerRefs: 27, Biggest: []int{772, 892, 892}}
	// D is one folder with one big commit and few refs.
	D = Shape{Label: "D", Folders: 1, Rows: 1586, Commits: 550, RemoteRefs: 8, LayerRefs: 3, Biggest: []int{34, 100, 896}}
)

// Shapes is every measured shape, A to D.
func Shapes() []Shape { return []Shape{A, B, C, D} }

// ByLabel is the shape labelled label (A to D).
func ByLabel(label string) (Shape, error) {
	for _, s := range Shapes() {
		if s.Label == label {
			return s, nil
		}
	}
	return Shape{}, fmt.Errorf("realshape: no shape %q (want A, B, C or D)", label)
}

// Validate reports a shape whose counts cannot be built.
func (s Shape) Validate() error {
	switch {
	case s.Folders < 1:
		return fmt.Errorf("realshape: shape %s: %d folders, want at least 1", s.Label, s.Folders)
	case s.Rows < s.Folders:
		return fmt.Errorf("realshape: shape %s: %d rows for %d folders", s.Label, s.Rows, s.Folders)
	case s.Commits < len(s.Biggest)+2:
		return fmt.Errorf("realshape: shape %s: %d commits, too few", s.Label, s.Commits)
	case s.LayerRefs > s.RemoteRefs:
		return fmt.Errorf("realshape: shape %s: %d layer refs of %d remote refs", s.Label, s.LayerRefs, s.RemoteRefs)
	case len(s.Biggest) > 0 && slices.Max(s.Biggest) > s.Rows:
		return fmt.Errorf("realshape: shape %s: a commit of %d files but %d rows", s.Label, slices.Max(s.Biggest), s.Rows)
	}
	return nil
}

// OpenLayers is how many of the shape's layer refs are open (two thirds);
// the rest are trashed.
func (s Shape) OpenLayers() int { return s.LayerRefs * 2 / 3 }

// TrashedLayers is how many of the shape's layer refs are trashed.
func (s Shape) TrashedLayers() int { return s.LayerRefs - s.OpenLayers() }
