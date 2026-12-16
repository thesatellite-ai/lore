package host

// live_backend.go — the repo store's backend with refs/lore/live in front
// of it for the live kinds (LORE_TEAM_SPEC F1, F2; ported from saas/cmd/cli
// live_core.go):
//
//   - Get / Read: a row of a live-readable table is read from the local live
//     ref (fetched and integrated by the run's prepare) and from the branch
//     copy; when both exist the higher HLC wins, a tie is the live copy.
//   - Write: logic/rowroute decides as in v0.1.17 — a live row stays live, a
//     branch row's edit stays with the code, a new row of a live kind goes
//     live. Live rows are one compare-and-swap commit on the local live ref;
//     the run's finish pushes it.
//
// The default-branch read-through of rows that landed on origin/<default>
// before this checkout pulled is live_landed.go (Get and Write's expect;
// not the list Read). Not ported yet: the fenced coordination collector
// (coord host).

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/adapters/live"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/canonjson"
	"github.com/thesatellite-ai/lore/logic/rowroute"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/wire"
)

// A cursor issued by liveBackend: prefix, the live ref's commit, separator,
// then the wrapped backend's cursor. Any other cursor reads from the start.
const (
	liveCursorPrefix = wire.LiveCursorPrefix
	liveCursorSep    = wire.LiveCursorSep
)

// liveAnonymousWriter stamps an agent's live block (D8: an agent never
// appears in a live hlc; the stamp only breaks ties).
const liveAnonymousWriter = "agent"

// liveFlagTables take --live / --no-live (PENDING-60): their rows may sit
// on the live ref though the table is no live kind, so they are read there.
var liveFlagTables = map[row.Table]bool{
	schema.TableTasks: true, schema.TableRules: true, schema.TableMemories: true,
}

// companionTables are supporting tables whose NEW rows ride live with the
// content row that needs them (FLAG6, PASS3-A-1). Task lists are one
// (F-MOVE-2): `task add` creates the "default" list on demand (and
// `secrets check` its "secrets" list) in the same run as a live task, so
// the list must reach a teammate with the task or its tasklist_id
// resolves nowhere there (E_NOT_FOUND on the next split or edit). Folder
// scopes are the same class: `rule|memory add --live --scope <dir>`
// creates the scope row on first use. A row no live row carries still
// goes to the branch at the end of the run.
var companionTables = map[row.Table]bool{
	schema.TableActors: true, schema.TableMetaKeys: true, schema.TableMetaValues: true,
	schema.TableTasklists: true, schema.TableScopes: true,
}

// refreshRidesLive are companion tables whose UPDATE of a row already in
// the branch's .lore/data is held like a new row when it is lore's own
// refresh (store.Change.Upkeep; devco:K-6). The writer's
// own actor copy is refreshed on its first write to a store (its origin
// stamp, a name that follows the source: wire/actor_source.go); on a live
// write that refresh rode to the branch and left ` M .lore/data/actors/…`
// after `lore task add`, which is documented to leave the working folder
// alone. Held, it rides live with the content row (landing with it later)
// or, when the run writes nothing live, goes to the branch as before.
var refreshRidesLive = map[row.Table]bool{schema.TableActors: true}

// liveBackend wraps the repo store's backend.
type liveBackend struct {
	inner store.Backend
	// top is the git top level (the session's key); folder the project's
	// live folder (`_root` or a monorepo subproject path).
	top    string
	folder string
	// h is the host (its LeakCheck runs on writes with no live session).
	h *liveHost
	// off: live rows are disabled (LORE_LIVE / LORE_SYNC off). The backend
	// then has no live overlay at all, but still checks F16 on every
	// branch write (noSessionLeakCheck).
	off bool
	// project is set once the repo store's folder holds .lore/ (see
	// hasProject); it never goes back, so the stat runs until then only.
	project atomic.Bool
}

var (
	_ store.Backend      = (*liveBackend)(nil)
	_ store.AuditJournal = (*liveBackend)(nil)
	_ wire.Unwrapper     = (*liveBackend)(nil)
)

// session is the run's prepared session (nil: no live overlay).
func (b *liveBackend) session(ctx context.Context) *liveSession {
	if b.off || !b.hasProject() {
		return nil
	}
	r := runFrom(ctx)
	if r == nil {
		return nil
	}
	return r.session(ctx, b.top)
}

// hasProject reports whether the repo store's folder is a lore project
// (.lore/ at or above it, below the git top: liveProjectRoot). FP-7: a
// repo with no lore data that a store links by its remote opens its repo
// store read-only; a read there must not open a live session, which takes
// the live lock, adds the tracking refspec to .git/config and fetches
// (.git/lore/fetch-stamp), all in a repo lore was never set up in. A
// write's implicit setup creates .lore/ during the open, before any
// session is asked for, so it keeps its overlay.
func (b *liveBackend) hasProject() bool {
	if b.project.Load() {
		return true
	}
	d, ok := b.inner.(dirBackend)
	if !ok || liveProjectRoot(d.Dir()) != "" {
		b.project.Store(true)
		return true
	}
	return false
}

// isLiveKind: a live kind by default, or one config turned off (an existing
// live row of it is still read and edited live, rule 4).
func isLiveKind(s *liveSession, t row.Table) bool {
	_, ok := s.cfg.Defaults[string(t)]
	return ok
}

// liveReadable: rows of t are read from the live ref too.
func liveReadable(s *liveSession, t row.Table) bool {
	return isLiveKind(s, t) || companionTables[t] || liveFlagTables[t]
}

// liveChosen: the operation's --live names t (store.LiveChoice on ctx).
func liveChosen(ctx context.Context, t row.Table) bool {
	return store.LiveChoiceFrom(ctx).For(t) == store.LiveOn
}

