package realshape

import (
	"fmt"
	"slices"
)

// Base is what the store clone holds before the generated history: the
// counts the plan continues from.
type Base struct {
	// Commits is how many commits the store branch reaches now.
	Commits int
	// Rows is how many row files the store's folders hold now.
	Rows int
	// EpochCommits is how many commits the caller's history rewrite adds
	// after the import (lore store compact --agent-commits adds one, its
	// epoch commit); 0 when the caller rewrites nothing.
	EpochCommits int
}

// Kind is what one generated commit does.
type Kind int

// The kinds of generated commits.
const (
	// Add writes new rows (one, or a bulk of many).
	Add Kind = iota
	// Edit changes one row written earlier.
	Edit
	// Big rewrites many existing rows at once: a batch re-signing, the
	// store's biggest commits.
	Big
)

// Step is one generated commit on the store branch.
type Step struct {
	Kind Kind
	// Files is how many row files the commit writes: new rows for Add,
	// 1 for Edit, existing rows rewritten for Big.
	Files int
	// Agent marks a commit signed by an agent ("<person> via <tool>"),
	// which the caller's epoch rewrite re-signs as the person.
	Agent bool
}

// Plan is the generated history of a shape on a base, commit by commit.
type Plan struct {
	Shape Shape
	Base  Base
	Steps []Step
}

// agentEvery is how often a one-row commit is signed by an agent (the
// big commits always are): what older lore versions wrote for an agent.
const agentEvery = 7

// MakePlan is the exact history that brings base to shape: as many
// commits, rows and big commits as the shape counts. Commits are one-row
// adds and edits (rows <= commits) or adds with bulk imports (rows >
// commits, every bulk smaller than the smallest big commit); the big
// commits rewrite existing rows near the end, where enough rows exist.
func MakePlan(s Shape, b Base) (Plan, error) {
	if err := s.Validate(); err != nil {
		return Plan{}, err
	}
	gen := s.Commits - b.Commits - b.EpochCommits
	if gen < len(s.Biggest)+1 {
		return Plan{}, fmt.Errorf("realshape: shape %s: the base already has %d commits (+%d epoch), want fewer than %d", s.Label, b.Commits, b.EpochCommits, s.Commits-len(s.Biggest))
	}
	newRows := s.Rows - b.Rows
	if newRows < 1 {
		return Plan{}, fmt.Errorf("realshape: shape %s: the base already has %d rows, want fewer than %d", s.Label, b.Rows, s.Rows)
	}
	normal := gen - len(s.Biggest)
	sizes, err := addSizes(s, normal, newRows)
	if err != nil {
		return Plan{}, err
	}
	// the big commits sit near the end, one gap apart
	gap := max(1, gen/40)
	bigAt := map[int]int{}
	for k, n := range s.Biggest {
		bigAt[gen-(len(s.Biggest)-k)*gap] = n
	}
	p := Plan{Shape: s, Base: b, Steps: make([]Step, 0, gen)}
	j, live := 0, b.Rows
	for i := range gen {
		if n, ok := bigAt[i]; ok {
			if n > live-b.Rows {
				return Plan{}, fmt.Errorf("realshape: shape %s: a big commit of %d files at commit %d, but only %d generated rows exist", s.Label, n, i, live-b.Rows)
			}
			p.Steps = append(p.Steps, Step{Kind: Big, Files: n, Agent: true})
			continue
		}
		st := Step{Kind: Add, Files: sizes[j], Agent: j%agentEvery == agentEvery-1}
		if st.Files == 0 {
			st.Kind, st.Files = Edit, 1
		}
		live += sizes[j]
		p.Steps = append(p.Steps, st)
		j++
	}
	return p, nil
}

// addSizes is how many new rows each of the normal commits adds (0: the
// commit edits a row instead), summing to rows exactly.
func addSizes(s Shape, normal, rows int) ([]int, error) {
	sizes := make([]int, normal)
	if rows <= normal {
		// rows adds spread evenly over the commits, the first one an add
		for j := range normal {
			if ceilDiv((j+1)*rows, normal) > ceilDiv(j*rows, normal) {
				sizes[j] = 1
			}
		}
		return sizes, nil
	}
	// every commit adds one; the surplus goes in bulk imports, each one
	// smaller than the smallest big commit so the big ones stay the biggest
	limit := 200
	if len(s.Biggest) > 0 {
		limit = slices.Min(s.Biggest) - 1
	}
	surplus := rows - normal
	bulks := max(1, normal/10)
	for ceilDiv(surplus, bulks)+1 > limit && bulks < normal {
		bulks++
	}
	if ceilDiv(surplus, bulks)+1 > limit {
		return nil, fmt.Errorf("realshape: shape %s: %d rows do not fit %d commits below %d files each", s.Label, rows, normal, limit)
	}
	every := normal / bulks
	for j := range normal {
		sizes[j] = 1
	}
	for k := range bulks {
		share := surplus / bulks
		if k < surplus%bulks {
			share++
		}
		sizes[k*every+every/2] += share
	}
	return sizes, nil
}

// ceilDiv is a/b rounded up, for a, b >= 0, b > 0.
func ceilDiv(a, b int) int { return (a + b - 1) / b }

// Totals are a plan's counts: commits, new rows and the file counts of
// its big commits, to check a plan against its shape without git.
func (p Plan) Totals() (commits, rows int, biggest []int) {
	for _, st := range p.Steps {
		switch st.Kind {
		case Add:
			rows += st.Files
		case Big:
			biggest = append(biggest, st.Files)
		}
	}
	return len(p.Steps), rows, biggest
}
