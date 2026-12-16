package git

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestFetchStampNeverReadEmpty (devco:D-1079, hunt H-342): the clone's
// fetch stamp is read by the org link reader of every other command on
// the machine. It was rewritten in place (truncate, then write), so a
// reader that caught it between the two took the clone for one never
// fetched and, with the store lock busy for its own fetch, refused a live
// write during a migration with E_LINK_UNKNOWN "(never fetched)". Each
// stamp must replace the file (a new file renamed over it), and a reader
// running beside a stream of stamps must always parse one.
func TestFetchStampNeverReadEmpty(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	b := clone(t, newRemote(t, true), WithClock(func() time.Time { return now }))
	syncOK(t, b)
	stamp := filepath.Join(StateDirOf(b.work), FetchStampFile)
	before, err := os.Stat(stamp)
	if err != nil {
		t.Fatal(err)
	}
	b.stampFetch(ctx, b.work)
	after, err := os.Stat(stamp)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Fatal("the fetch stamp was rewritten in place: a concurrent reader can catch it empty")
	}

	var wg sync.WaitGroup
	done := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(done)
		for range 400 {
			b.stampFetch(ctx, b.work)
		}
	}()
	reads := 0
	for {
		select {
		case <-done:
			wg.Wait()
			if reads == 0 {
				t.Fatal("no read ran beside the stamps")
			}
			assertNoTemp(t, StateDirOf(b.work))
			return
		default:
		}
		if _, ok := readStamp(stamp); !ok {
			raw, _ := os.ReadFile(stamp)
			t.Fatalf("read %d caught the stamp as %q: a link read takes the clone for never fetched", reads, raw)
		}
		reads++
	}
}

// TestMaintStampNeverReadEmpty is the same for the maintenance stamp
// (devco:D-1079, the class of H-342): readStamp in a concurrent command
// must see the old time or the new one.
func TestMaintStampNeverReadEmpty(t *testing.T) {
	dir := t.TempDir()
	gitT(t, dir, "init", "--quiet", dir) // a clone: MarkMaintained never makes one (devco:D-1104)
	now := time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	MarkMaintained(dir, now)
	p := filepath.Join(StateDirOf(dir), MaintStampFile)
	before, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	MarkMaintained(dir, now.Add(time.Second))
	after, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Fatal("the maintenance stamp was rewritten in place: a concurrent reader can catch it empty")
	}
	if got, ok := readStamp(p); !ok || !got.Equal(now.Add(time.Second)) {
		t.Fatalf("stamp %v %v, want %v", got, ok, now.Add(time.Second))
	}
	assertNoTemp(t, StateDirOf(dir))
}

// assertNoTemp fails when a temp file of a state write is left in dir.
func assertNoTemp(t *testing.T, dir string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temp file %s left in %s", e.Name(), dir)
		}
	}
}