// liveRequest is the routing input: --live / --no-live plus live.defaults.
func liveRequest(ctx context.Context, s *liveSession) rowroute.Request {
	req := rowroute.Request{Defaults: s.cfg.Defaults}
	c := store.LiveChoiceFrom(ctx)
	switch c.Mode {
	case store.LiveOn:
		req.Choice, req.ChoiceTable = rowroute.ChoiceLive, string(c.Table)
	case store.LiveOff:
		req.Choice, req.ChoiceTable = rowroute.ChoiceNoLive, string(c.Table)
	case store.LiveDefault:
	}
	// BRANCH_LAYERS 4 (code-repo mode): on an isolated code branch a new
	// row of a live kind stays with the code; --no-layer keeps today's.
	if f := s.h.cfg.BranchIsolated; f != nil && !store.NoLayer(ctx) {
		req.Isolated = f(ctx)
	}
	return req
}

// liveFiles is the local live ref's commit ("" before the first write) and
// the folder's rows. An undecodable row is an error, never "absent".
func (b *liveBackend) liveFiles(ctx context.Context, s *liveSession) (string, map[live.RowKey]live.File, error) {
	oid, ok, err := s.ref.Repo.ResolveRef(ctx, s.ref.Name)
	if err != nil {
		return "", nil, err
	}
	if !ok {
		return "", map[live.RowKey]live.File{}, nil
	}
	if rows, hit := s.decoded.get(oid, b.folder); hit {
		return oid, rows, nil
	}
	tree, err := s.ref.ReadTree(ctx, oid)
	if err != nil {
		return "", nil, err
	}
	rows, bad := tree.Rows(b.folder)
	if len(bad) > 0 {
		paths := make([]string, 0, len(bad))
		for p := range bad {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		return "", nil, fmt.Errorf("unreadable live rows: %s (first: %w)", strings.Join(paths, ", "), bad[paths[0]])
	}
	s.decoded.put(oid, b.folder, rows)
	return oid, rows, nil
}

// liveDecoded is a session's decoded live rows of one live ref commit,
// per live folder (B1-10: engine.Get per row of a 5000-row lore.db decoded
// the whole live tree on every call, minutes of CPU in lore fix). A commit
// id names fixed content, so an entry never goes stale: the ref moving to
// another commit is a miss and replaces it. The maps it hands out are
// shared and read-only (no caller of liveFiles changes the map or a
// file's body; liveStoreRow clones the body before use).
type liveDecoded struct {
	mu      sync.Mutex
	oid     string
	folders map[string]map[live.RowKey]live.File
	// stored holds each live file of oid already turned into its backend
	// row (liveStoreRow: clone, encode, decode, encode again). One command
	// reads the live rows several times (the cache refresh, the policy and
	// actor lookups, the write's checks), all while it holds the live lock;
	// converting every live row on every read made ten agent sessions in
	// one clone queue for seconds behind each other (D-159). Same lifetime
	// as folders: a new commit drops it.
	stored map[live.RowKey]store.Row
	// purgedAt / purged are the purged-id list of commit purgedAt (D-217):
	// engine.Get asks for it on every row read, and each ask read every
	// blob of the live tree again (task search on 2,400 live tasks: 3 s of
	// a 3.4 s run). A commit names fixed content, so it never goes stale.
	purgedAt string
	purged   map[string]bool
}

// purgedOf returns commit oid's purged ids, when held. The map is shared
// and read-only.
func (d *liveDecoded) purgedOf(oid string) (map[string]bool, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.purged, d.purgedAt == oid && d.purged != nil
}

// putPurged records commit oid's purged ids, dropping another commit's.
func (d *liveDecoded) putPurged(oid string, set map[string]bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.purgedAt, d.purged = oid, set
}

// get returns folder's rows decoded from commit oid, when held.
func (d *liveDecoded) get(oid, folder string) (map[live.RowKey]live.File, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.oid != oid {
		return nil, false
	}
	rows, ok := d.folders[folder]
	return rows, ok
}

// put records folder's rows of commit oid, dropping another commit's.
func (d *liveDecoded) put(oid, folder string, rows map[live.RowKey]live.File) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.oid != oid || d.folders == nil {
		d.oid, d.folders, d.stored = oid, map[string]map[live.RowKey]live.File{}, nil
	}
	d.folders[folder] = rows
}

