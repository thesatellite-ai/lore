package git

// clonemirror.go — a store clone's reads take unchanged rows from the row
// mirror (devco:D-1130, bug hunt H-392).
//
// Why: the row mirror (store.RowMirror, perf3) keeps each decoded row file
// under its blob id in lore's cache, and a code repo's reads took every
// unchanged row from it; a store clone's read (readCommits) did not, so
// every command that read a store folder the repo attaches read each row's
// blob from git and decoded it again: lore doctor's shared read of the
// attached stores, ~15 s of CPU and ~2 GB at 80,000 rows, ~1.3 s of a
// 3 s doctor on a store of 21 folders, on every run though no row changed.
//
//	names at HEAD ─▶ the clone's one listing (blob id per path, clonereads)
//	              ─▶ mirror.Lookup(table, path ─▶ blob id)
//	                   held under the same blob id ─▶ that row, no git read
//	                   else ─▶ cat-file + decode ─▶ mirror.Keep
//
// A row is taken only for the very same blob id, so what a read returns is
// byte for byte what git holds at HEAD; a held change (authority) is read
// by its own blob id as before, never through the mirror.

import (
	"context"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
)

// mirroredRead is what the row mirror gave a read: the rows it held, by
// name, the blob id of every name it was asked for (the rows read from
// git are kept under it), and the mirror (nil when none was used).
type mirroredRead struct {
	m      store.RowMirror
	rows   map[string]store.Row
	blobOf map[string]string
}

// mirrorRows looks names (each "<h>:<path>", rels the folder-relative path
// and roots the clone path of each name) up in the row mirror the caller
// handed down for b (store.WithRowMirror). Best effort: no mirror, no kept
// listing at h or a failed lookup answers fewer rows, and those are read
// from git.
func (b *Backend) mirrorRows(ctx context.Context, h string, names []string, rels, roots map[string]string) mirroredRead {
	m := store.RowMirrorFor(ctx, b)
	if m == nil || len(names) == 0 || !b.isCloneTop() {
		return mirroredRead{}
	}
	blobs, ok, err := b.listedBlobs(ctx, h)
	if err != nil || !ok {
		return mirroredRead{}
	}
	out := mirroredRead{m: m, blobOf: make(map[string]string, len(names))}
	want := map[row.Table]map[string]string{} // table ─▶ rel ─▶ blob id
	nameOf := map[string]string{}             // rel ─▶ name
	for _, name := range names {
		if !strings.HasPrefix(name, h+":") {
			continue // a held change, read by its own blob id
		}
		blob := blobs[roots[name]]
		table, _, ok := rowfs.ParseRowPath(rels[name])
		if blob == "" || !ok {
			continue
		}
		out.blobOf[name] = blob
		if want[table] == nil {
			want[table] = map[string]string{}
		}
		want[table][rels[name]] = blob
		nameOf[rels[name]] = name
	}
	for table, w := range want {
		got, err := m.Lookup(ctx, table, w)
		if err != nil {
			continue // the files are read instead
		}
		for rel, r := range got {
			if name, ok := nameOf[rel]; ok && w[rel] == out.blobOf[name] {
				if out.rows == nil {
					out.rows = map[string]store.Row{}
				}
				out.rows[name] = r
			}
		}
	}
	return out
}
