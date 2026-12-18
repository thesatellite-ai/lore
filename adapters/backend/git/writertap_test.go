package git

import (
	"bytes"
	"context"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/store"
)

// wholeWriters is writersIn as one run of the pattern over the whole
// content (what git grep matches), the reference for the line-wise run.
func wholeWriters(content []byte) []string {
	if bytes.IndexByte(content, 0) >= 0 {
		return nil
	}
	var ids []string
	for _, m := range writerRe.FindAll(content, -1) {
		if id := writerOfMatch(m); !containsString(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// TestWritersInMatchesWholePattern is devco:D-1134 (bug hunt H-396):
// writersIn runs the writer pattern only on the lines that hold "_by";
// it finds what one run over the whole content finds, on canonical row
// files and on content shaped to trip a line-wise run (several fields on
// one line, a field at the very start or end, no last line break, CR
// line ends, near-misses).
func TestWritersInMatchesWholePattern(t *testing.T) {
	t.Parallel()
	parts := []string{
		`"created_by": "act_0a1"`, `"updated_by":"act_b2"`, `"created_by_actor_id":  "act_c3"`, `"updated_by_actor_id": "act_d4"`,
		`"created_by": "act_"`, `"created_by": act_e5`, `"made_by": "act_f6"`, `_by`, `"updated_by": "act_A7"`, `"created_by": "act_0a1x"`,
		`{`, `}`, `,`, ` `, "\n", "\r\n", "\n\n", `"id": "mem_1"`, `"body": "said \"created_by\": \"act_99\""`, `act_77`, `"`,
	}
	rng := rand.New(rand.NewPCG(11, 3))
	for i := range 20000 {
		var b strings.Builder
		for range rng.IntN(24) {
			b.WriteString(parts[rng.IntN(len(parts))])
		}
		c := []byte(b.String())
		if got, want := writersIn(c), wholeWriters(c); !reflect.DeepEqual(got, want) {
			t.Fatalf("case %d %q: line-wise %v, whole %v", i, c, got, want)
		}
	}
	row := []byte(writerRowJSON("mem_1", "act_01", "act_02"))
	if got := writersIn(row); !reflect.DeepEqual(got, []string{"act_01", "act_02"}) {
		t.Fatalf("canonical row: %v", got)
	}
}

// TestOrphanWritersFromFullReadsMatchGrep is devco:D-1134 (bug hunt
// H-396): with no kept counts, lore doctor's writer check takes the row
// files a full read of a folder at HEAD already read (the cache build of
// the first doctor after the cache was emptied) instead of grepping the
// whole clone again (~24 s and ~730 MB of git at 1.26M rows). Whatever
// folders were read, whatever the store's history did, the counts and
// orphans equal the whole grep's; with a folder read, the whole grep is
// not run.
func TestOrphanWritersFromFullReadsMatchGrep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, seed := range []uint64{1, 2, 3} {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			w := newWriterScanWorld(t, seed)
			folders := []string{"org", "team/alpha", "team/beta", rowfs.FolderRoot}
			rng := rand.New(rand.NewPCG(seed, 9))
			for i := range 30 {
				did := w.step()
				h, err := w.b.head(ctx)
				if err != nil {
					t.Fatal(err)
				}
				read := 0
				for _, f := range folders {
					if rng.IntN(2) == 0 {
						continue
					}
					b, err := OpenClone(ctx, w.remote, w.b.Dir(), f, store.OpenOptions{})
					if err != nil {
						t.Fatalf("open %s: %v", f, err)
					}
					if _, _, err := b.Read(ctx, ""); err != nil {
						t.Fatalf("read %s: %v", f, err)
					}
					_ = b.Close()
					read++
				}
				step := "step " + strconv.Itoa(i) + " (" + did + ", " + strconv.Itoa(read) + " folders read)"
				if read > 0 && w.b.tappedAt(h) == nil {
					t.Fatalf("%s: the full reads noted no writers", step)
				}
				tapped, ok, err := w.b.writerCountsTapped(ctx, h)
				if err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				whole, err := w.b.writerCountsWhole(ctx, h)
				if err != nil {
					t.Fatal(err)
				}
				if read > 0 && !ok {
					t.Fatalf("%s: the counts were not made from the reads", step)
				}
				if ok && (!maps.Equal(tapped.Writers, whole.Writers) || !maps.Equal(tapped.Actors, whole.Actors)) {
					t.Fatalf("%s: from the reads writers %v actors %v, whole grep writers %v actors %v", step, tapped.Writers, tapped.Actors, whole.Writers, whole.Actors)
				}
				got, err := w.b.OrphanWriters(ctx)
				if err != nil {
					t.Fatal(err)
				}
				want, err := orphansOf(ctx, w.b, whole)
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s: orphans %+v, whole grep %+v", step, got, want)
				}
			}
		})
	}
}