// storeRow is liveStoreRow(k, f) for the file k of commit oid, converted
// once per commit. A row handed out is shared: callers read its Doc and
// never change it (as the decoded files above). Another commit's file is
// converted and not kept.
func (d *liveDecoded) storeRow(oid string, k live.RowKey, f live.File) (store.Row, error) {
	d.mu.Lock()
	if d.oid == oid {
		if r, ok := d.stored[k]; ok {
			d.mu.Unlock()
			return r, nil
		}
	}
	d.mu.Unlock()
	r, err := liveStoreRow(k, f)
	if err != nil {
		return store.Row{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.oid == oid {
		if d.stored == nil {
			d.stored = map[live.RowKey]store.Row{}
		}
		d.stored[k] = r
	}
	return r, nil
}

// keepStored records r as live file k's backend row of commit oid (a row
// the row mirror held, live_mirror.go), so Get reuses it.
func (d *liveDecoded) keepStored(oid string, k live.RowKey, r store.Row) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.oid != oid {
		return
	}
	if d.stored == nil {
		d.stored = map[live.RowKey]store.Row{}
	}
	d.stored[k] = r
}

// liveStoreRow is the backend row of a live file: its `_v: 2` body, with the
// block's stamp as `_hlc` for a v0.1.17 body that has none.
func liveStoreRow(k live.RowKey, f live.File) (store.Row, error) {
	body := f.Body.Clone()
	if body == nil {
		body = canonjson.Object{}
	}
	if !body.Has(row.KeyHLC) {
		// wire.LiveStamp: an agent's block stamp names the bare writer
		// "agent" (liveAnonymousWriter), read as its stable actor id as
		// `lore migrate run` reads it, instead of dropping the stamp.
		if h, _, err := wire.LiveStamp(f.Block.HLC.String()); err == nil && !h.IsZero() {
			body[row.KeyHLC] = canonjson.String(h.String())
		}
	}
	if !body.Has(row.KeyTable) {
		body[row.KeyTable] = canonjson.String(k.Table)
	}
	if f.Deleted() {
		body[row.KeyDeleted] = canonjson.Bool(true)
		for key := range body {
			if !strings.HasPrefix(key, "_") && key != row.KeyID && key != row.KeyUpdatedAt && key != row.KeyUpdatedBy {
				delete(body, key) // a tombstone has no fields
			}
		}
	}
	raw, err := canonjson.Encode(body)
	if err != nil {
		return store.Row{}, fmt.Errorf("live row %s/%s: %w", k.Table, k.ID, err)
	}
	r, err := row.Decode(raw)
	if err != nil {
		return store.Row{}, errs.Prefix("live row "+k.Table+"/"+k.ID, err)
	}
	return store.FromRow(r)
}

// newer is what a reader sees when a row is live and on the branch.
func newer(liveRow, branchRow store.Row) store.Row {
	if branchRow.HLC.Compare(liveRow.HLC) > 0 {
		return branchRow
	}
	return liveRow
}

func keyOf(r store.Row) live.RowKey {
	return live.RowKey{Table: string(r.Table), ID: r.ID.String()}
}

// Get implements store.Backend.
func (b *liveBackend) Get(ctx context.Context, table row.Table, id ids.AnyID) (store.Row, error) {
	s := b.session(ctx)
	k := live.RowKey{Table: string(table), ID: id.String()}
	if s != nil {
		if ch, held := s.companions[k]; held {
			return ch.Row, nil
		}
	}
	if s == nil || !readsLive(s, table) {
		return b.inner.Get(ctx, table, id)
	}
	oid, files, err := b.liveFiles(ctx, s)
	if err != nil {
		return store.Row{}, err
	}
	branchRow, berr := b.inner.Get(ctx, table, id)
	if berr != nil && !errors.Is(berr, store.ErrNotFound) {
		return store.Row{}, berr
	}
	f, ok := files[k]
	if !ok {
		if r, landed := b.landedCopy(ctx, s, k, branchRow, berr == nil); landed {
			return r, nil // F1 read-through (live_landed.go)
		}
		return branchRow, berr
	}
	// D-217: converted once per live commit (a doctor or fix that reads
	// every row by id converted each again: ~0.8 s of lore fix on 2,400
	// live tasks).
	lr, err := s.decoded.storeRow(oid, k, f)
	if err != nil {
		return store.Row{}, err
	}
	if berr == nil {
		return newer(lr, branchRow), nil
	}
	return lr, nil
}

// Read implements store.Backend. While the live ref has not moved since
// cursor, it is the wrapped backend's changes with live copies merged in;
// once it moved, every branch row and every live row (an idempotent upsert
// for the cache), because a row that left live must be re-read.
func (b *liveBackend) Read(ctx context.Context, cursor store.Cursor) ([]store.Row, store.Cursor, error) {
	s := b.session(ctx)
	if s == nil {
		return b.readNoSession(ctx, cursor)
	}
	// The commit alone decides whether the cache is current: decoding every
	// live row first made a read with nothing new (the cache current) cost
	// as much as a full one, 0.4 s per command at 5,000 open tasks (T-20).
	oid, _, err := s.ref.Repo.ResolveRef(ctx, s.ref.Name)
	if err != nil {
		return nil, "", err
	}
	// seen: the live ref's commit and the fetched default branch's (the
	// read-through rows, G-3); either moving makes this a full read.
	seenNow := oid + s.landedCursorPart(ctx)
	innerCur := store.Cursor("")
	if rest, ok := strings.CutPrefix(string(cursor), liveCursorPrefix); ok {
		if seen, ic, ok := strings.Cut(rest, liveCursorSep); ok && seen == seenNow {
			innerCur = store.Cursor(ic)
		}
	}
	if innerCur != "" {
		// D-215/D-217: neither the live ref nor the fetched default branch
		// moved since the cache's last read, so the cache already holds
		// every live row: only the branch rows changed since then are read,
		// each with its own live copy. Converting every live row again here
		// was the floor of every command on a big repo (2,400 live tasks:
		// most of a `lore memory add`, ~4 s under load).
		return b.readSince(ctx, s, innerCur, seenNow)
	}
	if prev, ic, ok := movedLiveOnly(cursor, oid, s.landedCursorPart(ctx)); ok {
		if rows, next, ok, err := b.readMoved(ctx, s, prev, ic, seenNow); err != nil || ok {
			return rows, next, err
		}
	}
	oid, files, err := b.liveFiles(ctx, s)
	if err != nil {
		return nil, "", err
	}
	seenNow = oid + s.landedCursorPart(ctx)
	// A one-table read (store.WithTables, a full read only) converts and
	// returns only the live rows of those tables: the policy and actor
	// lookups of every command asked for a handful of rows and paid for
	// every live task and comment (D-159). As the rowfs backend does, a
	// hinted read is never a complete picture, so its cursor is empty.
	hint := store.TablesOf(ctx)
	hinted := cursor == "" && len(hint) > 0
	wanted := func(t row.Table) bool { return !hinted || slices.Contains(hint, t) }
	rows, next, err := b.inner.Read(ctx, innerCur)
	if err != nil {
		return nil, "", err
	}
	lives := map[store.Key]store.Row{}
	var keys []live.RowKey
	for k := range files {
		t := row.Table(k.Table)
		if wanted(t) && readsLive(s, t) {
			keys = append(keys, k)
		}
	}
	conv, err := b.liveConverted(ctx, s, oid, files, keys) // live_mirror.go: kept by blob on disk
	if err != nil {
		return nil, "", err
	}
	for _, lr := range conv {
		lives[lr.Key()] = lr
	}
	out := make([]store.Row, 0, len(rows)+len(lives))
	branchOnly := map[live.RowKey]int{} // index in out of rows with no live copy
	for _, r := range rows {
		if lr, ok := lives[r.Key()]; ok {
			out = append(out, newer(lr, r))
			delete(lives, r.Key())
			continue
		}
		branchOnly[keyOf(r)] = len(out)
		out = append(out, r)
	}
	if innerCur == "" {
		// The default-branch read-through for lists (live_landed.go): branch
		// rows origin holds newer copies of are swapped in place, and rows
		// that landed and are not pulled yet are added after the live ones.
		have := make(map[store.Key]bool, len(out)+len(lives))
		for _, r := range out {
			have[r.Key()] = true
		}
		for k := range lives {
			have[k] = true
		}
		b.landedOverRows(ctx, s, out, branchOnly)
		keys := make([]store.Key, 0, len(lives))
		for k := range lives {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if keys[i].Table != keys[j].Table {
				return keys[i].Table < keys[j].Table
			}
			return keys[i].ID.String() < keys[j].ID.String()
		})
		for _, k := range keys {
			out = append(out, lives[k])
		}
		out = append(out, b.landedRows(ctx, s, have, wanted)...)
	}
	if hinted {
		return out, "", nil
	}
	return out, store.Cursor(liveCursorPrefix + seenNow + liveCursorSep + string(next)), nil
}

