package git

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"testing"
)

// writerScanWorld is a store clone whose row files a test writes by hand
// (canonical row JSON), committed with plain git: the shapes a store's
// history goes through, without the cost of lore's own write path.
type writerScanWorld struct {
	t      *testing.T
	b      *Backend
	remote string
	keep   string
	rng    *rand.Rand
	// actors is the pool of writer ids rows name
	actors []string
	seq    int
}

// newWriterScanWorld is a clone of a fresh remote with a kept-counts file.
func newWriterScanWorld(t *testing.T, seed uint64) *writerScanWorld {
	t.Helper()
	remote := newRemote(t, true)
	w := &writerScanWorld{t: t, b: clone(t, remote), remote: remote, keep: filepath.Join(t.TempDir(), "writers.gob"), rng: rand.New(rand.NewPCG(seed, 7))}
	for i := range 6 {
		w.actors = append(w.actors, fmt.Sprintf("act_019a0000000070008000%012x", i+1))
	}
	w.actors = append(w.actors, "act_00000000000070008000000000000000") // lore's reserved `unknown` writer (auditfill)
	return w
}

// file writes content to the clone's worktree path p.
func (w *writerScanWorld) file(p, content string) {
	w.t.Helper()
	full := filepath.Join(w.b.Dir(), p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

// writerRowJSON is a row file naming created and updated as its writers (""
// leaves the field out).
func writerRowJSON(id, created, updated string) string {
	s := "{\n"
	if created != "" {
		s += `  "created_by": "` + created + "\",\n"
	}
	s += `  "id": "` + id + `"`
	if updated != "" {
		s += ",\n  \"updated_by\": \"" + updated + `"`
	}
	return s + "\n}\n"
}

// rows is every row file (outside the actors table) and every actors row
// file in the worktree.
func (w *writerScanWorld) rows() (rows, actors []string) {
	w.t.Helper()
	for _, p := range lines(gitT(w.t, w.b.Dir(), "ls-files")) {
		if !isRowFile(p) {
			continue
		}
		if tableOfPath(p) == actorsTable {
			actors = append(actors, p)
		} else {
			rows = append(rows, p)
		}
	}
	return rows, actors
}

func (w *writerScanWorld) pick(list []string) string { return list[w.rng.IntN(len(list))] }

func (w *writerScanWorld) folder() string {
	return []string{"org", "team/alpha", "team/beta"}[w.rng.IntN(3)]
}

// step makes one random change of the kinds a store's history holds and
// commits it; it names what it did.
func (w *writerScanWorld) step() string {
	w.t.Helper()
	w.seq++
	rows, actors := w.rows()
	did := ""
	switch k := w.rng.IntN(12); {
	case k < 3 || len(rows) == 0:
		n := 1 + w.rng.IntN(4)
		for range n {
			id := "mem_" + strconv.Itoa(w.seq) + "_" + strconv.Itoa(w.rng.IntN(1000))
			w.file(w.folder()+"/memories/"+id+".json", writerRowJSON(id, w.pick(w.actors), w.pick(w.actors)))
		}
		did = "add " + strconv.Itoa(n) + " rows"
	case k == 3:
		id := w.pick(w.actors[:6])
		w.file(w.folder()+"/actors/"+id+".json", writerRowJSON(id, id, id))
		did = "add actor row " + id
	case k == 4 && len(actors) > 0:
		p := w.pick(actors)
		gitT(w.t, w.b.Dir(), "rm", "-q", p)
		did = "remove actor row " + p
	case k == 5:
		p := w.pick(rows)
		id := filepath.Base(p)
		w.file(p, writerRowJSON(id, w.pick(w.actors), w.pick(w.actors)))
		did = "rewrite writers of " + p
	case k == 6:
		p := w.pick(rows)
		gitT(w.t, w.b.Dir(), "rm", "-q", p)
		did = "delete " + p
	case k == 7:
		p := w.pick(rows)
		to := w.folder() + "/tasks/" + filepath.Base(p)
		if to != p {
			if err := os.MkdirAll(filepath.Dir(filepath.Join(w.b.Dir(), to)), 0o755); err != nil {
				w.t.Fatal(err)
			}
			gitT(w.t, w.b.Dir(), "mv", p, to)
		}
		did = "move " + p + " to " + to
	case k == 8:
		p := w.pick(rows)
		w.file(p, writerRowJSON(filepath.Base(p), "", ""))
		did = "writers dropped from " + p
	case k == 9:
		w.file(w.folder()+"/_meta.json", writerRowJSON("meta", w.pick(w.actors), ""))
		w.file(w.folder()+"/memories/bin_"+strconv.Itoa(w.seq)+".json", "\x00"+writerRowJSON("bin", w.pick(w.actors), ""))
		did = "non-row and binary files"
	case k == 10:
		// a history rewrite: back to an older commit, then on (the kept
		// HEAD stays only in the reflog)
		back := 1 + w.rng.IntN(3)
		if n, _ := strconv.Atoi(gitT(w.t, w.b.Dir(), "rev-list", "--count", "HEAD")); n > back+1 {
			gitT(w.t, w.b.Dir(), "reset", "--quiet", "--hard", "HEAD~"+strconv.Itoa(back))
		}
		id := "mem_rw_" + strconv.Itoa(w.seq)
		w.file("org/memories/"+id+".json", writerRowJSON(id, w.pick(w.actors), w.pick(w.actors)))
		did = "reset back " + strconv.Itoa(back) + " and on"
	default:
		// the kept HEAD gone for good: a new root, the old history pruned
		gitT(w.t, w.b.Dir(), "checkout", "--quiet", "--orphan", "fresh"+strconv.Itoa(w.seq))
		gitT(w.t, w.b.Dir(), "add", "-A")
		gitT(w.t, w.b.Dir(), "commit", "--quiet", "--allow-empty", "-m", "squash")
		gitT(w.t, w.b.Dir(), "reflog", "expire", "--expire=now", "--all")
		for _, br := range lines(gitT(w.t, w.b.Dir(), "for-each-ref", "--format=%(refname)", "refs/heads", "refs/remotes")) {
			if br != "refs/heads/fresh"+strconv.Itoa(w.seq) {
				gitT(w.t, w.b.Dir(), "update-ref", "-d", br)
			}
		}
		gitT(w.t, w.b.Dir(), "gc", "--quiet", "--prune=now")
		return "squash to a new root, history pruned"
	}
	gitT(w.t, w.b.Dir(), "add", "-A")
	gitT(w.t, w.b.Dir(), "commit", "--quiet", "--allow-empty", "-m", did)
	return did
}

// same fails unless the kept counts and orphans equal the whole read's.
func (w *writerScanWorld) same(step string) {
	w.t.Helper()
	ctx := context.Background()
	h, err := w.b.head(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	kept, err := w.b.writerCounts(ctx, h, w.keep)
	if err != nil {
		w.t.Fatalf("%s: kept: %v", step, err)
	}
	whole, err := w.b.writerCountsWhole(ctx, h)
	if err != nil {
		w.t.Fatalf("%s: whole: %v", step, err)
	}
	if !maps.Equal(kept.Writers, whole.Writers) || !maps.Equal(kept.Actors, whole.Actors) {
		w.t.Fatalf("%s: kept writers %v actors %v, whole read writers %v actors %v", step, kept.Writers, kept.Actors, whole.Writers, whole.Actors)
	}
	ko, err := w.b.OrphanWritersKept(ctx, w.keep)
	if err != nil {
		w.t.Fatal(err)
	}
	wo, err := w.b.OrphanWriters(ctx)
	if err != nil {
		w.t.Fatal(err)
	}
	if !reflect.DeepEqual(ko, wo) {
		w.t.Fatalf("%s: kept orphans %+v, whole read %+v", step, ko, wo)
	}
}

// TestOrphanWritersKeptMatchesWholeRead is devco:D-1123 (bug hunt H-385):
// the counts OrphanWritersKept brings up to date from the tree diff equal
// a whole read of HEAD after every step of seeded store lifecycles (rows
// added, rewritten, moved, deleted, writers dropped; actors rows added and
// removed in any folder; non-row and binary files; history reset back and
// on; a squash to a new root with the old history pruned).
func TestOrphanWritersKeptMatchesWholeRead(t *testing.T) {
	t.Parallel()
	for _, seed := range []uint64{1, 2, 3, 4} {
		t.Run(strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			w := newWriterScanWorld(t, seed)
			w.same("start")
			for i := range 40 {
				did := w.step()
				w.same("step " + strconv.Itoa(i) + " (" + did + ")")
			}
		})
	}
}

// TestOrphanWritersKeptReadsOnlyChangedRows is devco:D-1123 (bug hunt
// H-385): lore doctor's author_actor check read every row file of the
// store (git grep) and listed every path (ls-tree -r) on every run, ~25 s
// and ~730 MB of git at 1M commits. Kept, a run at the same HEAD reads no
// row, one after a commit reads only the versions it changed, and a diff
// past writerScanMaxChanges reads the whole HEAD again.
func TestOrphanWritersKeptReadsOnlyChangedRows(t *testing.T) {
	ctx := context.Background()
	w := newWriterScanWorld(t, 9)
	ghost := "act_019a00000000700080000000000000ff" // a writer no folder holds an actors row for
	w.file("org/actors/"+w.actors[0]+".json", writerRowJSON(w.actors[0], w.actors[0], w.actors[0]))
	for i := range 300 {
		id := "mem_" + strconv.Itoa(i)
		by := w.actors[0]
		if i%100 == 0 {
			by = ghost
		}
		w.file("org/memories/"+id+".json", writerRowJSON(id, w.actors[0], by))
	}
	gitT(t, w.b.Dir(), "add", "-A")
	gitT(t, w.b.Dir(), "commit", "--quiet", "-m", "rows")
	run := func(step string, wantWhole, wantBlobs int64, wantGhostRows int) {
		t.Helper()
		whole, blobs := writerScanFull.Load(), writerScanBlobs.Load()
		got, err := w.b.OrphanWritersKept(ctx, w.keep)
		if err != nil {
			t.Fatal(err)
		}
		if n := writerScanFull.Load() - whole; n != wantWhole {
			t.Fatalf("%s: %d whole reads of HEAD, want %d", step, n, wantWhole)
		}
		if n := writerScanBlobs.Load() - blobs; n != wantBlobs {
			t.Fatalf("%s: %d row versions read, want %d", step, n, wantBlobs)
		}
		want := []OrphanWriter{{Actor: ghost, Rows: wantGhostRows}}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: orphans %+v, want %+v", step, got, want)
		}
	}
	run("first run", 1, 0, 3)
	run("same HEAD", 0, 0, 3)
	run("same HEAD again", 0, 0, 3)
	w.file("org/memories/mem_1.json", writerRowJSON("mem_1", w.actors[0], ghost))
	w.file("org/memories/mem_new.json", writerRowJSON("mem_new", ghost, ghost))
	gitT(t, w.b.Dir(), "add", "-A")
	gitT(t, w.b.Dir(), "commit", "--quiet", "-m", "two rows")
	run("after a commit of two rows", 0, 3, 5) // mem_1 old + new, mem_new new
	run("same HEAD after it", 0, 0, 5)
	old := writerScanMaxChanges
	writerScanMaxChanges = 2
	t.Cleanup(func() { writerScanMaxChanges = old })
	for _, id := range []string{"mem_2", "mem_3", "mem_4"} {
		w.file("org/memories/"+id+".json", writerRowJSON(id, ghost, ghost))
	}
	gitT(t, w.b.Dir(), "add", "-A")
	gitT(t, w.b.Dir(), "commit", "--quiet", "-m", "three rows")
	run("a diff past the limit", 1, 0, 8)
	if f := readWriterScan(w.keep); f == nil || !slices.Contains(slices.Collect(maps.Keys(f.Writers)), ghost) {
		t.Fatalf("the counts were not kept: %+v", f)
	}
}

// TestWriterScanPassesOverABrokenFile: a kept file that does not decode is
// read past (the whole HEAD read again) and written back.
func TestWriterScanPassesOverABrokenFile(t *testing.T) {
	ctx := context.Background()
	w := newWriterScanWorld(t, 5)
	w.step()
	if err := os.WriteFile(w.keep, []byte("not a kept file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := w.b.OrphanWritersKept(ctx, w.keep); err != nil {
		t.Fatal(err)
	}
	if readWriterScan(w.keep) == nil {
		t.Fatal("the broken file was not written again")
	}
	w.same("after a broken file")
}
