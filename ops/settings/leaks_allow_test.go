package settings_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/internal/opstest"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/ops/settings"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// TestLeaksAllow (#129, devco:D-906): a text allow is a secret_allows row
// in the note's own store with rule internal-note, the note as row_id and
// the passage's hash (never its text); every refusal names its fix.
func TestLeaksAllow(t *testing.T) {
	t.Parallel()
	h := opstest.New(t)
	const passage = "Your order has been received and a support agent will contact you soon."
	note := h.ID(h.Must("decision.add", `{"title":"Banner wording approved","body":"Approved wording: \"`+passage+`\" Keep it."}`))
	checkRefusals(t, h, []refusal{
		{settings.OpLeaksAllow, `{"note":"` + note + `","phrase":"` + passage + `","reason":"  "}`, errs.InvalidInput, "--reason is required"},
		{settings.OpLeaksAllow, `{"note":"` + note + `","reason":"x"}`, errs.InvalidInput, "one of them"},
		{settings.OpLeaksAllow, `{"note":"` + note + `","phrase":"` + passage + `","match_hash":"7","reason":"x"}`, errs.InvalidInput, "one of them"},
		{settings.OpLeaksAllow, `{"note":"nope","phrase":"` + passage + `","reason":"x"}`, errs.InvalidID, "--note takes the id"},
		{settings.OpLeaksAllow, `{"note":"` + note + `","phrase":"a support agent will contact you","reason":"x"}`, errs.InvalidInput, "only blocks 8 or more"},
		{settings.OpLeaksAllow, `{"note":"` + note + `","phrase":"a support agent will contact you within two business days","reason":"x"}`, errs.InvalidInput, "does not hold that passage"},
		{settings.OpLeaksAllow, `{"note":"` + note + `","match_hash":"sha256:abcdef12","reason":"x"}`, errs.InvalidInput, "not the number a refusal prints"},
	})
	res := h.Must(settings.OpLeaksAllow, `{"note":"`+note+`","phrase":"`+strings.ToUpper(passage)+`","reason":"approved public copy"}`)
	if got := opstest.Text(res); !strings.Contains(got, "may ship anywhere (approved public copy)") {
		t.Errorf("allow text %q", got)
	}
	_, r, err := h.App.Get(context.Background(), engine.Ref{Store: store.SourceRepo, Table: schema.TableSecretAllows, ID: mustID(t, h.ID(res))})
	if err != nil {
		t.Fatal(err)
	}
	if r.Fields["rule_id"].String() != leakcheck.TextAllowRule || r.Fields["row_id"].String() != note {
		t.Errorf("allow row %+v", r.Fields)
	}
	if got, want := r.Fields["match_hash"].String(), leakcheck.PassageHashText(passage); got != strconv.FormatUint(uint64(want), 10) {
		t.Errorf("match_hash %s, want the passage hash %d", got, want)
	}
	for f, v := range r.Fields {
		if strings.Contains(strings.ToLower(v.String()), "support agent") {
			t.Errorf("allow row field %s holds the passage: %s", f, v.String())
		}
	}
}

// TestLeaksAllowRowName (#261, devco:D-1075): `--phrase <the --note id>`
// allows that row id named in a file on purpose (a provenance line): it is
// not refused as "too few words", the note need not quote its own id, and
// the allow stores RowNameHash, the number the refusal prints. A --phrase
// that is another row's id is refused, naming both.
func TestLeaksAllowRowName(t *testing.T) {
	t.Parallel()
	h := opstest.New(t)
	note := h.ID(h.Must("decision.add", `{"title":"Weekly review prompt","body":"Summarise the open pull requests."}`))
	other := h.ID(h.Must("decision.add", `{"title":"Monthly review prompt","body":"Summarise the month."}`))
	checkRefusals(t, h, []refusal{
		{settings.OpLeaksAllow, `{"note":"` + note + `","phrase":"` + other + `","reason":"x"}`, errs.InvalidInput, "is a row id but --note is " + note},
	})
	res := h.Must(settings.OpLeaksAllow, `{"note":"`+note+`","phrase":"`+note+`","reason":"provenance"}`)
	if got := opstest.Text(res); !strings.Contains(got, "the id "+note+" may be named anywhere (provenance)") {
		t.Errorf("allow text %q", got)
	}
	_, r, err := h.App.Get(context.Background(), engine.Ref{Store: store.SourceRepo, Table: schema.TableSecretAllows, ID: mustID(t, h.ID(res))})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := r.Fields["match_hash"].String(), leakcheck.RowNameHash(note); got != strconv.FormatUint(uint64(want), 10) || r.Fields["row_id"].String() != note {
		t.Errorf("allow row %+v, want match_hash %d of row %s", r.Fields, want, note)
	}
}

// TestLeaksAllowRosterAddress (devco:D-1121, hunt H-383): `--phrase
// <address>` allows a roster member's address meant to be in a file (a
// config owner line): it is not refused as "too few words", the allow
// stores EmailHash (case folded), the number the refusal prints, and a
// --note row that does not hold the address is refused.
func TestLeaksAllowRosterAddress(t *testing.T) {
	t.Parallel()
	h := opstest.New(t)
	note := h.ID(h.Must("decision.add", `{"title":"Deploy owner","body":"The deploy owner is ada@acme.example."}`))
	other := h.ID(h.Must("decision.add", `{"title":"Other","body":"Nothing here."}`))
	checkRefusals(t, h, []refusal{
		{settings.OpLeaksAllow, `{"note":"` + other + `","phrase":"ada@acme.example","reason":"x"}`, errs.InvalidInput, "does not hold the address ada@acme.example"},
	})
	res := h.Must(settings.OpLeaksAllow, `{"note":"`+note+`","phrase":"Ada@Acme.example","file":"deploy.yaml","reason":"owner line"}`)
	_, r, err := h.App.Get(context.Background(), engine.Ref{Store: store.SourceRepo, Table: schema.TableSecretAllows, ID: mustID(t, h.ID(res))})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := r.Fields["match_hash"].String(), leakcheck.EmailHash("ada@acme.example"); got != strconv.FormatUint(uint64(want), 10) || r.Fields["row_id"].String() != note || r.Fields["path"].String() != "deploy.yaml" {
		t.Errorf("allow row %+v, want match_hash %d of row %s in deploy.yaml", r.Fields, want, note)
	}
}