// readSince is Read for a cursor whose live part is current (the live ref
// and the landed read-through unchanged): the wrapped backend's rows
// changed since innerCur, each shown with its live copy when it has one
// (as a full read shows it); the live rows themselves are not returned
// again, the cache holds them from the read that wrote the cursor. The
// live tree is decoded only when a changed branch row may have a live copy.
func (b *liveBackend) readSince(ctx context.Context, s *liveSession, innerCur store.Cursor, seenNow string) ([]store.Row, store.Cursor, error) {
	rows, next, err := b.inner.Read(ctx, innerCur)
	if err != nil {
		return nil, "", err
	}
	var (
		oid   string
		files map[live.RowKey]live.File
	)
	if slices.ContainsFunc(rows, func(r store.Row) bool { return readsLive(s, r.Table) }) {
		if oid, files, err = b.liveFiles(ctx, s); err != nil {
			return nil, "", err
		}
	}
	out := make([]store.Row, 0, len(rows))
	for _, r := range rows {
		f, ok := files[keyOf(r)]
		if !ok || !readsLive(s, r.Table) {
			out = append(out, r)
			continue
		}
		lr, err := s.decoded.storeRow(oid, keyOf(r), f)
		if err != nil {
			return nil, "", err
		}
		out = append(out, newer(lr, r))
	}
	return out, store.Cursor(liveCursorPrefix + seenNow + liveCursorSep + string(next)), nil
}

// movedLiveOnly reports whether cursor was written by a full read of live
// commit prev (not oid) with the same landed read-through part: only the
// live ref moved since, so readMoved can read what changed on it. ic is
// the cursor's inner part.
func movedLiveOnly(cursor store.Cursor, oid, landed string) (prev string, ic store.Cursor, ok bool) {
	rest, ok := strings.CutPrefix(string(cursor), liveCursorPrefix)
	if !ok || oid == "" {
		return "", "", false
	}
	seen, inner, ok := strings.Cut(rest, liveCursorSep)
	if !ok || inner == "" {
		return "", "", false
	}
	prev, ok = strings.CutSuffix(seen, landed)
	if !ok || prev == "" || prev == oid || strings.Trim(prev, "0123456789abcdef") != "" {
		return "", "", false
	}
	return prev, store.Cursor(inner), true
}

// readMoved is Read for a cursor whose live commit prev is an ancestor
// state of the current one (movedLiveOnly): the wrapped backend's rows
// changed since ic (with their live copies, as readSince), plus each row
// whose live file changed between prev and now (its live copy, or the
// branch copy when it left the live ref). Every write moves the live ref,
// and re-reading and re-applying every live row into the cache after each
// one made a command cost ~2-12 s at 5,000 open tasks (T-12). ok is false
// when the diff cannot be read (prev gone): the caller does a full read.
func (b *liveBackend) readMoved(ctx context.Context, s *liveSession, prev string, ic store.Cursor, seenNow string) ([]store.Row, store.Cursor, bool, error) {
	oid, files, err := b.liveFiles(ctx, s)
	if err != nil {
		return nil, "", false, err
	}
	diff, derr := s.ref.Repo.Run(ctx, gitref.Invocation{Args: []string{"diff-tree", "-r", "-z", "--no-renames", "--name-only", prev, oid}})
	if derr != nil {
		return nil, "", false, nil
	}
	rows, next, err := b.inner.Read(ctx, ic)
	if err != nil {
		return nil, "", false, err
	}
	out := make([]store.Row, 0, len(rows))
	seen := map[live.RowKey]bool{}
	for _, r := range rows {
		k := keyOf(r)
		seen[k] = true
		f, ok := files[k]
		if !ok || !readsLive(s, r.Table) {
			out = append(out, r)
			continue
		}
		lr, err := s.decoded.storeRow(oid, k, f)
		if err != nil {
			return nil, "", false, err
		}
		out = append(out, newer(lr, r))
	}
	for _, p := range strings.Split(string(diff), "\x00") {
		folder, k, ok := live.ParseRowPath(p)
		if !ok || folder != b.folder || seen[k] || !readsLive(s, row.Table(k.Table)) {
			continue
		}
		seen[k] = true
		id, perr := ids.ParseAny(k.ID)
		if perr != nil {
			continue
		}
		branchRow, berr := b.inner.Get(ctx, row.Table(k.Table), id)
		if berr != nil && !errors.Is(berr, store.ErrNotFound) {
			return nil, "", false, berr
		}
		f, ok := files[k]
		if !ok { // the row left the live ref: its branch copy, if any
			if berr == nil {
				out = append(out, branchRow)
			}
			continue
		}
		lr, err := s.decoded.storeRow(oid, k, f)
		if err != nil {
			return nil, "", false, err
		}
		if berr == nil {
			lr = newer(lr, branchRow)
		}
		out = append(out, lr)
	}
	return out, store.Cursor(liveCursorPrefix + seenNow + liveCursorSep + string(next)), true, nil
}