// orphansOf is OrphanWritersKept's list made from the counts f.
func orphansOf(ctx context.Context, b *Backend, f *writerScanFile) ([]OrphanWriter, error) {
	if len(f.Actors) == 0 {
		return nil, nil
	}
	var list []OrphanWriter
	for id, rows := range f.Writers {
		if f.Actors[id] > 0 || reservedWriter(id) {
			continue
		}
		p, _, _, err := b.lostActor(ctx, id)
		if err != nil {
			return nil, err
		}
		list = append(list, OrphanWriter{Actor: id, Rows: rows, InHistory: p != ""})
	}
	slices.SortFunc(list, func(x, y OrphanWriter) int { return strings.Compare(x.Actor, y.Actor) })
	return list, nil
}

// TestWriterTapReadsWhatTheReadDidNotHave is devco:D-1134: a row file a
// full read listed without its content at HEAD (a held row read as its
// accepted version, a row taken from the row mirror) is read at HEAD for
// the counts; a read whose pathspecs overlap one already noted adds
// nothing (its files are counted once).
func TestWriterTapReadsWhatTheReadDidNotHave(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWriterScanWorld(t, 5)
	for range 12 {
		w.step()
	}
	a, b := w.actors[0], w.actors[1]
	w.file("team/alpha/memories/mem_x.json", writerRowJSON("mem_x", a, b))
	w.file("team/alpha/tasks/tsk_y.json", writerRowJSON("tsk_y", b, ""))
	w.file("team/alpha/actors/"+a+".json", writerRowJSON(a, a, a))
	gitT(t, w.b.Dir(), "add", "-A")
	gitT(t, w.b.Dir(), "commit", "--quiet", "-m", "alpha rows")
	h, err := w.b.head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	specs := rowfs.LayoutStore.Pathspecs("team/alpha")
	paths, err := w.b.changedPaths(ctx, "", h, specs)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(paths))
	for _, p := range paths {
		if !strings.HasSuffix(p, "mem_x.json") { // the read did not have this one at HEAD
			names = append(names, h+":"+p)
		}
	}
	blobs, err := w.b.readBlobs(ctx, names)
	if err != nil {
		t.Fatal(err)
	}
	w.b.tapWriters(h, specs, paths, blobs)
	w.b.tapWriters(h, []string{"team/alpha/memories"}, paths, blobs) // overlaps: nothing added
	w.b.tapWriters(h, []string{"team"}, paths, blobs)                // above a noted one: nothing added
	tap := w.b.tappedAt(h)
	if tap == nil || !reflect.DeepEqual(tap.unread, []string{"team/alpha/memories/mem_x.json"}) || len(tap.specs) != len(specs) {
		t.Fatalf("tap %+v", tap)
	}
	got, ok, err := w.b.writerCountsTapped(ctx, h)
	if err != nil || !ok {
		t.Fatalf("tapped: %v %v", ok, err)
	}
	whole, err := w.b.writerCountsWhole(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got.Writers, whole.Writers) || !maps.Equal(got.Actors, whole.Actors) {
		t.Fatalf("from the tap writers %v actors %v, whole grep %v %v", got.Writers, got.Actors, whole.Writers, whole.Actors)
	}
	gitT(t, w.b.Dir(), "commit", "--quiet", "--allow-empty", "-m", "on")
	h2, _ := w.b.head(ctx)
	if w.b.tappedAt(h2) != nil {
		t.Fatal("a tap of an older HEAD answered for the new one")
	}
}

