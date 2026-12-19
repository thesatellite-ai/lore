package engine

// moved_leftover.go — the copy a move left behind (devco:D-749).
//
// A move writes the row at its new place with a `moves` entry in _o
// (moved_from = the place it left), then a tombstone where it was. When the
// tombstone has not reached this checkout yet (the move ran in another
// clone, or this clone is still on the lore 0.1.17 format and has not
// pulled the migration), the old place still holds a live copy. Without
// this rule every lookup of the id was E_AMBIGUOUS_ID and every list showed
// the row twice; in a 0.1.17-format clone neither fix the hint named (row
// move, lore fix) can run, so no listed row could be read by id.
//
// The move record says which copy is the row: the one that names the other
// place as where it was moved from. That copy answers (show, edit, move…)
// and the leftover is not listed, as long as the leftover is not newer
// than the move (an edit made there after the move, by an older lore, is
// real work: both copies then stay visible and E_AMBIGUOUS_ID names them,
// so `lore migrate run` / `lore fix` merges it into the moved copy).
//
//	repo: mem_x (live, pre-move)    me: mem_x (live, moves[-1].moved_from = repo)
//	  show --id mem_x  ─▶ me's copy        list ─▶ one row, [me]

import (
	"context"
	"encoding/json"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/thesatellite-ai/lore/model/canon"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
)

// lastMovedFrom is the moved_from of the newest entry of r's _o moves list:
// the place r was last moved out of, "" when r was never moved.
func lastMovedFrom(r row.Row) string {
	if r.Origin.IsZero() {
		return ""
	}
	ms, err := canon.Members(r.Origin.Raw())
	if err != nil {
		return ""
	}
	for _, m := range ms {
		if m.Key != originMoves {
			continue
		}
		list, lerr := canon.Elements(m.Raw)
		if lerr != nil || len(list) == 0 {
			return ""
		}
		entry, eerr := canon.Members(list[len(list)-1])
		if eerr != nil {
			return ""
		}
		for _, f := range entry {
			if f.Key != moveFrom {
				continue
			}
			var from string
			if json.Unmarshal(f.Raw, &from) != nil {
				return ""
			}
			return from
		}
		return ""
	}
	return ""
}

// leftoverOf reports whether old (held in place at) is the copy a move of
// moved left behind: moved was last moved out of at, and old is not newer
// than moved (no edit was made to it after the move).
func (e *Engine) leftoverOf(at store.Source, old, moved row.Row) bool {
	from := lastMovedFrom(moved)
	if from == "" || (from != e.placeOf(at) && from != string(at)) {
		return false
	}
	return old.HLC.Compare(moved.HLC) <= 0
}

// dropMoveLeftovers removes from live (two or more live copies of one id)
// every copy another copy's move left behind (leftoverOf), so the moved
// copy answers alone.
func (e *Engine) dropMoveLeftovers(live []copyHit) []copyHit {
	out := make([]copyHit, 0, len(live))
	for i, h := range live {
		left := false
		for j, m := range live {
			if i != j && e.leftoverOf(h.src, h.row, m.row) {
				left = true
				break
			}
		}
		if !left {
			out = append(out, h)
		}
	}
	if len(out) == 0 {
		return live // copies that each name the other: no owner can be told
	}
	return out
}

// hideMoveLeftovers drops from rows (one store's list of table) the rows a
// move to another attached store left behind: that store lists the row
// (and the stale copies of a row another store holds newer, staleCopyOf). A
// store that cannot be read is passed over (its rows were not moved here
// as far as this read can tell).
func (e *Engine) hideMoveLeftovers(ctx context.Context, source store.Source, table row.Table, rows []row.Row) []row.Row {
	if len(rows) == 0 || len(e.order) < 2 || table == "" {
		return rows
	}
	byID := make(map[ids.AnyID]int, len(rows))
	for i, r := range rows {
		byID[r.ID] = i
	}
	drop := map[int]bool{}
	loc := e.stores[source].Location
	var others []store.Source
	for _, name := range e.lookupStores(table) {
		if name != source && (loc == "" || e.stores[name].Location != loc) {
			others = append(others, name)
		}
	}
	for k, view := range e.readTableViews(ctx, others, table) {
		name := others[k]
		if view.err != nil {
			continue
		}
		for _, sr := range view.rows {
			i, ok := byID[sr.ID]
			if !ok || sr.Deleted || sr.Table != table || drop[i] {
				continue
			}
			moved, derr := decode(ctx, sr)
			if derr != nil {
				continue
			}
			// devco:D-929: a stale copy of one row (stale_copy.go) is
			// listed at its newest copy, as a move leftover at the moved one
			if e.leftoverOf(source, rows[i], moved) || e.staleCopyOf(ctx, source, rows[i], name, moved) {
				drop[i] = true
			}
		}
	}
	if len(drop) == 0 {
		return rows
	}
	out := make([]row.Row, 0, len(rows)-len(drop))
	for i, r := range rows {
		if !drop[i] {
			out = append(out, r)
		}
	}
	return out
}

// tableView is one store's readTableView of a table.
type tableView struct {
	rows []store.Row
	err  error
}

// readTableViewsMax caps the stores readTableViews reads at once.
const readTableViewsMax = 8

// readTableViews is readTableView of table in each of names, in names'
// order. Under WithConcurrentReads the stores are read at once (at most
// the CPUs Go may use, capped at readTableViewsMax), else one after
// another; the rows are the same either way.
//
// Why (devco:D-1156, bug hunt H-415): hideMoveLeftovers reads every other
// attached store's table on each List, one after another; with the row
// caches empty (lore sync after an upgrade, emptied caches) each is a read
// of row files from git, and a list of one folder of shape A's 21 read
// the other 20 in turn (0.95 s of a lore sync bringing one row). The
// first reads of a command stay in order (concurrent_reads.go).
func (e *Engine) readTableViews(ctx context.Context, names []store.Source, table row.Table) []tableView {
	out := make([]tableView, len(names))
	workers := min(runtime.GOMAXPROCS(0), readTableViewsMax, len(names))
	if workers <= 1 || !concurrentReads(ctx) {
		for i, name := range names {
			out[i].rows, out[i].err = e.readTableView(ctx, name, table) // only looked at: no copy
		}
		return out
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(names) {
					return
				}
				out[i].rows, out[i].err = e.readTableView(ctx, names[i], table) // only looked at: no copy
			}
		}()
	}
	wg.Wait()
	return out
}
