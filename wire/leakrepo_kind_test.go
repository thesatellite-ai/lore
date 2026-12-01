package wire

// leakrepo_kind_test.go — devco:D-1049 (bug hunt H-312): a leak refusal
// names the repo by the kind the org resolution gives it. In a personal
// repo of no org it said "with the client repo" and sent a repo row to
// "lore move --to <org>", where there is neither a client nor an org.

import (
	"errors"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/logic/orgconf"
	"github.com/thesatellite-ai/lore/logic/orgresolve"
	"github.com/thesatellite-ai/lore/model/errs"
)

// TestLeakRefusalNamesTheRepoKind: the refusal's first line, the fix of a
// repo row and the history next step follow the repo's kind; only a
// client repo (or no situation: fail closed) names the client and the org.
func TestLeakRefusalNamesTheRepoKind(t *testing.T) {
	t.Parallel()
	const rul = "rul_0d000000000000000000000000000003"
	acme := &orgconf.Org{Name: "acme"}
	text := leakcheck.Finding{Where: "commit docs/a.md", Path: "docs/a.md", Line: 3, Rule: leakcheck.RuleText, RowID: "prm_0b770000000000000000000000000001", Detail: "21 words in a row"}
	row := leakcheck.Finding{Where: "commit .lore/data/rules/" + rul + ".json", Path: ".lore/data/rules/" + rul + ".json", RowID: rul, Detail: "row of an internal note"}
	cases := []struct {
		name          string
		s             *orgcfg.Situation
		must, mustNot []string
		clientHistory bool
	}{
		{"client repo of an org", &orgcfg.Situation{Result: orgresolve.Result{Org: acme, Role: orgresolve.RoleClient}},
			[]string{"would share internal content with the client repo:", "--to <org>"}, []string{"personal"}, true},
		{"no situation fails closed to a client repo", nil,
			[]string{"with the client repo:"}, nil, true},
		{"own repo of an org whose link is unknown", &orgcfg.Situation{Result: orgresolve.Result{Org: acme, Role: orgresolve.RoleOwn, LinkUnknown: true}},
			[]string{"would share internal content with this repo (an own repo of acme):", "--to <org>"}, []string{"client", "personal"}, false},
		{"personal repo of no org", &orgcfg.Situation{Result: orgresolve.Result{Role: orgresolve.RoleNone}},
			[]string{"would share internal content with this repo (a personal repo, no org):", "lore move --id " + rul + " --to <store>"}, []string{"client", "<org>", "the org"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			repo := leakRepoOf(c.s)
			var e *errs.Error
			if err := leakBlockedIn(repo, LeakWhereCommit, []leakcheck.Finding{text, row}, false); !errors.As(err, &e) || e.Code != errs.LeakBlocked {
				t.Fatalf("want E_LEAK_BLOCKED, got %v", err)
			}
			got := e.Message + "\nhint: " + e.Hint
			for _, s := range c.must {
				if !strings.Contains(got, s) {
					t.Errorf("refusal must say %q:\n%s", s, got)
				}
			}
			for _, s := range c.mustNot {
				if strings.Contains(got, s) {
					t.Errorf("refusal must not say %q:\n%s", s, got)
				}
			}
			live := leakFixIn(repo, leakWhereLiveWrite, ".lore/data/rules/"+rul+".json")
			if !strings.Contains(live, "--to "+repo.MoveTo) || (c.s != nil && c.s.Result.Role == orgresolve.RoleNone && strings.Contains(live, "org")) {
				t.Errorf("live-write fix %q does not follow the repo kind", live)
			}
			if w := leakFixIn(repo, leakWhereRepoWrite, ".lore/data/rules/"+rul+".json"); !strings.Contains(w, "Nothing written") || !strings.Contains(w, "--to "+repo.MoveTo) || strings.Contains(w, "live ref") {
				t.Errorf("repo-write fix %q must say nothing was written and name the write's --to", w)
			}
			n := &historyNotes{client: repo == leakRepoClient}
			if h := historyNoteHint(n); strings.Contains(h, "client") != c.clientHistory {
				t.Errorf("history next step names the client = %v, want %v: %s", !c.clientHistory, c.clientHistory, h)
			}
		})
	}
	if h := historyNoteHint(&historyNotes{asClient: true, client: true}); !strings.Contains(h, "the client receives every commit") {
		t.Errorf("--as-client history step must name the client: %s", h)
	}
}

// TestLeakCannotCheckHintNamesNoOrg: the "cannot check" way out is the
// same in every kind of repo, so it names no org and no client.
func TestLeakCannotCheckHintNamesNoOrg(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"org", "client"} {
		if strings.Contains(leakCannotCheckHint, s) {
			t.Errorf("leakCannotCheckHint names %q: %s", s, leakCannotCheckHint)
		}
	}
}
