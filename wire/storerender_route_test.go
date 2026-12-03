package wire

import (
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/op"
	opsrender "github.com/thesatellite-ai/lore/ops/render"
)

// TestStoreRenderRouted pins devco D-1073: `lore render --store
// <org>/<folder>` (a Local op) is routed to the store-only open of the
// store it names, from any folder; a plain render and `--store repo` keep
// the repo's own path.
func TestStoreRenderRouted(t *testing.T) {
	t.Parallel()
	a, err := New(Options{RepoDir: t.TempDir(), Home: t.TempDir(), FlagActor: testEmail, Wall: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	e, ok := a.Registry().Lookup(opsrender.OpRun)
	if !ok {
		t.Fatalf("%s is not in the registry", opsrender.OpRun)
	}
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"store":"acme/infra","out":"notes.md"}`, true},
		{`{"store":"acme","out":"notes.md"}`, true},
		{`{"store":"me","out":"notes.md"}`, true},
		{`{"out":"notes.md"}`, false},
		{`{}`, false},
		{`{"store":"repo","out":"notes.md"}`, false},
	} {
		d := op.JSONDecoder{Body: []byte(tc.body)}
		if got := storeRender(e, d); got != tc.want {
			t.Errorf("storeRender(%s) = %v, want %v", tc.body, got, tc.want)
		}
		if got := storeRoutedLocal(e, d); got != tc.want {
			t.Errorf("storeRoutedLocal(%s) = %v, want %v", tc.body, got, tc.want)
		}
	}
}
