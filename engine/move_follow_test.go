package engine

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// followWorld is a bulk world with one note whose key-shaped value was
// approved (--not-a-secret: its allow rows sit beside it), a comment on
// it, a file allow that names it (it approves a repo file, not the note)
// and a second note with its own allow, which stays.
type followWorld struct {
	*bulkWorld
	note, other   Ref
	noteAllows    []ids.AnyID
	fileAllow     ids.AnyID
	otherAllow    ids.AnyID
	comment       Ref
	commentAllows []ids.AnyID
}

func newFollowWorld(t *testing.T) *followWorld {
	t.Helper()
	w := &followWorld{bulkWorld: newBulkWorld(t)}
	ctx := context.Background()
	yes := context.WithValue(ctx, callKey{}, call{op: "memory.add", caller: op.Caller{Yes: true, Secret: op.SecretChoice{NotASecret: true, Reason: "a made-up fixture"}}})
	got, err := w.eng.Create(yes, bulkSrc, schema.TableMemories, map[string]value.Value{
		"project_id": txt(w.prj.String()), "kind": txt(schema.MemoryKindCore), "body": txt("staging key " + fakeKey), "source_kind": txt("manual"),
	})
	if err != nil {
		t.Fatal(err)
	}
	w.note = Ref{Store: bulkSrc, Table: schema.TableMemories, ID: got.Row.ID}
	w.other = w.mem(t, "a note that stays")
	cm, err := w.eng.Create(yes, bulkSrc, schema.TableComments, map[string]value.Value{
		schema.FieldEntityTable: txt(string(schema.TableMemories)), schema.FieldEntityID: mustRef(t, w.note.ID), "body": txt("from the runbook: " + fakeKey),
	})
	if err != nil {
		t.Fatal(err)
	}
	w.comment = Ref{Store: bulkSrc, Table: schema.TableComments, ID: cm.Row.ID}
	allow := func(owner ids.AnyID, path string) ids.AnyID {
		t.Helper()
		f := map[string]value.Value{allowRowID: mustRef(t, owner), allowField: txt("body"), allowRule: txt(awsRule), allowHash: value.Int(7), allowReason: txt("made up")}
		if path != "" {
			f[allowPath], f[allowField] = txt(path), txt("file")
		}
		a, err := w.eng.Create(ctx, bulkSrc, schema.TableSecretAllows, f)
		if err != nil {
			t.Fatal(err)
		}
		return a.Row.ID
	}
	w.fileAllow = allow(w.note.ID, "docs/setup.md")
	w.otherAllow = allow(w.other.ID, "")
	rs, err := w.eng.List(ctx, bulkSrc, schema.TableSecretAllows)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		switch {
		case r.ID == w.fileAllow || r.ID == w.otherAllow:
		case fieldString(r, allowRowID) == w.note.ID.String():
			w.noteAllows = append(w.noteAllows, r.ID)
		case fieldString(r, allowRowID) == w.comment.ID.String():
			w.commentAllows = append(w.commentAllows, r.ID)
		}
	}
	if len(w.noteAllows) == 0 || len(w.commentAllows) == 0 {
		t.Fatalf("setup: --not-a-secret wrote no allow rows (note %v, comment %v)", w.noteAllows, w.commentAllows)
	}
	return w
}

// at reports whether store n holds the row id of table live.
func (w *followWorld) at(t *testing.T, n store.Source, table row.Table, id ids.AnyID) bool {
	t.Helper()
	return w.liveIn(t, n, Ref{Store: n, Table: table, ID: id})
}

// checkFollowed asserts the rows that belong to the note moved to to with
// it (same ids, gone from the old place) and the others stayed.
func (w *followWorld) checkFollowed(t *testing.T, to store.Source, comment bool) {
	t.Helper()
	for _, id := range append(append([]ids.AnyID{}, w.noteAllows...), w.commentAllows...) {
		if !comment && slices.Contains(w.commentAllows, id) {
			continue
		}
		if !w.at(t, to, schema.TableSecretAllows, id) || w.at(t, bulkSrc, schema.TableSecretAllows, id) {
			t.Errorf("allow %s of the moved rows: live in %s %v, still live in the old place %v (want moved)", id, to,
				w.at(t, to, schema.TableSecretAllows, id), w.at(t, bulkSrc, schema.TableSecretAllows, id))
		}
	}
	if got := w.at(t, to, schema.TableComments, w.comment.ID); got != comment {
		t.Errorf("comment on the note live in %s: %v, want %v", to, got, comment)
	}
	if got := w.at(t, bulkSrc, schema.TableComments, w.comment.ID); got == comment {
		t.Errorf("comment on the note still live in the old place: %v, want %v", got, !comment)
	}
	for name, id := range map[string]ids.AnyID{"the file allow": w.fileAllow, "the kept note's allow": w.otherAllow} {
		if !w.at(t, bulkSrc, schema.TableSecretAllows, id) || w.at(t, to, schema.TableSecretAllows, id) {
			t.Errorf("%s %s left the old place (it does not belong to the moved note)", name, id)
		}
	}
}

