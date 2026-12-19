package wire

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/op"
)

// testInput decodes body as the input of the registry's operation name.
func testInput(t *testing.T, name, body string) op.Input {
	t.Helper()
	a, err := New(Options{RepoDir: t.TempDir(), Home: t.TempDir(), FlagActor: testEmail, Wall: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	e, ok := a.Registry().Lookup(name)
	if !ok {
		t.Fatalf("%s is not in the registry", name)
	}
	in, err := e.Decode(op.JSONDecoder{Body: []byte(body)})
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// TestNoProjectHintNamesOwnOrg (devco D-551): the "lore isn't set up"
// refusal in an own repo of an org names that org's link with --own and
// the reads that work without it; with no org, or another refusal, the
// error is left as it is.
func TestNoProjectHintNamesOwnOrg(t *testing.T) {
	ctx := context.Background()
	base := noProjectErr(ctx, hostedRepo(t)) // an own repo has a hosted remote (D-1069: none gets noRemoteHint)
	got := errs.EnvelopeOf(withOwnOrgLink(base, "acme")).Error.Hint
	for _, want := range []string{"lore org link --org acme --project <folder> --own", "lore store folder list --store acme", "--store acme"} {
		if !strings.Contains(got, want) {
			t.Fatalf("hint %q: want %q", got, want)
		}
	}
	if h := errs.EnvelopeOf(withOwnOrgLink(base, "")).Error.Hint; h != noProjectHint {
		t.Fatalf("no org: hint %q, want the plain one", h)
	}
	other := errs.New(errs.NotFound, "x").WithHint("y")
	if withOwnOrgLink(other, "acme") != error(other) {
		t.Fatal("another refusal was changed")
	}
}

// TestRowElsewhereSaysWhere (devco D-552): a read naming a folder that
// does not hold the row says which folder does and the read that finds it,
// never a branch hint (there is no branch outside a repo).
func TestRowElsewhereSaysWhere(t *testing.T) {
	in := testInput(t, "memory.show", `{"id":"mem_01","store":"acme/web"}`)
	err := rowElsewhereErr(in, "acme/web", "acme/sync", "memory.show", false)
	env := errs.EnvelopeOf(err)
	if !errs.Has(err, errs.NotFound) || !strings.Contains(env.Error.Message, "it is in acme/sync") || env.Error.Hint != "lore memory show --id mem_01 --store acme/sync" {
		t.Fatalf("got %v (hint %q)", err, env.Error.Hint)
	}
}

// TestRowElsewhereKeepsTheCallersFlagD1163 (devco:D-1163): the refusal
// repeats the id and the flag the caller named the row by (--on-id for
// comment list, --id for show and trash restore's target), never an empty
// id or --id in place of --on-id; a folder holding the row's tombstone is
// one it moved out of, and the message says where it moved to.
func TestRowElsewhereKeepsTheCallersFlagD1163(t *testing.T) {
	cases := []struct {
		name, op, body string
		moved          bool
		msg, hint      string
	}{
		{"on-id", "comment.list", `{"on_id":"mem_01","store":"acme/web"}`, false,
			"no row mem_01 in acme/web; it is in acme/sync", "lore comment list --on-id mem_01 --store acme/sync"},
		{"on-id moved", "comment.list", `{"on_id":"mem_01","store":"acme/web"}`, true,
			"no row mem_01 in acme/web; it moved to acme/sync", "lore comment list --on-id mem_01 --store acme/sync"},
		{"id moved", "memory.show", `{"id":"mem_01","store":"acme/web"}`, true,
			"no row mem_01 in acme/web; it moved to acme/sync", "lore memory show --id mem_01 --store acme/sync"},
		{"trash target", "trash.restore", `{"target":"mem_01"}`, false,
			"no row mem_01 in acme/web; it is in acme/sync", "lore trash restore --id mem_01 --store acme/sync"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := rowElsewhereErr(testInput(t, c.op, c.body), "acme/web", "acme/sync", c.op, c.moved)
			env := errs.EnvelopeOf(err)
			if !errs.Has(err, errs.NotFound) || env.Error.Message != c.msg || env.Error.Hint != c.hint {
				t.Fatalf("got %q (hint %q), want %q (hint %q)", env.Error.Message, env.Error.Hint, c.msg, c.hint)
			}
		})
	}
}

// TestRowRefD1163: rowRef names the row and its flag from the same fields
// rowIDOf reads (--id first, then trash's target, then --on-id), and
// nothing for a pattern or no row at all.
func TestRowRefD1163(t *testing.T) {
	for _, c := range []struct{ op, body, id, flag string }{
		{"memory.show", `{"id":" mem_01 "}`, "mem_01", "--id"},
		{"comment.list", `{"on_id":"tsk_02"}`, "tsk_02", "--on-id"},
		{"trash.restore", `{"target":"mem_03"}`, "mem_03", "--id"},
		{"comment.list", `{}`, "", ""},
		{"memory.show", `{"id":"mem_*"}`, "", ""},
	} {
		id, flag := rowRef(testInput(t, c.op, c.body))
		if id != c.id || flag != c.flag {
			t.Errorf("%s %s: got (%q, %q), want (%q, %q)", c.op, c.body, id, flag, c.id, c.flag)
		}
	}
}

// TestRowLookupTombstonedInD1163: the lookup records each folder holding
// a tombstone of the row, so a read naming the folder it moved out of says
// it moved; a nil lookup (the input names no row) names none.
func TestRowLookupTombstonedInD1163(t *testing.T) {
	var none *rowLookup
	if none.tombstonedIn("acme/web") {
		t.Fatal("a nil lookup names a tombstone")
	}
	l := &rowLookup{id: "mem_01", tombs: []string{"acme/web"}}
	if !l.tombstonedIn("acme/web") || l.tombstonedIn("acme/sync") {
		t.Fatalf("tombs %v: acme/web only", l.tombs)
	}
}
