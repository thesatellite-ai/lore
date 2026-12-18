package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
)

// v1MemoryDoc is a memories row file in the first row format.
func v1MemoryDoc(id string) string {
	return `{"_v":1,"_table":"memories","id":"` + id + `","body":"b","created_at":"2026-01-02T03:04:05.678901234Z","updated_at":"2026-01-02T03:04:05.678901234Z","updated_by":"act_01936f0000007a1b8c2d3e4f5a6b7c8d"}`
}

// knownTables is known's table folders (none for nil).
func knownTables(known *rowfs.KnownOldRows) map[string]rowfs.KnownOldTable {
	if known == nil {
		return nil
	}
	return known.Tables
}

// oldRowsWorld is a store clone with a folder holding current rows and
// rows in the first format, committed.
type oldRowsWorld struct {
	remote string
	dir    string
	folder string
	v1     []string // the paths of the v1 rows, root-relative
}

func newOldRowsWorld(t *testing.T) *oldRowsWorld {
	t.Helper()
	ctx := context.Background()
	remote := newRemote(t, true)
	root := clone(t, remote)
	w := &oldRowsWorld{remote: remote, dir: root.Dir(), folder: "team/alpha"}
	b, err := OpenClone(ctx, remote, w.dir, w.folder, store.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = b.Close() }()
	g := newGen(t)
	for i := range 12 {
		write(t, b, store.Change{Row: g.row(newID(t), "current "+strconv.Itoa(i), hlc.HLC{})})
	}
	f := w.rowfsFolder(t)
	for i := range 3 {
		id := fmt.Sprintf("mem_019a0000000070008000%012x", i+1)
		rel := filepath.Join(f.DataPath(), "memories", id+".json")
		if err := os.WriteFile(filepath.Join(w.dir, rel), []byte(v1MemoryDoc(id)), 0o644); err != nil {
			t.Fatal(err)
		}
		w.v1 = append(w.v1, filepath.ToSlash(rel))
	}
	gitT(t, w.dir, "add", "-A")
	gitT(t, w.dir, "commit", "--quiet", "-m", "v1 rows")
	return w
}

// rowfsFolder is the folder as the count reads it from disk.
func (w *oldRowsWorld) rowfsFolder(t *testing.T) *rowfs.Folder {
	t.Helper()
	r, err := rowfs.Open(w.dir)
	if err != nil {
		t.Fatal(err)
	}
	f, err := r.Folder(w.folder)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// open is a new handle on the clone's folder: a new command's.
func (w *oldRowsWorld) open(t *testing.T) *Backend {
	t.Helper()
	b, err := OpenClone(context.Background(), w.remote, w.dir, w.folder, store.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

// TestKnownOldRowsFromTheFullRead is devco:D-1135 (bug hunt H-397): after
// a full read of a folder at HEAD (the cache build of the first lore
// doctor after the cache was emptied), the folder's old-row counts take
// each table folder from that read instead of reading its files from disk
// again, and give OldRows' own counts; a table folder git reports changed
// (a hand edit) or holding a file git does not track is read from disk,
// and a moved HEAD knows nothing.
func TestKnownOldRowsFromTheFullRead(t *testing.T) {
	ctx := context.Background()
	w := newOldRowsWorld(t)
	f := w.rowfsFolder(t)
	b := w.open(t)
	if _, _, err := b.Read(ctx, ""); err != nil {
		t.Fatal(err)
	}
	ageTree(t, w.dir)
	check := func(step string, b *Backend, wantKnown bool, wantOld int) {
		t.Helper()
		k, err := b.OldRowsKnowledge(ctx)
		if err != nil {
			t.Fatal(err)
		}
		known := k.For(f.DataPath())
		_, has := knownTables(known)["memories"]
		if has != wantKnown {
			t.Fatalf("%s: memories known %v, want %v (%+v)", step, has, wantKnown, known)
		}
		got, err := f.OldRowsKept(ctx, row.FormatVersion, "", func() *rowfs.KnownOldRows { return known })
		if err != nil {
			t.Fatal(err)
		}
		want, err := f.OldRows(ctx, row.FormatVersion)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) || want[memories] != wantOld {
			t.Fatalf("%s: counted %v, OldRows %v, want %d old memories", step, got, want, wantOld)
		}
	}
	check("after the full read", b, true, 3)

	// a hand edit raises one v1 row to the current format: git names it,
	// so the table folder is read from disk
	full := filepath.Join(w.dir, filepath.FromSlash(w.v1[0]))
	doc, err := os.ReadFile(full)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(strings.Replace(string(doc), `"_v":1`, `"_v":2`, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	ageTree(t, w.dir)
	check("a hand-edited row", b, false, 2) // the same handle asks git again
	gitT(t, w.dir, "checkout", "--quiet", "--", w.v1[0])
	ageTree(t, w.dir)
	check("the edit undone", w.open(t), true, 3)

	// a new file git does not track: the status leaves it out, the count
	// finds it by the names of the files (the tap's 3 would be wrong)
	extra := filepath.Join(filepath.Dir(full), "mem_019a00000000700080000000000000ff.json")
	if err := os.WriteFile(extra, []byte(v1MemoryDoc("mem_019a00000000700080000000000000ff")), 0o644); err != nil {
		t.Fatal(err)
	}
	ageTree(t, w.dir)
	check("an untracked row", w.open(t), true, 4)
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}

	// a commit moves HEAD past the read: nothing is known
	gitT(t, w.dir, "commit", "--quiet", "--allow-empty", "-m", "moved")
	ageTree(t, w.dir)
	if k, err := w.open(t).OldRowsKnowledge(ctx); err != nil || k != nil {
		t.Fatalf("after HEAD moved: known %+v, %v; want nothing", k, err)
	}
}

// TestOldRowsTapSkipsTablesNotReadAsAtHead is devco:D-1135: a table folder
// whose files the read did not all have at HEAD (a held row read as its
// accepted version, under another name) is not known.
func TestOldRowsTapSkipsTablesNotReadAsAtHead(t *testing.T) {
	ctx := context.Background()
	w := newOldRowsWorld(t)
	b := w.open(t)
	h, err := b.head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	paths := strings.Fields(gitT(t, w.dir, "ls-tree", "-r", "--name-only", h, "--", w.folder))
	b.tapOldRows(h, paths, func(name string) bool { return name != h+":"+w.v1[1] }, nil)
	ageTree(t, w.dir)
	k, err := b.OldRowsKnowledge(ctx)
	if err != nil {
		t.Fatal(err)
	}
	known := k.For(w.rowfsFolder(t).DataPath())
	if _, ok := knownTables(known)["memories"]; ok {
		t.Fatalf("a table folder with a file the read did not have is known: %+v", known)
	}
}
