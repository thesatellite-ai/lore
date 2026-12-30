package git

// heldrow.go — the held changes of one row id (devco:D-1185, bug hunt
// H-446). A lookup by id reads the clone's files: where a removal of a row
// is held back, the file is gone although every read still serves the
// row's last accepted version, so the lookup said "no such row" while a
// list showed it. HeldByID says, for an id, which folder's reads still
// serve it and what the files say:
//
//	Served  Gone   what happened
//	true    true   a held removal: the row is read, its file is not there
//	true    false  a held edit: the file holds the refused version
//	false   false  a held new row: its file is there, no read serves it

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
)

// HeldRow is one held change of a row id: the hold, the store folder the
// file is in, and what a read of that folder answers.
type HeldRow struct {
	HeldChange
	// Folder is the data folder (rowfs folder name) of the row file.
	Folder string
	// Served: the folder's reads serve an accepted, live version.
	Served bool
	// Gone: the row file is missing, a tombstone or in the trash.
	Gone bool
	// PutBack is the next step of a held removal ("" for any other hold):
	// the commands that put the file back, and the one that shows it.
	PutBack string
}

// Removal reports a held removal: reads serve the row, its file is gone.
func (h HeldRow) Removal() bool { return h.Served && h.Gone }

// putBack is the way out of the held removal h in this clone, whose
// accepted version is blob want. Only h's file is put back: a revert would
// take back the commit's other changes too, and git refuses one of a merge
// (as undoMerged). A write with lore is refused while the hold lasts, a
// delete included, so that comes after.
func (b *Backend) putBack(ctx context.Context, h HeldChange, want string) string {
	git := "git -C " + b.work + " "
	show := "`" + git + "show " + h.Short() + "` shows the removal"
	src := b.parentHolding(ctx, h, want)
	if src == "" {
		return show // no parent has it (a rewritten history): an admin's to settle
	}
	return "to put the file back: `" + git + "checkout " + src + " -- " + h.Path + " && " + git + "commit --quiet -m undo-held-removal && lore sync`" +
		" (an admin who wants it gone deletes it with lore after that); " + show
}

// parentHolding is the parent of h's commit, as a revision git takes, that
// has h's file at blob want; "" when none has.
func (b *Backend) parentHolding(ctx context.Context, h HeldChange, want string) string {
	for i := 1; ; i++ {
		rev := h.Short() + "^" + strconv.Itoa(i)
		if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"rev-parse", "--verify", "--quiet", rev}}); err != nil {
			return "" // no such parent: every one was looked at
		}
		if id, err := b.git.run(ctx, call{dir: b.work, args: []string{"rev-parse", "--verify", "--quiet", rev + ":" + h.Path}}); err == nil && trimmed(id) == want {
			return rev
		}
	}
}

// HeldByID is the held changes of row id in every folder of the clone, by
// path; none for a store that is no clone. An accepted version this clone
// cannot read is an error, never "not served".
func (b *Backend) HeldByID(ctx context.Context, id ids.AnyID) ([]HeldRow, error) {
	if err := b.usable(ctx); err != nil {
		return nil, err
	}
	h, err := b.head(ctx)
	if err != nil {
		return nil, err
	}
	a, err := b.rowAuthorityOf(ctx, h)
	if err != nil || a == nil {
		return nil, err
	}
	var out []HeldRow
	for p, hc := range a.held {
		if hc.ID != id.String() {
			continue
		}
		folder, _, ok := b.folder.Layout().SplitRowPath(p)
		if !ok {
			continue
		}
		r := HeldRow{HeldChange: hc, Folder: folder}
		want := a.trusted[p]
		if zeroBlob(want) {
			want = "" // accepted as absent
		}
		got, gerr := b.rowAtBlob(ctx, want, row.Table(hc.Table), id)
		switch {
		case errors.Is(gerr, store.ErrNotFound): // no accepted version
		case gerr != nil:
			return nil, gerr
		default:
			r.Served = !got.Deleted
		}
		if r.Gone, err = rowFileGone(filepath.Join(b.work, filepath.FromSlash(p))); err != nil {
			return nil, err
		}
		if r.Removal() {
			r.PutBack = b.putBack(ctx, hc, want)
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// MayHold is false when the roster replay this process already read for
// the clone holds nothing of row id back: HeldByID then has nothing to
// say, and a command that just read the clone asks git nothing more. It
// is true when no replay was read yet.
func (b *Backend) MayHold(id ids.AnyID) bool {
	authorityCache.Lock()
	a := authorityCache.byWork[b.work]
	authorityCache.Unlock()
	if a == nil {
		rowViews.Lock()
		a = rowViews.byWork[b.work]
		rowViews.Unlock()
	}
	if a == nil {
		return b.mode == modeClone
	}
	for _, h := range a.held {
		if h.ID == id.String() {
			return true
		}
	}
	return false
}

// rowFileGone reports whether the row file at path is missing, a tombstone
// or a row in the trash. A file that is no JSON is there, not gone.
func rowFileGone(path string) (bool, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // a row file of lore's own store clone
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, errs.FileIO("read", path, err)
	}
	var d rosterDoc
	if json.Unmarshal(bytes.TrimSpace(row.TrimBOM(raw)), &d) != nil {
		return false, nil
	}
	return d.deleted(), nil
}
