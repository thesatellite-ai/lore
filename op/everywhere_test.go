package op

import (
	"context"
	"errors"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
)

// everywhereIn is a read input taking --everywhere and --store.
type everywhereIn struct {
	Store  string `json:"store,omitempty" flag:"store"`
	Status string `json:"status,omitempty" flag:"status"`
	EverywhereFlag
}

// everywhereOut is its output: the rows of one place, or of every place.
type everywhereOut struct {
	Rows []string `json:"rows"`
}

// TestEverywherePlaceRunsD1070: --everywhere decodes as asked; one
// place's decoder keeps every other flag, turns --everywhere off and names
// the place's --store; Gather merges the places' typed answers through
// the operation's own merge, and an operation with none refuses
// E_UNSUPPORTED (devco:D-1070).
func TestEverywherePlaceRunsD1070(t *testing.T) {
	t.Parallel()
	run := func(_ context.Context, in everywhereIn) (everywhereOut, error) {
		return everywhereOut{Rows: []string{in.Store + ":" + in.Status}}, nil
	}
	o := Define(Spec{Name: "thing.list", Access: AccessRead}, run).Gathers(func(parts []Placed[everywhereOut]) everywhereOut {
		var out everywhereOut
		for _, p := range parts {
			for _, r := range p.Out.Rows {
				out.Rows = append(out.Rows, p.Place+"="+r)
			}
		}
		return out
	})
	args := ArgsDecoder{Flags: map[string][]string{"everywhere": {"true"}, "status": {"todo"}}}
	in, err := o.Decode(args)
	if err != nil || !in.Everywhere() {
		t.Fatalf("decode --everywhere: everywhere=%v err=%v", in.Everywhere(), err)
	}
	var parts []PlacedResult
	for _, place := range []string{"me", "acme"} {
		store := ""
		if place == "me" {
			store = "me"
		}
		pin, perr := o.Decode(PlaceDecoder{Inner: args, Store: store})
		if perr != nil || pin.Everywhere() {
			t.Fatalf("place %s decode: everywhere=%v err=%v", place, pin.Everywhere(), perr)
		}
		res, ierr := o.Invoke(context.Background(), pin)
		if ierr != nil {
			t.Fatal(ierr)
		}
		parts = append(parts, PlacedResult{Place: place, Result: res})
	}
	merged, err := o.Gather(parts)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := merged.Value().Interface().(everywhereOut)
	if !ok || len(got.Rows) != 2 || got.Rows[0] != "me=me:todo" || got.Rows[1] != "acme=:todo" {
		t.Errorf("gathered = %+v, want me=me:todo then acme=:todo", got)
	}
	plain := Define(Spec{Name: "other.list", Access: AccessRead}, run)
	var le *errs.Error
	if _, err := plain.Gather(parts[:1]); !errors.As(err, &le) || le.Code != errs.Unsupported {
		t.Errorf("Gather without Gathers = %v, want E_UNSUPPORTED", err)
	}
	if _, err := o.Gather([]PlacedResult{{Place: "x", Result: Result{}}}); err == nil {
		t.Error("Gather took a result of no operation")
	}
}
