package git

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/gitfast"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/store"
)

// TestHeadFilesReadTheCloneInBulk (devco:D-1110, hunt H-374): the leak
// index's full build lists a clone once (TreeFiles), keeps the files a
// folder holds (FolderRel) and reads them in chunks (FilesAt), each file
// exactly as the commit holds it.
func TestHeadFilesReadTheCloneInBulk(t *testing.T) {
	ctx := context.Background()
	b := clone(t, newRemote(t, true))
	g := newGen(t)
	var want []ids.AnyID
	for _, body := range []string{"one", "two", "three", "four", "five"} {
		id := newID(t)
		want = append(want, id)
		write(t, b, store.Change{Row: g.row(id, body, hlc.HLC{})})
	}
	h, err := b.head(ctx)
	if err != nil || h == "" {
		t.Fatalf("head: %q %v", h, err)
	}
	all, err := b.TreeFiles(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, p := range all {
		if _, ok := b.FolderRel(p); ok {
			rows = append(rows, p)
		}
	}
	if len(rows) != len(want) || !slices.Contains(all, rowfs.MarkerFile) {
		t.Fatalf("the clone lists %v, want the marker and %d row files of the folder", all, len(want))
	}
	old := headFilesChunk
	headFilesChunk = 2 // three reads for five files
	t.Cleanup(func() { headFilesChunk = old })
	docs, err := b.FilesAt(ctx, h, rows)
	if err != nil {
		t.Fatal(err)
	}
	var got []ids.AnyID
	for _, p := range rows {
		rel, _ := b.FolderRel(p)
		sr, derr := rowfs.DecodeRowFile(rel, docs[p])
		if derr != nil {
			t.Fatalf("%s: %v", p, derr)
		}
		got = append(got, sr.ID)
	}
	slices.SortFunc(got, func(x, y ids.AnyID) int { return compareID(x, y) })
	slices.SortFunc(want, func(x, y ids.AnyID) int { return compareID(x, y) })
	if !slices.Equal(got, want) {
		t.Fatalf("read rows %v, want %v", got, want)
	}
	if _, err := b.FilesAt(ctx, "HEAD", rows); err == nil {
		t.Fatal("FilesAt took a ref name, want a commit id only")
	}
	if _, err := b.TreeFiles(ctx, "main"); err == nil {
		t.Fatal("TreeFiles took a ref name, want a commit id only")
	}
}

// compareID orders ids by their text.
func compareID(x, y ids.AnyID) int {
	switch xs, ys := x.String(), y.String(); {
	case xs < ys:
		return -1
	case xs > ys:
		return 1
	}
	return 0
}

// TestBulkHeadReadInProcess is devco:D-1173 (bug hunt H-434): the leak
// index's full build read a clone's ~10,000 row files through the clone's
// kept `git cat-file --batch`, a git process on every cold commit check
// and ~0.18 s one blob after another. Where gitfast reads the clone, a
// bulk read now starts no git process and reads on a few goroutines, and
// every file reads exactly as git gives it. A path the commit does not
// hold leaves the read to git, which leaves it out as before.
func TestBulkHeadReadInProcess(t *testing.T) {
	b := clone(t, newRemote(t, true))
	g := newGen(t)
	n := bulkBlobs + 44
	changes := make([]store.Change, 0, n)
	for i := range n {
		changes = append(changes, store.Change{Row: g.row(newID(t), fmt.Sprintf("note %d of the in-process read", i), hlc.HLC{})})
	}
	write(t, b, changes...)
	plain := context.Background()
	h, err := b.head(plain)
	if err != nil || h == "" {
		t.Fatalf("head: %q %v", h, err)
	}
	all, err := b.TreeFiles(plain, h)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, p := range all {
		if _, ok := b.FolderRel(p); ok {
			rows = append(rows, p)
		}
	}
	want, err := b.FilesAt(plain, h, rows) // no gitfast Session: git reads them
	if err != nil || len(want) != n {
		t.Fatalf("git's read: %d files, %v", len(want), err)
	}

	s := gitfast.New()
	t.Cleanup(s.Close)
	ctx := gitfast.With(plain, s)
	asked := catFileInput(t, b)
	docs, err := b.FilesAt(ctx, h, rows)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != n {
		t.Fatalf("the in-process read gave %d files, want %d", len(docs), n)
	}
	for p, doc := range docs {
		if !bytes.Equal(doc, want[p]) {
			t.Fatalf("the in-process read gave %s as %q, want git's %q", p, doc, want[p])
		}
	}
	if _, runs := asked(); runs != 0 {
		t.Errorf("a bulk read of %d files gitfast reads ran %d git cat-file processes, want none", n, runs)
	}

	docs, err = b.FilesAt(ctx, h, append(slices.Clone(rows), "nowhere/memories/none.json"))
	if err != nil || len(docs) != n {
		t.Fatalf("a read naming a path the commit does not hold: %d files, %v; want the %d it holds", len(docs), err, n)
	}
	if _, runs := asked(); runs != 1 {
		t.Errorf("a read naming a path the commit does not hold ran %d git cat-file processes, want git's one read", runs)
	}
}
