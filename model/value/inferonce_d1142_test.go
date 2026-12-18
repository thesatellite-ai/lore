package value

import (
	"encoding/json"
	"testing"

	"github.com/thesatellite-ai/lore/model/canon"
)

// TestInferInspectedMatchesParseD1142 is devco:D-1142 (bug hunt H-405):
// InferInspected builds a string, number or bool from the parse its
// caller already made instead of parsing the value again; what it builds
// must be what Parse makes of the same bytes, escapes, unicode, invalid
// UTF-8 and every number form included.
func TestInferInspectedMatchesParseD1142(t *testing.T) {
	cases := []struct {
		raw  string
		kind Kind
	}{
		{`"plain widgets"`, KindText},
		{`""`, KindText},
		{`"tab\tquote\" slash\\ \/ \u00e9 \ud83d\ude00 <b>&amp;"`, KindText},
		{"\"caf\xc3\xa9\"", KindText},
		{"\"bad \xff byte\"", KindText},
		{`"\ud800 lone surrogate"`, KindText},
		{`0`, KindNumber}, {`-0`, KindNumber}, {`0.5`, KindNumber}, {`1e5`, KindNumber}, {`-12.50E-3`, KindNumber}, {`123456789012345678901234567890`, KindNumber},
		{`true`, KindBool}, {`false`, KindBool},
	}
	for _, c := range cases {
		p, err := canon.Inspect([]byte(c.raw))
		if err != nil {
			t.Fatalf("inspect %s: %v", c.raw, err)
		}
		got, gerr := InferInspected([]byte(c.raw), p)
		want, werr := Parse(c.kind, []byte(c.raw))
		if (gerr == nil) != (werr == nil) {
			t.Errorf("%s: InferInspected error %v, Parse error %v", c.raw, gerr, werr)
			continue
		}
		if gerr != nil {
			continue
		}
		if got.Kind() != want.Kind() || got.String() != want.String() {
			t.Errorf("%s: InferInspected %v %q, Parse %v %q", c.raw, got.Kind(), got.String(), want.Kind(), want.String())
		}
		gj, _ := json.Marshal(got)
		wj, _ := json.Marshal(want)
		if string(gj) != string(wj) {
			t.Errorf("%s: InferInspected writes %s, Parse %s", c.raw, gj, wj)
		}
	}
}

// TestJSONIsObjectByFirstByteD1142: IsObject reads the first byte of the
// canonical bytes a JSON holds; it answers as a parse would for every
// value a JSON can hold, and the zero JSON is no object.
func TestJSONIsObjectByFirstByteD1142(t *testing.T) {
	if (JSON{}).IsObject() {
		t.Error("the zero JSON is an object")
	}
	for _, raw := range []string{`{}`, ` { "a" : [1, {"b": null}] } `, `[{"a":1}]`, `"{"`, `12`, `null`, `true`, `[]`} {
		j, err := JSONOf([]byte(raw))
		if err != nil {
			t.Fatalf("JSONOf %s: %v", raw, err)
		}
		if want := canon.KindOf([]byte(raw)) == canon.KindObject; j.IsObject() != want {
			t.Errorf("%s: IsObject %v, want %v", raw, j.IsObject(), want)
		}
	}
}
