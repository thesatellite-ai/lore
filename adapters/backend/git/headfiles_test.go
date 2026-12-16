package git

import (
	"context"
	"slices"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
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