// TestOrphanWritersAfterFullReadsRunNoWholeGrep is devco:D-1134 (bug hunt
// H-396): the first lore doctor after the cache was emptied reads every
// folder of the clone for the cache build, then counts the writers with
// no kept counts: it takes them from those reads and never greps the
// whole clone. Not parallel: it reads the package's counters.
func TestOrphanWritersAfterFullReadsRunNoWholeGrep(t *testing.T) {
	ctx := context.Background()
	w := newWriterScanWorld(t, 8)
	for range 15 {
		w.step()
	}
	for _, f := range []string{"org", "team/alpha", "team/beta", rowfs.FolderRoot} {
		b, err := OpenClone(ctx, w.remote, w.b.Dir(), f, store.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := b.Read(ctx, ""); err != nil {
			t.Fatal(err)
		}
		_ = b.Close()
	}
	full, tapped := writerScanFull.Load(), writerScanTapped.Load()
	got, err := w.b.OrphanWritersKept(ctx, w.keep)
	if err != nil {
		t.Fatal(err)
	}
	if n := writerScanFull.Load() - full; n != 0 {
		t.Fatalf("the writer counts grepped the whole clone %d time(s) after every folder was read", n)
	}
	if writerScanTapped.Load() == tapped {
		t.Fatal("the writer counts were not taken from the folder reads")
	}
	h, _ := w.b.head(ctx)
	whole, err := w.b.writerCountsWhole(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	want, err := orphansOf(ctx, w.b, whole)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("orphans %+v, whole grep %+v", got, want)
	}
}

// TestWriterTapGrepsOnlyBesideTheTaps is devco:D-1134: the grep of a
// tapped count names the tree entries beside the tapped folder tables,
// never one under them (git walked every excluded tree when they were
// excluded instead: ~70 s at 1.26M row files), and those entries hold
// every row file no tapped spec covers.
func TestWriterTapGrepsOnlyBesideTheTaps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newWriterScanWorld(t, 8)
	for range 15 {
		w.step()
	}
	w.file("team/alpha/notes.json", writerRowJSON("mem_side", w.actors[0], "")) // a row file beside the table folders
	gitT(t, w.b.Dir(), "add", "-A")
	gitT(t, w.b.Dir(), "commit", "--quiet", "-m", "beside")
	for _, f := range []string{"team/alpha", rowfs.FolderRoot} {
		b, err := OpenClone(ctx, w.remote, w.b.Dir(), f, store.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := b.Read(ctx, ""); err != nil {
			t.Fatal(err)
		}
		_ = b.Close()
	}
	h, _ := w.b.head(ctx)
	tap := w.b.tappedAt(h)
	if tap == nil {
		t.Fatal("no tap after the full reads")
	}
	outside, err := w.b.outsideTaps(ctx, h, tap.specs)
	if err != nil {
		t.Fatal(err)
	}
	under := func(p string, specs []string) bool {
		for _, s := range specs {
			if p == s || strings.HasPrefix(p, s+"/") {
				return true
			}
		}
		return false
	}
	grepped := make([]string, len(outside))
	for i, s := range outside {
		grepped[i] = strings.TrimPrefix(s, ":(literal)")
		if under(grepped[i], tap.specs) {
			t.Fatalf("the grep names %s, under a tapped spec", s)
		}
	}
	for _, p := range strings.Split(strings.TrimSpace(gitT(t, w.b.Dir(), "ls-tree", "-r", "--name-only", h)), "\n") {
		if isRowFile(p) && !under(p, tap.specs) && !under(p, grepped) {
			t.Fatalf("row file %s is neither tapped nor grepped", p)
		}
	}
	if !slices.Contains(grepped, "team/alpha/notes.json") {
		t.Fatalf("the row file beside team/alpha's tables is not grepped: %v", grepped)
	}
}
