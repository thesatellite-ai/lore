package rowfs

import (
	"context"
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
		got, err := f.OldRowsKept(ctx, row.FormatVersion, keep)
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
