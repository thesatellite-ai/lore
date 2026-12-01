package wire

// movedshare.go — a move out of a client repo records the overlap it
// creates as already shared (#226). Rows kept in a client repo were often
// written from the notes that now move out; once those notes are internal,
// every kept row quoting them "quotes an internal note" and the leak guard
// refused each edit of it, though the client repo held that text all
// along. The move itself knows which text that is:
//
//	move ok, source the repo of a client repo, target another store
//	  ─▶ the text rule run over each kept repo row's prose against the
//	     moved rows (leakcheck.Check, the guard's own matcher)
//	  ─▶ one text allow per (moved row, passage) in the moved row's new
//	     store, staged in the move's own batch (one commit), reason
//	     movedShareReason, skipped when the store already holds it
//
// The allow covers that passage only (ResolveTextAllows): a kept row
// growing into other words of the moved note blocks as before, and
// `lore secrets allow list` / `lore doctor` list each one.

import (
	"context"
	"strconv"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// movedShareReason is the reason of an allow a move recorded.
const movedShareReason = "already in the client repo: a row kept there held this text when the note moved out of it with lore move"

// movedFromRepo are the rows of refs whose store is the repo store, read
// before the move (a ref without a store is looked up).
func movedFromRepo(ctx context.Context, st *state, refs []engine.Ref) map[string]bool {
	out := map[string]bool{}
	for _, r := range refs {
		src := r.Store
		if src == "" {
			s, _, err := st.eng.Get(ctx, r)
			if err != nil {
				continue
			}
			src = s
		}
		if src == store.SourceRepo {
			out[r.ID.String()] = true
		}
	}
	return out
}

// stageMovedOverlap stages, in the move's batch (ctx is staging), one text
// allow in to for each passage a row kept in the repo shares with a row
// of moved that left the repo (fromRepo), when this repo is a client repo.
// It returns the move's note line ("" when it recorded nothing).
func (a *App) stageMovedOverlap(ctx context.Context, st *state, to store.Source, moved []row.Row, fromRepo map[string]bool) (string, error) {
	if to == store.SourceRepo || len(fromRepo) == 0 || a.opts.RepoIsClient == nil {
		return "", nil
	}
	if client, err := a.opts.RepoIsClient(ctx); err != nil || !client {
		return "", nil // recording is a convenience: an unknown situation records nothing, the guard still checks
	}
	var notes []leakcheck.IndexRow
	gone := map[string]bool{}
	for _, r := range moved {
		gone[r.ID.String()] = true
		if fromRepo[r.ID.String()] {
			notes = append(notes, leakIndexRows([]row.Row{r}, r.Table, to, "", nil, false)...)
		}
	}
	if len(notes) == 0 {
		return "", nil
	}
	idx := leakcheck.NewIndex(notes, nil)
	var items []leakcheck.Item
	for _, t := range CoreTables() {
		rows, err := st.eng.List(ctx, store.SourceRepo, t)
		if err != nil {
			return "", err
		}
		for _, r := range rows {
			if r.Deleted || gone[r.ID.String()] {
				continue
			}
			for _, f := range leakTextFields {
				if s := fieldText(r, f); s != "" && !leakIsGitCopy(t, f) {
					items = append(items, leakcheck.Item{Where: r.ID.String(), Content: []byte(s)})
				}
			}
		}
	}
	if len(items) == 0 {
		return "", nil
	}
	have, err := movedShareExisting(ctx, st, to)
	if err != nil {
		return "", err
	}
	n := 0
	for _, f := range leakcheck.Check(items, idx, leakcheck.Options{}) {
		if f.Rule != leakcheck.RuleText || f.Hash == 0 {
			continue
		}
		k := f.RowID + "\x00" + strconv.FormatUint(uint64(f.Hash), 10)
		if have[k] {
			continue
		}
		have[k] = true
		id, err := ids.ParseAny(f.RowID)
		if err != nil {
			continue // the index holds only the moved rows' own ids
		}
		note, err := value.RefOf(id)
		if err != nil {
			return "", err
		}
		fields := map[string]value.Value{textAllowRowID: note, textAllowHash: value.Int(int64(f.Hash))}
		for k, v := range map[string]string{textAllowField: movedShareField, textAllowRule: leakcheck.TextAllowRule, textAllowReason: movedShareReason} {
			if fields[k], err = value.TextOf(v); err != nil {
				return "", err
			}
		}
		if _, err = st.eng.Create(ctx, to, schema.TableSecretAllows, fields); err != nil {
			return "", err
		}
		n++
	}
	if n == 0 {
		return "", nil
	}
	return plural(n, "passage") + " the rows kept in this client repo share with the moved rows recorded as already shared (text allows in " + string(to) + "; lore secrets allow list shows them, lore secrets allow rm --id <id> removes one)", nil
}

// movedShareField is the field a text allow names (opssettings
// textAllowField): any text field of the note.
const movedShareField = "text"

// textAllowField is the secret_allows field naming what the allow covers.
const textAllowField = "field"

// movedShareExisting are the (note, hash) pairs of to's text allows that
// cover any file, so a move run again adds none twice.
func movedShareExisting(ctx context.Context, st *state, to store.Source) (map[string]bool, error) {
	rs, err := st.eng.List(ctx, to, schema.TableSecretAllows)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range rs {
		if r.Deleted || fieldText(r, textAllowRule) != leakcheck.TextAllowRule || fieldText(r, textAllowPath) != "" {
			continue
		}
		if h, ok := textAllowHashOf(r); ok {
			out[fieldText(r, textAllowRowID)+"\x00"+strconv.FormatUint(uint64(h), 10)] = true
		}
	}
	return out, nil
}
