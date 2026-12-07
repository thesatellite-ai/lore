package wire

import (
	"testing"

	"github.com/thesatellite-ai/lore/op"
	opssettings "github.com/thesatellite-ai/lore/ops/settings"
)

// TestLeaksAllowNoteIsFoundByID (#265, devco:D-1077): the note `lore leaks
// allow --note <id>` names goes through the by-id folder lookup
// (idfolder.go), as `lore show --id <id>` does, so a note in a folder of the
// org's stores this repo does not attach (one the leak guard indexed and
// named) is found instead of answering E_NOT_FOUND "no row". The lookup
// reads the op's first positional field, so --note must be that field,
// whether given as a flag or in --json.
func TestLeaksAllowNoteIsFoundByID(t *testing.T) {
	t.Parallel()
	a := openWith(t, gitRepo(t), Options{})
	e, ok := a.Registry().Lookup(opssettings.OpLeaksAllow)
	if !ok {
		t.Fatalf("no op %s", opssettings.OpLeaksAllow)
	}
	const id = "dec_019a0000000070008000000000000001"
	for name, d := range map[string]op.Decoder{
		"flag": op.ArgsDecoder{Flags: map[string][]string{"note": {id}, "match-hash": {"42"}, "reason": {"public"}}},
		"json": op.JSONDecoder{Body: []byte(`{"note":"` + id + `","match_hash":"42","reason":"public"}`)},
	} {
		if got := idArg(e, d); got != id {
			t.Errorf("%s: idArg = %q, want %q: the by-id lookup never looks for the note", name, got, id)
		}
	}
	// --from-refusal names no note: nothing for the by-id lookup
	if got := idArg(e, op.JSONDecoder{Body: []byte(`{"from_refusal":true,"reason":"public"}`)}); got != "" {
		t.Errorf("--from-refusal: idArg = %q, want none", got)
	}
}