// readNoSession is Read in a run with no live session (a git hook, live
// rows off): the wrapped backend's rows. A cursor a live run wrote keeps
// its live part (B1-23): this run read nothing from the live ref, so the
// part still says what the cache holds. Answering with the bare inner
// cursor made the next live run see "the live ref moved" and re-read and
// re-apply every row (~5 s per command on a 5,000-row repo after each
// commit, whose hooks run without a live session), and the hook the same
// the other way round.
func (b *liveBackend) readNoSession(ctx context.Context, cursor store.Cursor) ([]store.Row, store.Cursor, error) {
	return wire.ReadKeepingLive(ctx, b.inner, cursor)
}

// Write implements store.Backend: each change's Expect is checked against
// the copy a reader sees, then each row goes where rowroute places it.
// Branch rows first (all-or-none), then the live rows in one commit.
func (b *liveBackend) Write(ctx context.Context, changes []store.Change) error {
	noteStoreWrite(ctx, len(changes))
	s := b.session(ctx)
	if s == nil {
		if err := b.noSessionLeakCheck(ctx, changes); err != nil {
			return err
		}
		return b.inner.Write(ctx, changes)
	}
	_, files, err := b.liveFiles(ctx, s)
	if err != nil {
		return err
	}
	if changes, err = b.holdCompanions(ctx, s, files, changes); err != nil || len(changes) == 0 {
		return err
	}
	req := liveRequest(ctx, s)
	var branch []store.Change
	liveRows := map[live.RowKey]live.File{}
	now := s.clk.Now()
	linked := lazyLinked(ctx, s)
	for _, ch := range changes {
		k := keyOf(ch.Row)
		prev, inLive := files[k]
		chosen := liveChosen(ctx, ch.Row.Table) && liveReadable(s, ch.Row.Table)
		if !chosen {
			// An edit of a row that landed on the default branch after this
			// checkout's last pull goes live, as a write to any row not on
			// this branch does: in the work tree it would be an untracked
			// file the next git pull refuses to overwrite. --no-live
			// cannot keep it with the code, so it is refused.
			ahead, aerr := b.landedAhead(ctx, s, files, ch)
			if aerr != nil {
				return aerr
			}
			if ahead {
				if store.LiveChoiceFrom(ctx).For(ch.Row.Table) == store.LiveOff {
					return notPulledError(k, s.defaultBranch(ctx))
				}
				chosen = true
			}
		}
		// readsLive, not liveReadable: a carried companion (a plan or
		// tasklist a live task points at, live_carry.go) lives on the live
		// ref only, and Get served that copy (readsLive). Routing its edit to
		// the branch would check the reader's Expect against a branch file
		// that does not exist: E_STALE on every edit, retry included.
		if !chosen && !isLiveKind(s, ch.Row.Table) && (!inLive || !readsLive(s, ch.Row.Table)) {
			if ch, err = b.landedExpect(ctx, s, files, ch); err != nil {
				return err
			}
			branch = append(branch, ch)
			continue
		}
		branchRow, berr := b.inner.Get(ctx, ch.Row.Table, ch.Row.ID)
		if berr != nil && !errors.Is(berr, store.ErrNotFound) {
			return berr
		}
		inBranch := berr == nil
		place := rowroute.Decide(req, rowroute.Row{Table: k.Table, ID: k.ID, InLive: inLive, InBranch: inBranch, Deleted: ch.Row.Deleted}).Place
		if chosen {
			place = rowroute.PlaceLive
		}
		if place != rowroute.PlaceLive {
			if !inLive {
				if ch, err = b.overLanded(ctx, s, ch, branchRow, inBranch); err != nil {
					return err
				}
			}
			branch = append(branch, ch)
			continue
		}
		cur := store.Row{}
		switch {
		case inLive:
			lr, lerr := liveStoreRow(k, prev)
			if lerr != nil {
				return lerr
			}
			cur = lr
			if inBranch {
				cur = newer(lr, branchRow)
			}
		case inBranch:
			cur = branchRow
		}
		if !inLive {
			if r, landed := b.landedCopy(ctx, s, k, branchRow, inBranch); landed {
				cur = r // the copy Get showed the reader (live_landed.go)
			}
		}
		if cur.HLC.Compare(ch.Expect) != 0 {
			return errs.Wrap(errs.Stale, "live row "+k.String()+" changed since it was read", store.ErrStale)
		}
		var prevPtr *live.File
		if inLive {
			prevPtr = &prev
		}
		f, ferr := liveFileFor(ch.Row, prevPtr, now, s)
		if ferr != nil {
			return ferr
		}
		if !inLive && !inBranch && linked() {
			// devco:D-1097: a new row in a repo linked to a store folder
			// is here because it was asked for (--to repo): it lands
			f.Block.ToRepo = true
		}
		liveRows[k] = f
	}
	// #136 (devco D-913): a stopped live ref refuses before any row of the
	// batch is written (rows that are not live still pass the pre-op check
	// when the remote has no live ref any more, so a mixed batch must not
	// half-land). A remote without the live ref keeps E_READ_ONLY, the code
	// every other write answered before.
	if len(liveRows) > 0 && s.blocked != nil {
		code := errs.StoreReadOnly
		if live.RemoteGone(s.blocked) {
			code = errs.ReadOnly
		}
		return rewrittenError(code, s.blocked)
	}
	// F-MOVE-2b: rows the live rows point at that only this work tree
	// holds ride with them (companions), so no teammate meets a dangling id.
	var carried []live.RowKey
	if len(liveRows) > 0 {
		if carried, err = b.carryUnlanded(ctx, s, files, liveRows, changes, now); err != nil {
			return err
		}
	}
	// F16: the live ref and the branch of a client repo are readable by the
	// client. Checked before any row of the batch is written, so a refusal
	// writes nothing.
	if err = s.h.leakCheck(ctx, leakWhereLive, b.folder, liveRows); err != nil {
		return err
	}
	if err = s.h.leakCheckBranch(ctx, b.folder, branch); err != nil {
		return err
	}
	var companions map[live.RowKey]bool
	if len(liveRows) > 0 {
		if companions, err = s.companionFiles(now, liveRows); err != nil {
			return err
		}
	} else if len(s.companions) > 0 {
		branch, companions = s.companionChanges(branch)
	}
	if len(branch) > 0 {
		if err = b.inner.Write(ctx, branch); err != nil {
			return err
		}
		if len(liveRows) == 0 {
			s.dropCompanions(companions)
		}
	}
	if len(liveRows) == 0 {
		return nil
	}
	if err = s.relock(ctx); err != nil { // a read run's session let the lock go after prepare
		return err
	}
	res, err := s.ref.Write(ctx, live.WriteRequest{Folder: b.folder, Rows: liveRows, BinaryVersion: s.h.cfg.Version})
	if err != nil {
		if len(branch) > 0 {
			s.warn("rows with the code were written, the live ones were not: " + err.Error())
		}
		return errs.Wrap(errs.Internal, "live: write the local live ref", err)
	}
	s.dropCompanions(companions)
	b.leaveWorkTree(ctx, s, carried)
	s.wrote += len(res.Written)
	for k := range liveRows {
		wire.NoteLiveWrite(ctx, row.Table(k.Table), k.ID, s.ref.Name) // C-5: the line names the ref, not the file
	}
	return nil
}

