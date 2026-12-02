package batch

import (
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/logic/origin"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
)

// TestSameValuesSetsTheEnvelopeAside pins devco:D-1051 (bug hunt H-314):
// a row last written by another machine or lore version carries that
// writer's `_w` stamp; the undo's put-back stamps its own, so a whole
// document compare never matched the before-image again and a second
// run of the undo called the undo's own put-backs "changed after the
// batch" (E_STALE). Only what a revert writes (fields, metadata) counts.
func TestSameValuesSetsTheEnvelopeAside(t *testing.T) {
	id, err := ids.New[ids.Memory]()
	if err != nil {
		t.Fatal(err)
	}
	stamp := func(v string) map[string]value.Value {
		j, jerr := value.JSONOf([]byte(`{"v":"` + v + `"}`))
		if jerr != nil {
			t.Fatal(jerr)
		}
		return map[string]value.Value{origin.KeyWrite: j}
	}
	text := func(s string) value.Value {
		v, terr := value.TextOf(s)
		if terr != nil {
			t.Fatal(terr)
		}
		return v
	}
	wall := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	before := row.Row{Table: schema.TableMemories, ID: id.Any(), HLC: hlc.HLC{Wall: wall},
		Fields: map[string]value.Value{"body": text("alpha before")}, Reserved: stamp("0.1.77")}
	putBack := before
	putBack.HLC = hlc.HLC{Wall: wall.Add(time.Hour)}
	putBack.Reserved = stamp("0.1.79")
	if !sameValues(putBack, before) {
		t.Errorf("a row put back by another writer (only _w differs) is not the same as its before-image")
	}
	later := putBack
	later.Fields = map[string]value.Value{"body": text("alpha later")}
	if sameValues(later, before) {
		t.Errorf("a row whose body changed is the same as its before-image")
	}
}