// warned reports whether ws holds a line of code containing want.
func warned(ws []Warning, code WarnCode, want string) bool {
	for _, w := range ws {
		if w.Code == code && strings.Contains(w.Message, want) {
			return true
		}
	}
	return false
}

// TestMoveCarriesTheRowsThatBelongToIt (devco:D-1161, hunt H-422): a note
// approved with --not-a-secret moved to another place took its secret
// allows nowhere: they stayed in the old folder, approving a row it no
// longer held, and the new place had none. Its comments stayed too. Now
// the rows that exist for a moved row (allows, comments, and the comment's
// own allows) move with it, keeping their ids, in a one-row move and in a
// bulk move (one write at the target, one at the source); a file allow
// and another row's allow stay. Into a client repo only the allows follow
// and the move says what stayed.
func TestMoveCarriesTheRowsThatBelongToIt(t *testing.T) {
	t.Parallel()
	ctx := context.WithValue(context.Background(), callKey{}, call{op: "row.move"})

	t.Run("one row", func(t *testing.T) {
		t.Parallel()
		w := newFollowWorld(t)
		got, err := w.eng.MoveWith(ctx, Ref{Table: schema.TableMemories, ID: w.note.ID}, bulkDst, MoveOptions{})
		if err != nil {
			t.Fatal(err)
		}
		w.checkFollowed(t, bulkDst, true)
		if !warned(got.Warnings, WarnFollowersMoved, "secret allow") || !warned(got.Warnings, WarnFollowersMoved, "1 comment") {
			t.Errorf("the move does not say what moved with the note: %+v", got.Warnings)
		}
		for _, c := range got.Also {
			if c.Row.ID == w.comment.ID {
				return
			}
		}
		t.Errorf("the moved comment is not in Also: %+v", got.Also)
	})

	t.Run("bulk", func(t *testing.T) {
		t.Parallel()
		w := newFollowWorld(t)
		s0, d0 := w.src.count(), w.dst.count()
		got, err := w.eng.MoveMany(ctx, []Ref{w.note}, bulkDst, MoveOptions{})
		if err != nil {
			t.Fatal(err)
		}
		w.checkFollowed(t, bulkDst, true)
		if ds, ss := w.dst.count()-d0, w.src.count()-s0; ds != 1 || ss != 1 {
			t.Errorf("bulk move with followers wrote target %d and source %d times, want one each", ds, ss)
		}
		if len(got.Rows) == 0 || !warned(got.Rows[0].Warnings, WarnFollowersMoved, "1 comment") {
			t.Errorf("the note's row does not say what moved with it: %+v", got.Rows)
		}
	})

	t.Run("bulk naming the comment too", func(t *testing.T) {
		t.Parallel()
		w := newFollowWorld(t)
		if _, err := w.eng.MoveMany(ctx, []Ref{w.comment, w.note}, bulkDst, MoveOptions{}); err != nil {
			t.Fatalf("a folder move lists the comment itself: %v", err)
		}
		w.checkFollowed(t, bulkDst, true)
	})

	t.Run("into a client repo", func(t *testing.T) {
		t.Parallel()
		w := newFollowWorld(t)
		got, err := w.eng.MoveWith(ctx, Ref{Table: schema.TableMemories, ID: w.note.ID}, store.SourceRepo, MoveOptions{})
		if err != nil {
			t.Fatal(err)
		}
		w.checkFollowed(t, store.SourceRepo, false)
		if !warned(got.Warnings, WarnFollowersKept, "1 comment of it stay in "+string(bulkSrc)) {
			t.Errorf("the client move does not say the comment stayed: %+v", got.Warnings)
		}
	})
}
