package row

import (
	"testing"

	"github.com/thesatellite-ai/lore/model/value"
)

// noteDoc is a note's row file as lore writes it: the envelope, the
// origin object, audit fields and a few text, number and id fields.
const noteDoc = `{
  "_hlc": "2026-01-05T09:00:00.000Z/0002/act_3f9e71bf61ae787fb2288f407a1dd966",
  "_o": {"cmd": "memory add", "folder": "prj_5d825463fa1b7b68b68b9aed6f9f879b", "git": {"branch": "main", "commit": "07a1ee951dfdcbfba6df6cc99fedb19373c4a8bf", "state": "branch"}, "store": "sto_01a2884a7e797c3080227f2e84ed97c3"},
  "_table": "memories",
  "_v": 2,
  "_w": {"m": "mch_fac0df3a618f3d99d93273abc59a9ece0b7cedbb24ea7cd8e8af24a257cfe1bc", "v": "dev"},
  "body": "the widgets worker of demo-app retries the export queue é \"twice\"\nagain",
  "created_at": "2026-01-05T09:00:00.000000000Z",
  "created_by": "act_3f9e71bf61ae787fb2288f407a1dd966",
  "id": "mem_01a2884a828e70f0aa9d000000100000",
  "kind": "retrieved",
  "project_id": "prj_5d825463fa1b7b68b68b9aed6f9f879b",
  "source_kind": "manual",
  "trust_score": 0.5,
  "pinned": false,
  "tx_at": "2026-01-05T09:00:00.000000000Z",
  "updated_at": "2026-01-05T09:00:00.000000000Z",
  "updated_by": "act_3f9e71bf61ae787fb2288f407a1dd966"
}`

// decodeAllocsMax is the allocation budget of one decode of noteDoc: 147
// since devco:D-1142, 545 before (every field parsed three times, each
// parse through encoding/json's tokenizer).
const decodeAllocsMax = 250

// TestRowDecodeParsesOnceD1142 is devco:D-1142 (bug hunt H-405): a row
// decode parsed each document once to split it into members, then parsed
// every string field again twice (value.Parse's kind check, then
// json.Unmarshal), every number twice more and the origin object twice
// more (JSONOf, then IsObject), each parse through encoding/json's
// tokenizer: ~1 s of the 1.8 s CPU of a cold commit check that decodes
// the ~10,000 row files of a team store. The fields are now built from
// one parse by canon's byte scanner; the row is the same.
func TestRowDecodeParsesOnceD1142(t *testing.T) {
	doc := []byte(noteDoc)
	r, err := decode(doc)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := r.Fields["body"].String(); got != "the widgets worker of demo-app retries the export queue é \"twice\"\nagain" {
		t.Errorf("body = %q", got)
	}
	if n, ok := r.Fields["trust_score"].(value.Number); !ok || n.String() != "0.5" {
		t.Errorf("trust_score = %#v, want the number 0.5", r.Fields["trust_score"])
	}
	if b, ok := r.Fields["pinned"].(value.Bool); !ok || b.Bool() {
		t.Errorf("pinned = %#v, want the bool false", r.Fields["pinned"])
	}
	if !r.Origin.IsObject() || r.Table != "memories" || r.ID.String() != "mem_01a2884a828e70f0aa9d000000100000" || r.CreatedBy.IsZero() || r.UpdatedAt.IsZero() {
		t.Errorf("envelope not read: table %q id %q origin %q created_by %v updated_at %v", r.Table, r.ID, r.Origin, r.CreatedBy, r.UpdatedAt)
	}
	// the row writes back to the same canonical document
	again, err := Encode(r)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	r2, err := decode(again)
	if err != nil {
		t.Fatalf("decode the encoded row: %v", err)
	}
	if again2, _ := Encode(r2); string(again2) != string(again) {
		t.Errorf("decode -> encode is not stable:\n%s\n%s", again, again2)
	}
	if n := testing.AllocsPerRun(50, func() { _, _ = decode(doc) }); n > decodeAllocsMax {
		t.Errorf("one decode of a note allocated %.0f times, want at most %d: a field is parsed again", n, decodeAllocsMax)
	}
}

// TestRowDecodeRefusesNonStringEnvelopeD1142: an envelope field that must
// be a string and is not (a number, null, an object) is still refused,
// now that its text comes from the parse.
func TestRowDecodeRefusesNonStringEnvelopeD1142(t *testing.T) {
	for _, bad := range []string{`12`, `null`, `{"a":"b"}`, `["x"]`, `true`} {
		doc := `{"_v":2,"_table":"tasks","id":` + bad + `,"_hlc":"2026-11-13T19:00:00.000Z/0000/","title":"t"}`
		if _, err := decode([]byte(doc)); err == nil {
			t.Errorf("an id of %s decoded", bad)
		}
		doc = `{"_v":2,"_table":"tasks","id":"tsk_01a1d66426e8785789706d23b90e8c48","_hlc":"2026-11-13T19:00:00.000Z/0000/","created_by":` + bad + `,"title":"t"}`
		if _, err := decode([]byte(doc)); err == nil {
			t.Errorf("a created_by of %s decoded", bad)
		}
	}
	for _, bad := range []string{`"x"`, `12`, `["a"]`, `null`} {
		doc := `{"_v":2,"_table":"tasks","id":"tsk_01a1d66426e8785789706d23b90e8c48","_hlc":"2026-11-13T19:00:00.000Z/0000/","_o":` + bad + `,"title":"t"}`
		if _, err := decode([]byte(doc)); err == nil {
			t.Errorf("an _o of %s decoded", bad)
		}
	}
}