// liveFileFor is the live file of one core row: its document as the body,
// a block stamp strictly above the previous version (the row's own `_hlc`
// whenever that is above it). A tombstone keeps only the envelope (§3.3).
func liveFileFor(r store.Row, prev *live.File, now time.Time, s *liveSession) (live.File, error) {
	doc, err := canonjson.Decode(r.Doc, canonjson.DefaultMaxDepth)
	if err != nil {
		return live.File{}, fmt.Errorf("live: decode %s/%s: %w", r.Table, r.ID, err)
	}
	actor := liveAnonymousWriter
	if !s.runAgent() && !r.HLC.Actor.IsZero() {
		actor = r.HLC.Actor.String()
	}
	var f live.File
	if r.Deleted {
		f = live.NewVersion(prev, envelopeOnly(doc), now, actor)
		f.Block.Deleted = true
		f.Block.Conflict = false
	} else {
		f = live.NewVersion(prev, doc, now, actor)
	}
	if h, err := live.ParseHLC(r.HLC.String()); err == nil && (prev == nil || h.Compare(prev.Block.HLC) > 0) {
		f.Block.HLC = h
	}
	return f, nil
}

// envelopeOnly keeps a tombstone document's envelope keys and id.
func envelopeOnly(doc canonjson.Object) canonjson.Object {
	out := canonjson.Object{}
	for k, v := range doc {
		if strings.HasPrefix(k, "_") || k == row.KeyID || k == row.KeyUpdatedAt || k == row.KeyUpdatedBy {
			out[k] = v
		}
	}
	return out
}

// ---------------------------------------------------------------- companions (FLAG6)

// holdCompanions takes every NEW row of a companion table (and lore's own
// refresh of a refreshRidesLive row) out of changes and holds it on the
// session until the run's next content write carries it
// (the same live commit, or the same branch write); finish writes what no
// content row took. An explicitly live supporting row is written on its own.
func (b *liveBackend) holdCompanions(ctx context.Context, s *liveSession, files map[live.RowKey]live.File, changes []store.Change) ([]store.Change, error) {
	kept := changes[:0:0]
	for _, ch := range changes {
		if !companionTables[ch.Row.Table] || ch.Row.Deleted || liveChosen(ctx, ch.Row.Table) {
			kept = append(kept, ch)
			continue
		}
		k := keyOf(ch.Row)
		if prev, held := s.companions[k]; held {
			ch.Expect = prev.Expect // still a create: the held row has no file yet
			s.companions[k] = ch
			continue
		}
		if _, inLive := files[k]; inLive {
			kept = append(kept, ch)
			continue
		}
		if _, err := b.inner.Get(ctx, ch.Row.Table, ch.Row.ID); err == nil {
			if !refreshRidesLive[ch.Row.Table] || !ch.Upkeep {
				kept = append(kept, ch)
				continue
			}
		} else if !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if s.companions == nil {
			s.companions = map[live.RowKey]store.Change{}
		}
		s.companions[k] = ch
		s.companionInner = b.inner
	}
	return kept, nil
}

// companionFiles adds every held row to a live write, marked Companion (it
// lands only together with a content row, F2), and returns their keys.
func (s *liveSession) companionFiles(now time.Time, rows map[live.RowKey]live.File) (map[live.RowKey]bool, error) {
	keys := map[live.RowKey]bool{}
	for k, ch := range s.companions {
		if _, own := rows[k]; own {
			continue
		}
		f, err := liveFileFor(ch.Row, nil, now, s)
		if err != nil {
			return nil, err
		}
		f.Block.Companion = true
		rows[k] = f
		keys[k] = true
	}
	return keys, nil
}

// companionChanges appends every held row to a branch write.
func (s *liveSession) companionChanges(branch []store.Change) ([]store.Change, map[live.RowKey]bool) {
	keys := map[live.RowKey]bool{}
	for k, ch := range s.companions {
		branch = append(branch, ch)
		keys[k] = true
	}
	return branch, keys
}

// dropCompanions forgets held rows that were written.
func (s *liveSession) dropCompanions(keys map[live.RowKey]bool) {
	for k := range keys {
		delete(s.companions, k)
	}
}

