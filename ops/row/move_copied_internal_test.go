package row

import (
	"context"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// copyEnv is a two-store Env for the bulk move's plan: rows per store and
// table, and a count of the whole-table lists and the by-id reads.
type copyEnv struct {
	rows        map[store.Source][]row.Row
	lists, byID int
}

func (e *copyEnv) Get(context.Context, engine.Ref) (store.Source, row.Row, error) {
	return "", row.Row{}, errs.New(errs.NotFound, "no row")
}

func (e *copyEnv) TableSchema(_ context.Context, t row.Table) (schema.TableDef, bool) {
	for _, d := range schema.Builtin() {
		if d.Name == t {
			return d, true
		}
	}
	return schema.TableDef{}, false
}

func (e *copyEnv) Stores() []store.Source { return []store.Source{store.SourceRepo, "notes/shop"} }

func (e *copyEnv) List(_ context.Context, s store.Source, t row.Table) ([]row.Row, error) {
	e.lists++
	var out []row.Row
	for _, r := range e.rows[s] {
		if r.Table == t {
			out = append(out, r)
		}
	}
	return out, nil
}

func (e *copyEnv) ListIDs(_ context.Context, s store.Source, t row.Table, want []ids.AnyID) ([]row.Row, error) {
	e.byID++
	var out []row.Row
	for _, r := range e.rows[s] {
		for _, w := range want {
			if r.Table == t && r.ID == w {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

func (e *copyEnv) AttachedStore(_ context.Context, s store.Source) (store.Source, error) {
	return s, nil
}

func (e *copyEnv) MoveMany(context.Context, []engine.Ref, store.Source, engine.MoveOptions) (engine.MovedMany, error) {
	return engine.MovedMany{}, nil
}

func (e *copyEnv) PlanMove(context.Context, []engine.Ref, store.Source, engine.MoveOptions) (engine.MovedMany, error) {
	return engine.MovedMany{}, nil
}

// TestBulkMovePlanReadsByIDAndFindsCopies pins devco:D-1162 (bug hunt
// H-423). (1) The per-row fix lint and doctor print, `--where id=<id>`,
// reads that one row by id: before, the plan listed every movable table of
// --from (and each list read every attached store's copy of the table),
// ~12 s per row on a big personal store. (2) --copied takes only the rows
// --to holds a live copy of (same id and created_at; another created_at
// is another row, a tombstone in --to is no copy) and counts the ones
// newer in --from, whose text the move writes over --to's copy.
func TestBulkMovePlanReadsByIDAndFindsCopies(t *testing.T) {
	created := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	var actor ids.ID[ids.Actor]
	mem := func() ids.AnyID {
		id, err := ids.New[ids.Memory]()
		if err != nil {
			t.Fatal(err)
		}
		return id.Any()
	}
	mk := func(id ids.AnyID, made, at time.Time, deleted bool) row.Row {
		return row.Row{Table: schema.TableMemories, ID: id, CreatedAt: made, HLC: hlc.Next(hlc.HLC{}, at, actor), Deleted: deleted}
	}
	same, newer, alone, twoRows, gone := mem(), mem(), mem(), mem(), mem()
	env := &copyEnv{rows: map[store.Source][]row.Row{
		store.SourceRepo: {mk(same, created, created, false), mk(newer, created, created.Add(time.Hour), false),
			mk(alone, created, created, false), mk(twoRows, created, created, false), mk(gone, created, created, false)},
		"notes/shop": {mk(same, created, created, false), mk(newer, created, created, false),
			mk(twoRows, created.Add(time.Minute), created, false), mk(gone, created, created, true)},
	}}
	o := ops{env: env}
	ctx := context.Background()

	_, p, err := o.planMany(ctx, MoveIn{To: "notes/shop", BulkFlags: BulkFlags{From: "repo", Where: []string{"id=" + newer.String()}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.hits) != 1 || p.hits[0].Row.ID != newer {
		t.Fatalf("--where id=: hits %+v, want the one row", p.hits)
	}
	if env.lists != 0 {
		t.Fatalf("[devco:D-1162] --where id= listed %d whole table(s); want the row read by id", env.lists)
	}

	env.lists, env.byID = 0, 0
	_, p, err = o.planMany(ctx, MoveIn{To: "notes/shop", BulkFlags: BulkFlags{From: "repo", Copied: true}})
	if err != nil {
		t.Fatal(err)
	}
	got := map[ids.AnyID]bool{}
	for _, h := range p.hits {
		got[h.Row.ID] = true
	}
	if len(got) != 2 || !got[same] || !got[newer] {
		t.Fatalf("[devco:D-1162] --copied hits %v, want only the two copies (%s, %s)", got, same, newer)
	}
	if p.newer != 1 {
		t.Fatalf("[devco:D-1162] --copied counts %d newer in --from, want 1", p.newer)
	}

	if _, berr := (MoveIn{ID: same.String(), To: "me", BulkFlags: BulkFlags{Copied: true}}).bulk(); !errs.Has(berr, errs.InvalidInput) {
		t.Fatalf("--copied without --from: %v, want E_INVALID_INPUT", berr)
	}
}
