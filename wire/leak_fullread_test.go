package wire

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/model/row"
	opsdecision "github.com/thesatellite-ai/lore/ops/decision"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
	opsorgcmd "github.com/thesatellite-ai/lore/ops/orgcmd"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// TestLeakFullBuildReadsEachCloneOnce is devco:D-1110 (hunt H-374): a full
// build of the leak index (the first commit hook after an upgrade, and
// after any change only a full build reads) listed every core table of
// every indexed folder through the engine, one store read per folder and
// table: ~1,400 git processes and 66 s on a laptop for a store of 22
// folders. It now reads each store clone once (leakCloneReader), and must
// index exactly what the engine's lists give: the same notes, metadata
// tokens, key names, roster and text allows, for a client repo.
func TestLeakFullBuildReadsEachCloneOnce(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	w := newOrgWorld(t)
	ctx := context.Background()
	mira := w.home(t, "mira")
	h := orgHostAt(t, w.repo, mira)
	if _, err := h.Create(ctx, opsorgcmd.CreateIn{Org: "agency", Store: "agency", OrgFolder: "org", Own: []string{"github.com/agency/*"},
		Key: "human:mira@agency.example", Name: "Mira", Handle: "mira"}, true); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := h.Link(ctx, opsorgcmd.LinkIn{Org: "agency", Project: "acme"}, true); err != nil {
		t.Fatalf("link: %v", err)
	}
	app, err := New(StandaloneOptions(w.repo, mira, w.repo, "test"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close() }()
	for _, c := range []struct{ op, in string }{
		{opsmemory.OpAdd, `{"body":"the harbor warehouse vendor is paid one week late on purpose","to":"agency/org"}`},
		{opsmemory.OpAdd, `{"body":"the acme rollout waits for the spring freeze","to":"agency/acme","meta":["release_window=spring"]}`},
		{opsdecision.OpAdd, `{"title":"Keep the night desk keys","body":"the lighthouse cluster backup keys stay in the drawer","to":"agency/org"}`},
	} {
		if _, err := run(t, app, c.op, c.in, true); err != nil {
			t.Fatalf("%s %s: %v", c.op, c.in, err)
		}
	}

	// a row file edited by hand in the store clone (the next command picks
	// it up): a full build indexes the edited text
	edited := "the spare badge for the loading dock hangs behind the second fridge"
	var file string
	_ = filepath.WalkDir(mira, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && file == "" && strings.Contains(filepath.ToSlash(p), "/org/memories/") {
			if b, rerr := os.ReadFile(p); rerr == nil && strings.Contains(string(b), "harbor warehouse") {
				file = p
			}
		}
		return nil
	})
	if file == "" {
		t.Fatal("no row file of the first note in the store clone")
	}

	read := func(r leakReader) ([]leakcheck.IndexRow, []leakcheck.TextAllow) {
		t.Helper()
		rctx := engine.WithMovedCopies(engine.EnsureReadSnapshot(ctx))
		rows, _, err := leakRowsRead(rctx, r, true, nil, nil, nil)
		if err != nil {
			t.Fatalf("leak rows: %v", err)
		}
		allows, err := leakTextAllowsRaw(rctx, r, rows)
		if err != nil {
			t.Fatalf("text allows: %v", err)
		}
		slices.SortFunc(rows, func(x, y leakcheck.IndexRow) int {
			return strings.Compare(x.Source+x.Table+x.ID+strings.Join(x.Texts, "\x00"), y.Source+y.Table+y.ID+strings.Join(y.Texts, "\x00"))
		})
		return rows, allows
	}
	snapOf := func() storeSnap {
		t.Helper()
		dirs, _, cacheable := app.leakCloneDirs(ctx)
		snap, ok := app.snapOf(ctx, dirs)
		if !cacheable || !ok {
			t.Fatalf("the store clones cannot be stamped (cacheable %v, snapshot %v)", cacheable, ok)
		}
		return snap
	}

	wantRows, wantAllows := read(app)
	clones := newLeakCloneReader(app, snapOf())
	gotRows, gotAllows := read(clones)
	if !reflect.DeepEqual(gotRows, wantRows) {
		t.Errorf("the index read from the clones differs from the engine's lists:\n got %+v\nwant %+v", gotRows, wantRows)
	}
	if !reflect.DeepEqual(gotAllows, wantAllows) {
		t.Errorf("the text allows read from the clones differ:\n got %+v\nwant %+v", gotAllows, wantAllows)
	}
	// one read per clone: the org's store and the person's own
	if clones.stats.clones != 2 || clones.stats.files == 0 {
		t.Errorf("the full build read %d row files from %d store clones, want every row file from the 2 clones", clones.stats.files, clones.stats.clones)
	}
	if len(clones.rows) < 2 || clones.stats.listed != 0 {
		t.Errorf("the org's folders were not all read from their clone: read %v, %d store tables listed one by one", keysOf(clones.rows), clones.stats.listed)
	}
	// devco:D-1142 (bug hunt H-405): the clones are read at once and each
	// clone's files a chunk at a time, decoded while git reads the next;
	// one file per chunk indexes the same as one chunk for all
	defer func(old int) { leakReadChunk = old }(leakReadChunk)
	leakReadChunk = 1
	chunked := newLeakCloneReader(app, snapOf())
	if chunkRows, chunkAllows := read(chunked); !reflect.DeepEqual(chunkRows, wantRows) || !reflect.DeepEqual(chunkAllows, wantAllows) {
		t.Errorf("the index read a file per chunk differs from the engine's lists:\n got %+v\nwant %+v", chunkRows, wantRows)
	}
	if chunked.stats != clones.stats {
		t.Errorf("read a file per chunk: %+v, want what one chunk read: %+v", chunked.stats, clones.stats)
	}

	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(strings.Replace(string(b), "the harbor warehouse vendor is paid one week late on purpose", edited, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	// a new App, as the next hook process (an App keeps its snapshot)
	app2, err := New(StandaloneOptions(w.repo, mira, w.repo, "test"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app2.Close() }()
	app = app2
	handRows, _ := read(newLeakCloneReader(app, snapOf()))
	found := false
	for _, r := range handRows {
		for _, s := range r.Texts {
			found = found || strings.Contains(s, edited)
		}
	}
	if !found {
		t.Errorf("a full build after a hand edit in the store clone did not index the edited text")
	}
}

// keysOf is the sorted stores of m, for a failure message.
func keysOf(m map[store.Source]map[row.Table][]row.Row) []store.Source {
	out := make([]store.Source, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// TestConfigStampIgnoresTrace (devco:D-1110): LORE_TRACE=1, turned on to
// see why a commit hook is slow, changed the stamp every kept hook answer
// is checked against, so the traced hook built its leak index in full and
// showed a different hook from the one asked about. Every other LORE_*
// variable still changes it (it may change what attaches).
func TestConfigStampIgnoresTrace(t *testing.T) {
	a := &App{opts: Options{Home: t.TempDir(), RepoDir: t.TempDir(), Version: "test"}}
	t.Setenv(envTrace, "")
	plain := a.configStamp()
	t.Setenv(envTrace, envTraceOn)
	if a.configStamp() != plain {
		t.Errorf("LORE_TRACE=1 changed the config stamp: every kept hook answer was built again under a trace")
	}
	t.Setenv("LORE_LAYER", "off")
	if a.configStamp() == plain {
		t.Errorf("LORE_LAYER=off left the config stamp as it was, want a change (it changes what a read lays over the store)")
	}
}