// flushCompanions writes the held rows no content row carried to the
// branch's .lore/data; an identical file already there is a no-op.
func (s *liveSession) flushCompanions(ctx context.Context) error {
	if len(s.companions) == 0 || s.companionInner == nil {
		return nil
	}
	branch, keys := s.companionChanges(nil)
	pending := branch[:0:0]
	for _, ch := range branch {
		cur, err := s.companionInner.Get(ctx, ch.Row.Table, ch.Row.ID)
		switch {
		case err == nil && ch.Expect.IsZero() && sameFile(cur, ch.Row):
			continue
		case err != nil && !errors.Is(err, store.ErrNotFound):
			return err
		}
		pending = append(pending, ch)
	}
	if len(pending) > 0 {
		if err := s.companionInner.Write(ctx, pending); err != nil {
			return err
		}
	}
	s.dropCompanions(keys)
	return nil
}

// sameFile reports whether cur already holds what r would write.
func sameFile(cur, r store.Row) bool {
	if cur.Deleted != r.Deleted {
		return false
	}
	a, errA := canonjson.Canonicalize(cur.Doc)
	c, errC := canonjson.Canonicalize(r.Doc)
	return errA == nil && errC == nil && bytes.Equal(a, c)
}

// runAgent reports whether an agent runs the operation (D8).
func (s *liveSession) runAgent() bool { return s.agent }

// ---------------------------------------------------------------- pass-through

// WriteAudited implements store.AuditJournal: with a live session it is a
// plain Write when any row may go live (the engine records the audit after
// it), else the inner journal's one batch.
func (b *liveBackend) WriteAudited(ctx context.Context, changes []store.Change, recs []store.AuditRecord) error {
	noteStoreWrite(ctx, len(changes)+len(recs))
	j, ok := b.inner.(store.AuditJournal)
	if !ok {
		return b.Write(ctx, changes)
	}
	if s := b.session(ctx); s != nil {
		branch, err := b.wholeBatchToBranch(ctx, s, changes)
		if err != nil {
			return err
		}
		if !branch {
			return b.Write(ctx, changes)
		}
		// The journal writes the batch as given: a read-through edit must
		// expect the branch copy first, as Write's branch rows do.
		_, files, err := b.liveFiles(ctx, s)
		if err != nil {
			return err
		}
		out := make([]store.Change, len(changes))
		for i, ch := range changes {
			if out[i], err = b.landedExpect(ctx, s, files, ch); err != nil {
				return err
			}
		}
		changes = out
		if err := s.h.leakCheckBranch(ctx, b.folder, changes); err != nil {
			return err // F16 before the branch write, as Write does
		}
	} else if err := b.noSessionLeakCheck(ctx, changes); err != nil {
		return err
	}
	return j.WriteAudited(ctx, changes, recs)
}

// wholeBatchToBranch reports whether Write would send every change to the
// branch (Write's first routing rule, checked up front).
func (b *liveBackend) wholeBatchToBranch(ctx context.Context, s *liveSession, changes []store.Change) (bool, error) {
	if len(s.companions) > 0 {
		return false, nil
	}
	_, files, err := b.liveFiles(ctx, s)
	if err != nil {
		return false, err
	}
	req := liveRequest(ctx, s)
	for _, ch := range changes {
		if companionTables[ch.Row.Table] {
			return false, nil
		}
		k := keyOf(ch.Row)
		if _, inLive := files[k]; inLive {
			return false, nil
		}
		if store.LiveChoiceFrom(ctx).For(ch.Row.Table) != store.LiveOff {
			ahead, aerr := b.landedAhead(ctx, s, files, ch)
			if aerr != nil {
				return false, aerr
			}
			if ahead {
				return false, nil // Write sends it live (landedAhead)
			}
		}
		if !isLiveKind(s, ch.Row.Table) && !liveChosen(ctx, ch.Row.Table) {
			continue
		}
		_, berr := b.inner.Get(ctx, ch.Row.Table, ch.Row.ID)
		if berr != nil && !errors.Is(berr, store.ErrNotFound) {
			return false, berr
		}
		if rowroute.Decide(req, rowroute.Row{Table: k.Table, ID: k.ID, InBranch: berr == nil, Deleted: ch.Row.Deleted}).Place == rowroute.PlaceLive {
			return false, nil
		}
	}
	return true, nil
}

// PendingAudit implements store.AuditJournal.
func (b *liveBackend) PendingAudit(ctx context.Context) ([]store.AuditRecord, error) {
	if j, ok := b.inner.(store.AuditJournal); ok {
		return j.PendingAudit(ctx)
	}
	return nil, nil
}

// AckAudit implements store.AuditJournal.
func (b *liveBackend) AckAudit(ctx context.Context, recs []store.AuditRecord) error {
	if j, ok := b.inner.(store.AuditJournal); ok {
		return j.AckAudit(ctx, recs)
	}
	return nil
}

// Sync implements store.Backend.
func (b *liveBackend) Sync(ctx context.Context) (store.SyncReport, error) { return b.inner.Sync(ctx) }

// Capabilities implements store.Backend.
func (b *liveBackend) Capabilities() store.Capabilities { return b.inner.Capabilities() }

// Close implements store.Backend.
func (b *liveBackend) Close() error { return b.inner.Close() }

// Unwrap implements wire.Unwrapper.
func (b *liveBackend) Unwrap() store.Backend { return b.inner }

var _ wire.LiveOverlay = (*liveBackend)(nil)

// ServesLiveRef implements wire.LiveOverlay: this wrapper serves the repo's
// live ref, so its rows are never reported as v0.1.17 rows waiting for
// `lore migrate run` (wire liveNote), also in a run without a live session.
func (b *liveBackend) ServesLiveRef() bool { return true }

// ---------------------------------------------------------------- purge

var _ engine.Purger = (*liveBackend)(nil)

