package git

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/store"
)

// homeFiles maps every file under dir to the sha256 of its content.
func homeFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, rerr := os.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		sum := sha256.Sum256(raw)
		out[p] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// sameFiles fails naming every file added, removed or changed.
func sameFiles(t *testing.T, what string, before, after map[string]string) {
	t.Helper()
	for p, h := range after {
		if before[p] != h {
			t.Errorf("%s wrote %s", what, p)
		}
	}
	for p := range before {
		if _, ok := after[p]; !ok {
			t.Errorf("%s removed %s", what, p)
		}
	}
}

// TestDryRunKeepsItsAnswersInMemory is bug hunt H-407 (devco:D-1144): a
// --dry-run over a clone whose files settled more than statusSettle ago
// wrote the kept git status answer (<home>/cache/authority/<clone>.gob.status)
// and could write the authority replay: a dry run writes no file. The
// settle clock is faked by ageing the files (ageTree), so the kept answer
// is due on every run, not only on a slow machine. On a dry run's ctx the
// answers are used and kept in memory; a real run still keeps them on disk.
func TestDryRunKeepsItsAnswersInMemory(t *testing.T) {
	g, ctx := newGen(t), context.Background()
	dry := WithKeepInMemory(ctx)
	home := t.TempDir()
	b, err := OpenClone(ctx, newRemote(t, true), filepath.Join(t.TempDir(), "clones", "host", "store"), rowfs.FolderRoot, store.OpenOptions{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	write(t, b, store.Change{Row: g.row(newID(t), "first", hlc.HLC{})})
	ageTree(t, b.Dir())
	if _, err := b.HandChanges(dry); err != nil { // takes the aged stat into the index
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * time.Minute)
	if err := os.Chtimes(b.statusFiles(ctx)[0], old, old); err != nil {
		t.Fatal(err)
	}

	// the git status answer: used and kept in memory, never written
	forgetKeptStatuses()
	before := homeFiles(t, home)
	calls := countGit(t, b)
	for i := range 2 {
		if rep, err := b.HandChanges(dry); err != nil || len(rep.Rows) != 0 {
			t.Fatalf("dry run %d: %+v %v", i, rep, err)
		}
	}
	sameFiles(t, "a dry run's git status", before, homeFiles(t, home))
	if _, err := os.Stat(b.statusFilePath()); !os.IsNotExist(err) {
		t.Fatalf("a dry run kept its git status at %s (%v)", b.statusFilePath(), err)
	}
	if n := calls(" status "); n != 1 {
		t.Fatalf("two dry reads in one process ran git status %d times, want 1 (the answer is kept in memory)", n)
	}
	forgetKeptStatuses()
	if _, err := b.HandChanges(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(b.statusFilePath()); err != nil {
		t.Fatalf("a real read over the settled clone kept no status on disk, so the dry run proved nothing: %v", err)
	}

	// the authority replay: a dry run's save writes no file
	head, err := b.head(ctx)
	if err != nil {
		t.Fatal(err)
	}
	a, err := b.authorityOf(ctx, head)
	if err != nil || a == nil {
		t.Fatalf("replay: %v %v", a, err)
	}
	p := b.authorityPath()
	for _, s := range []string{"", authorityRowsSuffix, authorityViewSuffix, authorityBaseSuffix} {
		_ = os.Remove(p + s)
	}
	b.saveAuthority(dry, a)
	for _, s := range []string{"", authorityRowsSuffix, authorityViewSuffix, authorityBaseSuffix} {
		if _, err := os.Stat(p + s); !os.IsNotExist(err) {
			t.Fatalf("a dry run saved the replay at %s (%v)", p+s, err)
		}
	}
	b.saveAuthority(ctx, a)
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("a real run saved no replay: %v", err)
	}
}

// TestKeepAnswersInMemoryIsProcessWide is the CLI's switch for a --dry-run
// (app/dryrunkeep.go): a store opened on a context of its own keeps its
// answers in memory too, until the switch is lifted.
func TestKeepAnswersInMemoryIsProcessWide(t *testing.T) {
	ctx := context.Background()
	if KeepInMemory(ctx) {
		t.Fatal("a plain ctx keeps its answers in memory")
	}
	lift := KeepAnswersInMemory()
	if !KeepInMemory(ctx) {
		lift()
		t.Fatal("the process switch did not reach a plain ctx")
	}
	lift()
	if KeepInMemory(ctx) {
		t.Fatal("the lifted switch still holds")
	}
}
