package gitfast

import (
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

// trimFill makes n files in dir, each a millisecond newer than the one
// before, and returns their names oldest first.
func trimFill(t *testing.T, dir string, n int) []string {
	t.Helper()
	base := time.Now().Add(-time.Hour)
	names := make([]string, n)
	for i := range names {
		names[i] = "answer-" + strconv.Itoa(i)
		p := filepath.Join(dir, names[i])
		if err := os.WriteFile(p, []byte("0"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := base.Add(time.Duration(i) * time.Millisecond)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	return names
}

// devco:D-1060 (bug hunt H-323): another lore process removes cache files
// between the folder listing and the look at each file. The listing is
// longer than the limit, the files still there are fewer: the trim sliced
// by the difference and panicked (slice bounds out of range [:-n]).
func TestTrimOldestListedFilesGone(t *testing.T) {
	const keep = 8
	dir := t.TempDir()
	names := trimFill(t, dir, keep+2)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range names[:4] { // the other process trimmed these meanwhile
		if err := os.Remove(filepath.Join(dir, n)); err != nil {
			t.Fatal(err)
		}
	}
	trimOldest(dir, entries, keep) // must not panic
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != keep-2 {
		t.Errorf("%d files left, want the %d still there untouched (fewer than the limit: nothing to trim)", len(left), keep-2)
	}
}

// The trim keeps the newest files and removes the oldest, also when some
// of the listed ones are gone already.
func TestTrimOldestKeepsNewest(t *testing.T) {
	const keep = 8
	dir := t.TempDir()
	names := trimFill(t, dir, keep+6)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, names[0])); err != nil { // gone since the listing
		t.Fatal(err)
	}
	trimOldest(dir, entries, keep)
	for i, n := range names {
		_, err := os.Stat(filepath.Join(dir, n))
		if kept, want := err == nil, i >= len(names)-keep; kept != want {
			t.Errorf("%s (file %d of %d, oldest first): kept=%v, want %v", n, i+1, len(names), kept, want)
		}
	}
}

// Many writers put into one cache folder at its limit at once, as the
// lore processes of one lore home do: every write trims the folder while
// the others rename temporary files in and remove the oldest. No writer
// may panic, and the folder ends at its limit or under.
func TestPutFileManyWritersTrimTogether(t *testing.T) {
	dir := t.TempDir()
	trimFill(t, dir, persistKeep)
	const writers, puts = 8, 150
	var wg sync.WaitGroup
	for w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range puts {
				putFile(filepath.Join(dir, "w"+strconv.Itoa(w)+"-"+strconv.Itoa(i)), []byte("0"))
			}
		}()
	}
	wg.Wait()
	putFile(filepath.Join(dir, "last"), []byte("0")) // a write with no one beside it trims fully
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) > persistKeep {
		t.Errorf("%d files left after the last write, want at most %d", len(left), persistKeep)
	}
}
