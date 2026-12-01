package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// bodyGuard refuses every row whose body holds "admin only", and records
// the bodies it was asked about.
type bodyGuard struct{ asked []string }

func (g *bodyGuard) GuardWrite(_ context.Context, _ store.Source, writes []GuardedWrite) error {
	cause := &GuardRefused{Ask: "an admin of acme"}
	for _, w := range writes {
		b := ""
		if v, ok := w.After.Fields["body"]; ok && v != nil {
			b = v.String()
		}
		g.asked = append(g.asked, b)
		if strings.Contains(b, "admin only") {
			cause.Rows = append(cause.Rows, RefusedRow{ID: w.After.ID.String(), Why: "admin only"})
		}
	}
	if len(cause.Rows) == 0 {
		return nil
	}
	e := errs.New(errs.Refused, "only an admin may")
	e.Cause = cause
	return e
}

// TestStagedDryRunRunsTheWriteGuard (devco:D-1038): the role check a
// stage's Commit makes runs in a dry run too. A check-only stage is
// discarded, never committed, so before the fix its writes never reached
// the guard: `lore batch apply --dry-run` (and every dry run that stages)
// passed where the write is refused. A real stage is judged line by line
// with GuardStagedSince, only the rows staged after the mark, and nothing
// is written until Commit.
func TestStagedDryRunRunsTheWriteGuard(t *testing.T) {
	t.Parallel()
	f := setup(t)
	g := &bodyGuard{}
	f.eng.SetWriteGuard(g)
	bg := context.Background()
	note := f.memFields
	refused := func(what string, err error) {
		t.Helper()
		var gr *GuardRefused
		if !errs.Has(err, errs.Refused) || !errors.As(err, &gr) || len(gr.Rows) != 1 {
			t.Fatalf("%s: %v, want E_REFUSED with one refused row", what, err)
		}
	}

	// the direct write and its check-only twin
	_, err := f.eng.Create(bg, store.SourceRepo, schema.TableMemories, note("admin only: direct"))
	refused("direct write", err)
	_, err = f.eng.Create(WithCheckOnly(bg), store.SourceRepo, schema.TableMemories, note("admin only: check-only"))
	refused("check-only write", err)

	// a check-only stage: refused at the write, as its Commit would be
	dry := Staging(WithCheckOnly(bg))
	if _, err = f.eng.Create(dry, store.SourceRepo, schema.TableMemories, note("a member's rule")); err != nil {
		t.Fatal(err)
	}
	_, err = f.eng.Create(dry, store.SourceRepo, schema.TableMemories, note("admin only: dry stage"))
	refused("check-only stage", err)
	Discard(dry)

	// a real stage: GuardStagedSince judges only what came after the mark
	real := Staging(bg)
	if _, err = f.eng.Create(real, store.SourceRepo, schema.TableMemories, note("staged first")); err != nil {
		t.Fatal(err)
	}
	mark := MarkStage(real)
	if _, err = f.eng.Create(real, store.SourceRepo, schema.TableMemories, note("admin only: staged")); err != nil {
		t.Fatalf("a real stage takes the row and judges it later: %v", err)
	}
	g.asked = nil
	refused("GuardStagedSince", GuardStagedSince(real, mark))
	if len(g.asked) != 1 || g.asked[0] != "admin only: staged" {
		t.Errorf("GuardStagedSince asked about %q, want only the row after the mark", g.asked)
	}
	if err = GuardStagedSince(real, MarkStage(real)); err != nil {
		t.Errorf("nothing after the mark: %v", err)
	}
	_, err = Commit(real)
	refused("Commit", err)
	rows, err := f.eng.List(bg, store.SourceRepo, schema.TableMemories)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Errorf("refused writes stored %d memory row(s)", len(rows))
	}
}
