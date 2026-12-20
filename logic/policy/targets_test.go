package policy

import (
	"slices"
	"testing"

	"github.com/thesatellite-ai/lore/model/value"
)

// TestContextTargets (Q-R2-3): no row means "not set" (the caller falls
// back to pointer-file detection); a repo row is the answer; a team level
// adds to it (set union, lower levels only add); an empty list counts as
// not set; a non-list value fails closed like every malformed policy row.
func TestContextTargets(t *testing.T) {
	t.Parallel()
	empty, err := value.ListOf(value.KindText)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		entries []Entry
		want    []string
		ok      bool
	}{
		{"no rows", nil, nil, false},
		{"repo row", []Entry{{Level: LevelRepo, Key: KeyContextTargets, Value: list("cursor", "codex"), Source: src(1)}},
			[]string{"codex", "cursor"}, true},
		{"folder adds", []Entry{
			{Level: LevelRepo, Key: KeyContextTargets, Value: list("codex"), Source: src(1)},
			{Level: LevelFolder, Key: KeyContextTargets, Value: list("claude_code", "codex"), Source: src(2)},
		}, []string{"claude_code", "codex"}, true},
		{"empty list", []Entry{{Level: LevelRepo, Key: KeyContextTargets, Value: empty, Source: src(1)}}, nil, false},
	}
	for _, c := range cases {
		set, rerr := Resolve(c.entries)
		if rerr != nil {
			t.Fatalf("%s: %v", c.name, rerr)
		}
		got, ok := set.ContextTargets()
		if ok != c.ok || !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v %v, want %v %v", c.name, got, ok, c.want, c.ok)
		}
	}
	if _, rerr := Resolve([]Entry{{Level: LevelRepo, Key: KeyContextTargets, Value: value.BoolOf(true), Source: src(1)}}); rerr == nil {
		t.Error("a non-list context.targets row resolved; want E_CONFIG_INVALID")
	}
}

// TestShapesCommittedRenderD1175 (devco:D-1175): the keys render reads
// from the repo's own rows in a repo with committed rendered files are
// the ones that choose or cut those files; the private render's budget,
// the hook keys and context.dir_files (per client org, CQ10) are not.
func TestShapesCommittedRenderD1175(t *testing.T) {
	t.Parallel()
	for _, k := range []Key{KeyContextTargets, KeyContextProfiles, KeyContextBudgetCodex, KeyContextBudgetDefault, KeyContextBudgetPathFile, KeyContextFullFile, KeyContextBudgetDir} {
		if !ShapesCommittedRender(k) {
			t.Errorf("%s shapes the committed render", k)
		}
	}
	for _, k := range []Key{KeyContextBudgetInternal, KeyContextAgentHooks, KeyContextPromptSearch, KeyContextHookCap, KeyContextDirFiles, KeyOnDetect} {
		if ShapesCommittedRender(k) {
			t.Errorf("%s does not shape the committed render", k)
		}
	}
	for k := range committedRenderKeys {
		if _, ok := Lookup(k); !ok {
			t.Errorf("%s is not a policy key", k)
		}
	}
}
