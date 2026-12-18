package rowfs

import (
	"context"
	"encoding/binary"
	"hash/fnv"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
)

// TestOldRowsDecodesOnlyOldFiles (devco:D-1016, bug hunt H-278): counting
// a folder's v1 rows (lore doctor, for every store folder the repo does
// not attach) gives the counts a full read gives, and decodes only the
// files that declare an older format: a current row is read for its "_v"
// alone. A file that does not decode is not counted.
func TestOldRowsDecodesOnlyOldFiles(t *testing.T) {
	r, g, ctx := openRoot(t), newGen(t), context.Background()
	f := folder(t, r, FolderRoot)
	for i := range 3 {
		apply(t, f, store.Change{Row: g.row(newID(t), "current "+strconv.Itoa(i), hlc.HLC{})})
	}
	v1ID := "mem_01936f2a7c4b7e1d8a3f5b6c7d8e9f00"
	write := func(id, doc string) string {
		t.Helper()
		parsed, err := ids.ParseAny(id)
		if err != nil {
			t.Fatal(err)
		}
		rel := RowPath(memories, parsed)
		if err := os.WriteFile(filepath.Join(f.dataDir, filepath.FromSlash(rel)), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		return rel
	}
	v1 := write(v1ID, `{"_v":1,"_table":"memories","id":"`+v1ID+`","body":"b","created_at":"2026-01-02T03:04:05.678901234Z","updated_at":"2026-01-02T03:04:05.678901234Z","updated_by":"act_01936f0000007a1b8c2d3e4f5a6b7c8d"}`)
	broken := write("mem_01936f2a7c4b7e1d8a3f5b6c7d8e9f01", `{"_v":1,"_table":"memories",`)
	var mu sync.Mutex
	var decoded []string
	oldRowsDecodeHook = func(rel string) { mu.Lock(); decoded = append(decoded, rel); mu.Unlock() }
	t.Cleanup(func() { oldRowsDecodeHook = nil })

	got, err := f.OldRows(ctx, row.FormatVersion)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[memories] != 1 {
		t.Fatalf("old rows %v, want memories 1", got)
	}
	slices.Sort(decoded)
	if want := []string{v1, broken}; !slices.Equal(decoded, want) {
		t.Fatalf("decoded %v, want only the files declaring _v 1: %v", decoded, want)
	}
	rows, _, err := f.Read(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	full := 0
	for _, sr := range rows {
		if d, err := sr.Decode(); err == nil && d.SourceVersion < row.FormatVersion {
			full++
		}
	}
	if full != got[memories] {
		t.Fatalf("a full read counts %d old rows, OldRows %d", full, got[memories])
	}
}

// TestDeclaredVersion: the top-level "_v" of a row document, wherever it
// sits; none, or one that is not an integer, is false (the file is then
// decoded in full).
func TestDeclaredVersion(t *testing.T) {
	for doc, want := range map[string]int{
		`{"_v":2,"_table":"memories"}`:                     2,
		"\ufeff" + `{"_table":"m","body":{"_v":9},"_v":1}`: 1,
		`{"_table":"memories"}`:                            -1,
		`{"_v":"2"}`:                                       -1,
		`{"_v":2.5}`:                                       -1,
		`[1]`:                                              -1,
		`{"_v":`:                                           -1,
	} {
		v, ok := declaredVersion([]byte(doc))
		if (want < 0) == ok || ok && v != want {
			t.Errorf("declaredVersion(%q) = %d, %v; want %d", doc, v, ok, want)
		}
	}
}

// TestOldRowsKeptReadsOnlyChangedTables is devco:D-1123 (bug hunt H-385):
// lore doctor read every row file of every unattached folder on each run
// (~10 s at 1.25M rows). Kept per table folder with its files' names,
// sizes and times, a second count reads no file, a changed file has its
// table read again, a file written just now is never trusted, and the
// counts are always OldRows' own.
func TestOldRowsKeptReadsOnlyChangedTables(t *testing.T) {
	r, g, ctx := openRoot(t), newGen(t), context.Background()
	f := folder(t, r, FolderRoot)
	for i := range 20 {
		apply(t, f, store.Change{Row: g.row(newID(t), "current "+strconv.Itoa(i), hlc.HLC{})})
	}
	v1ID := "mem_01936f2a7c4b7e1d8a3f5b6c7d8e9f00"
	parsed, err := ids.ParseAny(v1ID)
	if err != nil {
		t.Fatal(err)
	}
	v1Path := filepath.Join(f.dataDir, filepath.FromSlash(RowPath(memories, parsed)))
	v1Doc := `{"_v":1,"_table":"memories","id":"` + v1ID + `","body":"b","created_at":"2026-01-02T03:04:05.678901234Z","updated_at":"2026-01-02T03:04:05.678901234Z","updated_by":"act_01936f0000007a1b8c2d3e4f5a6b7c8d"}`
	if err := os.WriteFile(v1Path, []byte(v1Doc), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	age := func() {
		t.Helper()
		_ = filepath.WalkDir(f.dataDir, func(p string, _ fs.DirEntry, err error) error {
			if err == nil {
				_ = os.Chtimes(p, old, old)
			}
			return nil
		})
		old = old.Add(time.Second) // each aging is a new time: a changed file's stat moves
	}
	keep := filepath.Join(t.TempDir(), "oldrows.gob")
	count := func(step string, wantRead int64, wantOld int) {
		t.Helper()
		before := oldRowsRead.Load()
		got, err := f.OldRowsKept(ctx, row.FormatVersion, keep, nil)
		if err != nil {
			t.Fatal(err)
		}
		if read := oldRowsRead.Load() - before; read != wantRead {
			t.Fatalf("%s: OldRowsKept read %d files, want %d", step, read, wantRead)
		}
		want, err := f.OldRows(ctx, row.FormatVersion) // keeps nothing: reads every file
		if err != nil {
			t.Fatal(err)
		}
		if got[memories] != wantOld || want[memories] != wantOld || len(got) != len(want) {
			t.Fatalf("%s: kept %v, OldRows %v, want %d old memories", step, got, want, wantOld)
		}
	}
	age()
	count("first count", 21, 1)
	count("unchanged", 0, 1)
	if err := os.WriteFile(v1Path, []byte(strings.Replace(v1Doc, `"_v":1`, `"_v":2`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	count("a file written just now", 21, 0) // not trusted: read again, and not kept
	count("still fresh", 21, 0)
	age()
	count("aged", 21, 0)
	count("aged, unchanged", 0, 0)
	if err := os.WriteFile(v1Path, []byte(v1Doc), 0o600); err != nil {
		t.Fatal(err)
	}
	age()
	count("back to v1, aged", 21, 1)
	count("unchanged again", 0, 1)
}

// knownOf is what a read of every row file of f knows (KnownOldRows):
// each table folder's name sum, file count and counts, true at at.
func knownOf(t *testing.T, f *Folder, at time.Time) *KnownOldRows {
	t.Helper()
	files, _, err := f.scan()
	if err != nil {
		t.Fatal(err)
	}
	k := &KnownOldRows{Below: row.FormatVersion, At: at, Tables: map[string]KnownOldTable{}}
	for rel := range files {
		name, _, _ := strings.Cut(rel, "/")
		kt, ok := k.Tables[name]
		if !ok {
			kt = KnownOldTable{Old: map[string]int{}}
		}
		doc, err := os.ReadFile(filepath.Join(f.dataDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		kt.Names, kt.Files = NameSum(kt.Names, rel), kt.Files+1
		if tb := OldRowTable(rel, doc, row.FormatVersion); tb != "" {
			kt.Old[tb.String()]++
		}
		k.Tables[name] = kt
	}
	return k
}

// TestOldRowsKeptTakesKnownTables is devco:D-1135 (bug hunt H-397): the
// first lore doctor after the cache was emptied read every row file of
// every unattached folder from disk right after its cache build had read
// them all (~15 s at 1.26M rows). A table folder known from such a read
// (the same files, none changed since) is not read and gives OldRows'
// counts, which are kept for the next count; a table folder holding
// another set of files, a file newer than the knowledge, or knowledge for
// another format is read.
func TestOldRowsKeptTakesKnownTables(t *testing.T) {
	r, g, ctx := openRoot(t), newGen(t), context.Background()
	f := folder(t, r, FolderRoot)
	for i := range 12 {
		apply(t, f, store.Change{Row: g.row(newID(t), "current "+strconv.Itoa(i), hlc.HLC{})})
	}
	v1ID := "mem_01936f2a7c4b7e1d8a3f5b6c7d8e9f00"
	parsed, err := ids.ParseAny(v1ID)
	if err != nil {
		t.Fatal(err)
	}
	v1Doc := `{"_v":1,"_table":"memories","id":"` + v1ID + `","body":"b","created_at":"2026-01-02T03:04:05.678901234Z","updated_at":"2026-01-02T03:04:05.678901234Z","updated_by":"act_01936f0000007a1b8c2d3e4f5a6b7c8d"}`
	if err := os.WriteFile(filepath.Join(f.dataDir, filepath.FromSlash(RowPath(memories, parsed))), []byte(v1Doc), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = filepath.WalkDir(f.dataDir, func(p string, _ fs.DirEntry, err error) error {
		if err == nil {
			_ = os.Chtimes(p, old, old)
		}
		return nil
	})
	want, err := f.OldRows(ctx, row.FormatVersion)
	if err != nil {
		t.Fatal(err)
	}
	if want[memories] != 1 {
		t.Fatalf("OldRows %v, want 1 old memory", want)
	}
	asks := 0
	count := func(step string, known *KnownOldRows, keep string, wantRead, wantKnown int64) {
		t.Helper()
		read, took := oldRowsRead.Load(), oldRowsKnown.Load()
		got, err := f.OldRowsKept(ctx, row.FormatVersion, keep, func() *KnownOldRows { asks++; return known })
		if err != nil {
			t.Fatal(err)
		}
		if n := oldRowsRead.Load() - read; n != wantRead {
			t.Fatalf("%s: read %d files, want %d", step, n, wantRead)
		}
		if n := oldRowsKnown.Load() - took; n != wantKnown {
			t.Fatalf("%s: took %d table folders from what is known, want %d", step, n, wantKnown)
		}
		if got[memories] != want[memories] || len(got) != len(want) {
			t.Fatalf("%s: counted %v, OldRows %v", step, got, want)
		}
	}
	keep := filepath.Join(t.TempDir(), "oldrows.gob")
	known := knownOf(t, f, time.Now())
	count("known", known, keep, 0, 1)
	before := asks
	count("kept from the known counts", nil, keep, 0, 0)
	if asks != before {
		t.Fatal("every table folder was kept, and what is known was still asked (a git process in the real count)")
	}

	other := *known
	other.Below = row.FormatVersion + 1
	count("known for another format", &other, "", 13, 0)
	tooOld := *known
	tooOld.At = old.Add(oldRowsSettle / 2) // the files are not older than it by the settle time
	count("known before the files settled", &tooOld, "", 13, 0)

	extra := newID(t)
	apply(t, f, store.Change{Row: g.row(extra, "added after the read", hlc.HLC{})})
	_ = os.Chtimes(filepath.Join(f.dataDir, filepath.FromSlash(RowPath(memories, extra))), old, old)
	count("a file the read did not have", known, "", 14, 0)
	if err := os.Remove(filepath.Join(f.dataDir, filepath.FromSlash(RowPath(memories, extra)))); err != nil {
		t.Fatal(err)
	}
	count("the same files again", known, "", 0, 1)

	// as many files as the read had, but not the same: one row swapped
	// for another
	gone := filepath.Join(f.dataDir, filepath.FromSlash(RowPath(memories, extra)))
	apply(t, f, store.Change{Row: g.row(extra, "swapped in", hlc.HLC{})})
	_ = os.Chtimes(gone, old, old)
	files, _, err := f.scan()
	if err != nil {
		t.Fatal(err)
	}
	for rel := range files {
		if rel != filepath.ToSlash(RowPath(memories, extra)) && rel != filepath.ToSlash(RowPath(memories, parsed)) {
			if err := os.Remove(filepath.Join(f.dataDir, filepath.FromSlash(rel))); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	count("one file swapped for another", known, "", 13, 0)

	fresh := knownOf(t, f, time.Now())
	if err := os.Chtimes(filepath.Join(f.dataDir, filepath.FromSlash(RowPath(memories, parsed))), time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	count("a file changed after the read", fresh, "", 13, 0)
}

// TestOldRowsSumsAreFNV: the sums OldRowsKept keeps and compares are
// hash/fnv's 64-bit FNV-1a over the same bytes, computed without a hasher
// or a copy of each name (devco:D-1135): a kept file written before stays
// valid.
func TestOldRowsSumsAreFNV(t *testing.T) {
	t.Parallel()
	for i, rel := range []string{"", "memories/mem_01.json", "tasks/" + strings.Repeat("é", 40) + ".json"} {
		size, mtime := uint64(i*977+3), uint64(1_765_000_000_123_456_789+i)
		h := fnv.New64a()
		var buf [8]byte
		_, _ = h.Write([]byte(rel))
		binary.LittleEndian.PutUint64(buf[:], size)
		_, _ = h.Write(buf[:])
		binary.LittleEndian.PutUint64(buf[:], mtime)
		_, _ = h.Write(buf[:])
		if got := fnvUint64(fnvUint64(fnvString(fnvOffset, rel), size), mtime); got != h.Sum64() {
			t.Fatalf("%q: sum %x, hash/fnv %x", rel, got, h.Sum64())
		}
		n := fnv.New64a()
		_, _ = n.Write([]byte(rel))
		if got := NameSum(7, rel); got != 7+n.Sum64() {
			t.Fatalf("%q: NameSum %x, want %x", rel, got, 7+n.Sum64())
		}
	}
}
