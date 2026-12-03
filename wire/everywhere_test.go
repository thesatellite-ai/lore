package wire

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/op"
	opscoord "github.com/thesatellite-ai/lore/ops/coord"
	opssearch "github.com/thesatellite-ai/lore/ops/search"
	opstask "github.com/thesatellite-ai/lore/ops/task"
)

// everywhereBase is a machine with a personal store, two setups of org
// acme, one of org widgets and a disabled one of org gone.
const everywhereBase = `personal:
  store: git@github.com:alice/notes-me.git
orgs:
  - name: acme
    identity: {key: "human:alice@acme.example"}
  - name: widgets
    identity: {key: "human:alice@widgets.example"}
  - name: gone
    identity: {key: "human:alice@gone.example"}
setups:
  - name: personal
    kind: solo
    default: true
    folders: [~/www/alice/**]
  - name: acme-member
    kind: member
    org: acme
    folders: [~/code/acme/**]
  - name: acme-admin
    kind: admin
    org: acme
    folders: [~/admin/acme/**]
  - name: widgets-member
    kind: member
    org: widgets
    folders: [~/code/widgets/**]
  - name: gone-member
    kind: member
    org: gone
    disabled: true
    folders: [~/code/gone/**]
`

// TestEverywherePlacesD1070: --everywhere reads the personal store (for a
// read that can name it) and every enabled org setup, one per org, in a
// stable order; the reads that take it are task list, search and the
// inbox, and a flag naming one place beside it is refused (devco:D-1070).
func TestEverywherePlacesD1070(t *testing.T) {
	t.Parallel()
	home := writeSetupsConfig(t, everywhereBase)
	a := openWith(t, t.TempDir(), Options{Home: home})
	entry := func(name string) op.Entry {
		e, ok := a.Registry().Lookup(name)
		if !ok {
			t.Fatalf("%s is not registered", name)
		}
		return e
	}
	names := func(ps []everywherePlace) []string {
		var out []string
		for _, p := range ps {
			out = append(out, p.name+"|"+p.setup+"|"+p.store)
		}
		return out
	}
	if got, want := names(a.everywherePlaces(background(), entry(opstask.OpList))), []string{"me||me", "acme|acme-admin|", "widgets|widgets-member|"}; !slices.Equal(got, want) {
		t.Errorf("task list places = %q, want %q", got, want)
	}
	if got, want := names(a.everywherePlaces(background(), entry(opscoord.OpInbox))), []string{"acme|acme-admin|", "widgets|widgets-member|"}; !slices.Equal(got, want) {
		t.Errorf("inbox places = %q, want %q (the inbox cannot name the personal store)", got, want)
	}
	for _, name := range []string{opstask.OpList, opssearch.OpRun, opscoord.OpInbox} {
		if !takesEverywhere(entry(name)) || len(everywhereTopFields(entry(name))) != 1 {
			t.Errorf("%s does not take --everywhere with its skipped field", name)
		}
	}
	if takesEverywhere(entry(opstask.OpShow)) {
		t.Error("task show takes --everywhere")
	}
	err := refuseEverywhereNarrowed(background(), entry(opstask.OpList), op.ArgsDecoder{Flags: map[string][]string{"everywhere": {"true"}, "store": {"me"}}})
	var le *errs.Error
	if !errors.As(err, &le) || le.Code != errs.InvalidInput || !strings.Contains(le.Hint, "lore task list --everywhere") {
		t.Errorf("--everywhere --store me = %v, want E_INVALID_INPUT naming lore task list --everywhere", err)
	}
	if err := refuseEverywhereNarrowed(op.WithSetup(background(), "acme-admin"), entry(opstask.OpList), op.ArgsDecoder{Flags: map[string][]string{"everywhere": {"true"}}}); err == nil {
		t.Error("--everywhere --setup acme-admin was not refused")
	}
}

// TestSkippedLinesNameThePlaceD1070: a place that could not be read is
// named with its setup and why, in text and in --json's skipped list.
func TestSkippedLinesNameThePlaceD1070(t *testing.T) {
	t.Parallel()
	s := skippedOf(everywherePlace{name: "widgets", setup: "widgets-member"}, errs.New(errs.StoreUnreachable, "store widgets/org could not be opened"))
	if s.Code != string(errs.StoreUnreachable) || s.Why != "store widgets/org could not be opened" {
		t.Errorf("skipped = %+v", s)
	}
	if got := skippedLines([]everywhereSkipped{s}); got != "skipped widgets (setup widgets-member): store widgets/org could not be opened\n" {
		t.Errorf("skipped line = %q", got)
	}
	me := skippedOf(everywherePlace{name: "me", store: "me"}, errors.New("boom"))
	if got := skippedSummary([]everywhereSkipped{me}); got != "me (your personal store): boom" {
		t.Errorf("summary = %q", got)
	}
}
