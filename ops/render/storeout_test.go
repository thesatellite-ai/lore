package render

import (
	"context"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
)

// TestStoreOutInput pins devco D-1073: `lore render --store <org>/<folder>`
// needs --out (there is no default file outside a repo), takes none of the
// repo render's modes or tool wiring, and --force only with --store; the
// host is never reached on a refusal.
func TestStoreOutInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   RunIn
		want string // "" = accepted
	}{
		{"store and out", RunIn{Store: "acme/infra", Out: "notes.md"}, ""},
		{"store, out and force", RunIn{Store: "acme/infra", Out: "notes.md", Force: true}, ""},
		{"dry run prints, needs no out", RunIn{Store: "acme/infra", DryRun: true}, ""},
		{"no out", RunIn{Store: "acme/infra"}, "needs --out"},
		{"blank out", RunIn{Store: "acme/infra", Out: "  "}, "needs --out"},
		{"force alone", RunIn{Force: true}, "--force works only with --store"},
		{"check", RunIn{Store: "acme/infra", Out: "n.md", Check: true}, "--check does not apply"},
		{"report", RunIn{Store: "acme/infra", Out: "n.md", Report: true}, "--report does not apply"},
		{"trend", RunIn{Store: "acme/infra", Out: "n.md", Trend: true}, "--trend does not apply"},
		{"target", RunIn{Store: "acme/infra", Out: "n.md", Target: []string{"codex"}}, "--target does not apply"},
		{"add target", RunIn{Store: "acme/infra", Out: "n.md", AddTarget: []string{"codex"}}, "--add-target does not apply"},
		{"no pointer", RunIn{Store: "acme/infra", Out: "n.md", NoPointer: true}, "--no-pointer does not apply"},
	} {
		h := &fakeHost{}
		_, err := Run(context.Background(), h, tc.in)
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s: %v", tc.name, err)
			}
			if h.got.Store != tc.in.Store {
				t.Errorf("%s: the host got store %q", tc.name, h.got.Store)
			}
			continue
		}
		if errs.CodeOf(err) != errs.InvalidInput || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want E_INVALID_INPUT %q", tc.name, err, tc.want)
		}
		if e, ok := err.(*errs.Error); !ok || !strings.Contains(e.Hint, "lore render --store <org>/<folder> --out <file>") { //nolint:errorlint // the refusal itself
			t.Errorf("%s: hint does not name the store render: %v", tc.name, err)
		}
		if h.got.Store != "" || h.got.Force {
			t.Errorf("%s: a refused store render reached the host", tc.name)
		}
	}
	if (RunIn{Store: "acme/infra"}).RoutedStore() != "acme/infra" || (RunIn{}).RoutedStore() != "" {
		t.Fatal("RoutedStore must name --store")
	}
}
