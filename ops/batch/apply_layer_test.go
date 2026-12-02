package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/store"
)

// layerEnv is an Env whose every store write goes to the code branch
// branch's notes ("" for the shared notes), unless the context carries
// --no-layer.
type layerEnv struct{ branch string }

func (layerEnv) BatchEvents(context.Context) ([]Event, error) { return nil, nil }

func (e layerEnv) WriteTarget(ctx context.Context, _ store.Source) (Target, bool) {
	if e.branch == "" || store.NoLayer(ctx) {
		return Target{}, true
	}
	return Target{Layer: e.branch + " notes of app", Branch: e.branch}, true
}

// TestUndoPlaceFollowsTheBatch pins devco:D-1052: a batch whose rows went
// to the shared notes is undone there (--no-layer on the undo's writes)
// from any code branch; a batch that wrote into feat/x's notes is refused
// on another branch, naming the branch to switch to; a batch logged
// before D-1052 (no notes) is undone where the checkout writes.
func TestUndoPlaceFollowsTheBatch(t *testing.T) {
	id, err := ids.New[ids.Batch]()
	if err != nil {
		t.Fatal(err)
	}
	shared := []Event{{Batch: id, Notes: NotesShared}, {Batch: id, Notes: NotesShared}}
	layer := []Event{{Batch: id, Notes: NotesLayer, Branch: "feat/x"}}
	old := []Event{{Batch: id}}
	for _, c := range []struct {
		name    string
		here    string
		evs     []Event
		noLayer bool
		refused string
	}{
		{"shared rows from a branch with a layer", "feat/x", shared, true, ""},
		{"shared rows on main", "", shared, true, ""},
		{"layer rows on their own branch", "feat/x", layer, false, ""},
		{"layer rows on another branch", "feat/y", layer, false, "git switch feat/x, then run: lore batch undo --id " + id.String()},
		{"layer rows on main", "", layer, false, "git switch feat/x"},
		{"a batch logged before D-1052", "feat/x", old, false, ""},
	} {
		ctx, err := ops{env: layerEnv{branch: c.here}}.undoPlace(context.Background(), id, c.evs)
		if c.refused != "" {
			var e *errs.Error
			if !errors.As(err, &e) || e.Code != errs.Refused || !strings.Contains(e.Hint, c.refused) {
				t.Errorf("%s: err %v, want E_REFUSED naming %q", c.name, err, c.refused)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := store.NoLayer(ctx); got != c.noLayer {
			t.Errorf("%s: the undo writes with --no-layer %v, want %v", c.name, got, c.noLayer)
		}
	}
}

// TestApplyTargetLines pins devco:D-1052: the dry run and the apply name
// a code branch's notes as their target with the --no-layer command, and
// the shared notes as such; a store with no branch layers gets no line.
func TestApplyTargetLines(t *testing.T) {
	cmd := "lore batch apply --file notes.jsonl --no-layer"
	dry := ApplyOut{Lines: 2, Stores: []string{"acme"}, DryRun: true, NoLayerCommand: cmd,
		Targets: []Target{{Store: "acme", Layer: "feat/x notes of app", Branch: "feat/x"}}}
	for _, want := range []string{"target: would go to the feat/x notes of app (store acme), a branch layer", "for the shared notes instead run: " + cmd} {
		if !strings.Contains(dry.Text(), want) {
			t.Errorf("dry run lacks %q:\n%s", want, dry.Text())
		}
	}
	done := ApplyOut{Lines: 2, Stores: []string{"acme"}, Batch: "bat_x", Writes: 1, Targets: []Target{{Store: "acme"}}}
	if !strings.Contains(done.Text(), "target: written to the shared notes (store acme)") || strings.Contains(done.Text(), "--no-layer") {
		t.Errorf("a --no-layer apply:\n%s", done.Text())
	}
	if plain := (ApplyOut{Lines: 1, Stores: []string{"repo"}, Batch: "bat_x", Writes: 1}); strings.Contains(plain.Text(), "target:") {
		t.Errorf("a store with no layers got a target line:\n%s", plain.Text())
	}
}

// TestApplierNamesTheLayerBeforeWriting pins devco:D-1052: the first line
// staged for a store whose writes go to a code branch's notes is noted as
// the target and said on stderr before any store write; with --no-layer
// (on the stage's context) the target is the shared notes and nothing is
// said.
func TestApplierNamesTheLayerBeforeWriting(t *testing.T) {
	var said bytes.Buffer
	old := noticeOut
	noticeOut = &said
	defer func() { noticeOut = old }()
	cmd := "lore batch apply --file notes.jsonl --no-layer"
	out := ApplyOut{}
	a := applier{ctx: context.Background(), out: &out, noLayerCmd: cmd, targeter: layerEnv{branch: "feat/x"}}
	a.open()
	a.target([]store.Source{"acme"})
	a.target([]store.Source{"acme"}) // a second line of the same store says nothing more
	if len(out.Targets) != 1 || out.Targets[0].Branch != "feat/x" || out.NoLayerCommand != cmd {
		t.Fatalf("targets %+v, command %q", out.Targets, out.NoLayerCommand)
	}
	if got := said.String(); strings.Count(got, "lore: target: would go to the feat/x notes of app (store acme)") != 1 || !strings.Contains(got, cmd) {
		t.Errorf("stderr before the write: %q", got)
	}
	said.Reset()
	out = ApplyOut{}
	b := applier{ctx: store.WithNoLayer(context.Background()), out: &out, noLayerCmd: cmd, targeter: layerEnv{branch: "feat/x"}}
	b.open()
	b.target([]store.Source{"acme"})
	if len(out.Targets) != 1 || out.Targets[0].Layer != "" || out.NoLayerCommand != "" || said.Len() != 0 {
		t.Errorf("--no-layer: targets %+v, command %q, said %q", out.Targets, out.NoLayerCommand, said.String())
	}
}

// TestApplyLineNoLayerRefused pins devco:D-1052: a line's own "no_layer"
// is refused naming the whole file's --no-layer command (a stage writes
// each store in one place, so it was silently dropped); with the apply's
// --no-layer, or false, it passes.
func TestApplyLineNoLayerRefused(t *testing.T) {
	in := json.RawMessage(`{"body": "x", "no-layer": true}`)
	_, err := inputBody(in, applyLineRule{file: "my notes.jsonl"})
	if err == nil || !strings.Contains(err.Error(), `"no_layer" in a line`) || !strings.Contains(err.Error(), "lore batch apply --file 'my notes.jsonl' --no-layer") {
		t.Fatalf("a line's no_layer: %v", err)
	}
	if _, err = inputBody(in, applyLineRule{file: "n.jsonl", noLayer: true}); err != nil {
		t.Errorf("with the apply's --no-layer: %v", err)
	}
	if _, err = inputBody(json.RawMessage(`{"body": "x", "no_layer": false}`), applyLineRule{file: "n.jsonl"}); err != nil {
		t.Errorf("no_layer false: %v", err)
	}
}