// WritePurge implements engine.Purger: changes go through the live routing
// (Write), then purged is listed in the inner backend's _purged.json and,
// in a run with a live session, in the live ref's own _live/purged.json
// (live.Ref.ListPurged), which every clone integrates on its next fetch
// (merge unions the lists). Without the live list the ids were listed only
// in the working tree's untracked _purged.json: after `lore sync` the
// purging clone and every teammate read the live tombstone and answered
// E_NOT_FOUND "was deleted (live, …)" instead of E_PURGED (DQ4,
// BUG-LIVE-PURGE-LIST). The tombstone Write put in live stays (never
// live.Ref.Purge, the §6.6 path that drops the files): it lands as a file
// delete plus a _purged.json id on main (LORE_TEAM_SPEC side effect 11,
// F-TOMB-1). Without it every purge behind the wrapper was E_UNSUPPORTED.
func (b *liveBackend) WritePurge(ctx context.Context, changes []store.Change, purged []ids.AnyID) error {
	noteStoreWrite(ctx, len(changes)+len(purged))
	p, ok := b.inner.(engine.Purger)
	if !ok {
		return errs.New(errs.Unsupported, "this store cannot record purged ids")
	}
	if len(changes) > 0 {
		if err := b.Write(ctx, changes); err != nil {
			return err
		}
	}
	if err := p.WritePurge(ctx, nil, purged); err != nil {
		return err
	}
	s := b.session(ctx)
	if s == nil || len(purged) == 0 {
		return nil
	}
	if s.blocked != nil {
		return rewrittenError(errs.StoreReadOnly, s.blocked)
	}
	list := make([]string, len(purged))
	for i, id := range purged {
		list[i] = id.String()
	}
	if _, err := s.ref.ListPurged(ctx, list, s.h.cfg.Version); err != nil {
		return errs.Wrap(errs.Internal, "live: list the purged ids on the local live ref", err)
	}
	s.wrote += len(list)
	return nil
}

// Purged implements engine.Purger: the inner backend's list joined with
// the live ref's _live/purged.json (a purge made in any clone reaches this
// one through the live ref, BUG-LIVE-PURGE-LIST).
func (b *liveBackend) Purged(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	if p, ok := b.inner.(engine.Purger); ok {
		set, err := p.Purged(ctx)
		if err != nil {
			return nil, err
		}
		for id := range set {
			out[id] = true
		}
	}
	s := b.session(ctx)
	if s == nil {
		return out, nil
	}
	oid, ok, err := s.ref.Repo.ResolveRef(ctx, s.ref.Name)
	if err != nil || !ok {
		return out, err
	}
	set, hit := s.decoded.purgedOf(oid)
	if !hit {
		tree, err := s.ref.ReadTree(ctx, oid)
		if err != nil {
			return nil, err
		}
		if set, err = tree.Purged(); err != nil {
			return nil, err
		}
		s.decoded.putPurged(oid, set)
	}
	for id := range set {
		out[id] = true
	}
	return out, nil
}

// landedExpect is overLanded for a branch-bound change whose branch copy
// is not known yet; a live row keeps its Expect (Get served the live copy).
func (b *liveBackend) landedExpect(ctx context.Context, s *liveSession, files map[live.RowKey]live.File, ch store.Change) (store.Change, error) {
	if ch.Expect.IsZero() || !liveReadable(s, ch.Row.Table) {
		return ch, nil // Get reads through only live-readable tables
	}
	if _, inLive := files[keyOf(ch.Row)]; inLive {
		return ch, nil
	}
	branchRow, berr := b.inner.Get(ctx, ch.Row.Table, ch.Row.ID)
	if berr != nil && !errors.Is(berr, store.ErrNotFound) {
		return ch, berr
	}
	return b.overLanded(ctx, s, ch, branchRow, berr == nil)
}

// overLanded rewrites the Expect of a branch-bound edit of a row Get read
// through from origin/<default> (landedCopy, F1): the caller expects the
// landed copy, but the branch file the edit replaces is the work tree's
// older copy (found) or none, so the branch write would refuse it as
// stale (t-old2: `memory archive` after a committed local delete of a
// row still on origin/main was E_STALE). Only an Expect that names exactly
// the landed copy is rewritten. Any other Expect is E_STALE here, against
// the copy a reader sees, as the live path checks it: the branch write
// alone would accept an Expect naming the older work-tree copy and the
// edit would overwrite the newer landed version it never read (F-STALE-1);
// the engine re-reads the landed copy, merges and retries. v0.1.17
// live_core.go materialiseLanded / overLanded.
func (b *liveBackend) overLanded(ctx context.Context, s *liveSession, ch store.Change, branchRow store.Row, found bool) (store.Change, error) {
	if ch.Expect.IsZero() {
		return ch, nil
	}
	landed, ok := b.landedCopy(ctx, s, keyOf(ch.Row), branchRow, found)
	if !ok {
		return ch, nil
	}
	if landed.HLC.Compare(ch.Expect) != 0 {
		return ch, errs.Wrap(errs.Stale, "row "+keyOf(ch.Row).String()+" changed since it was read (a newer copy is on the default branch)", store.ErrStale)
	}
	if !found && b.pullWouldAdd(ctx, s, keyOf(ch.Row)) {
		return ch, notPulledError(keyOf(ch.Row), s.defaultBranch(ctx))
	}
	if found {
		ch.Expect = branchRow.HLC
	} else {
		ch.Expect = hlc.HLC{}
	}
	return ch, nil
}

// noSessionLeakCheck is F16 on a branch write that has no live session: live
// rows off, an operation the live hook skips (config, identity, org, stores,
// init), or a caller outside the host runner. The client reads the branch
// rows once committed, so they get the same write-time check as a live
// run's branch rows (leakCheckBranch); before this, only the commit and
// push hooks caught them. migrate is exempt (leakExempt): it rewrites rows
// the repo already holds, it does not add text.
func (b *liveBackend) noSessionLeakCheck(ctx context.Context, changes []store.Change) error {
	h := b.h
	if r := runFrom(ctx); r != nil && r.h != nil {
		h = r.h // this command's host: the read server may keep this backend across commands (wire statepool.go, H-216)
	}
	if h == nil || leakExempt(ctx) {
		return nil
	}
	return h.leakCheckBranch(ctx, b.folder, changes)
}
