package row

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/ops/internal/wheredel"
	"github.com/thesatellite-ai/lore/ops/profilestore"
	opsstores "github.com/thesatellite-ai/lore/ops/stores"
	opstrash "github.com/thesatellite-ai/lore/ops/trash"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// Bulk move (devco D-712, owner 2026-11-19: a folder of 296 notes took 296
// `lore move --id` runs and ~600 commits):
//
//	lore move --from <store>[/<folder>] --to <place> [--where …] [--dry-run]
//	  ─► every live row of the movable tables in --from matching --where
//	  ─► --dry-run: the list, nothing written, nothing asked
//	  ─► the company-row admin check (the one-row move's), then the
//	     question naming the rows
//	  ─► engine.MoveMany: each row through the one-row move (secret scan,
//	     client-repo projection, role guard), ONE write at --to and ONE
//	     write at --from; any refused row refuses the whole batch first.

// BulkFlags are the bulk form's flags of row.move.
type BulkFlags struct {
	From   string   `json:"from,omitempty" flag:"from" desc:"bulk move: every row of this store or folder (<store>[/<folder>], repo or me), in one commit at --to and one at --from"`
	Where  []string `json:"where,omitempty" flag:"where" desc:"with --from: only rows matching this filter (field=value, field~=text, created_at<2026-06-01, table=memories; repeatable, all must match)"`
	DryRun bool     `json:"dry_run,omitempty" flag:"dry-run" desc:"with --from: list what would move, write nothing"`
	// Copied is the bulk settle of lint's copied_id (devco:D-1162, bug
	// hunt H-423): ~5,000 rows lore store adopt left live in the repo and
	// a store folder took one `--where id=` move each.
	Copied bool `json:"copied,omitempty" flag:"copied" desc:"with --from: only the rows --to holds a live copy of (lint's copied_id: same id, lore store adopt and copied row files keep ids); each keeps its newest text, in --to"`
}

// MovedRow is one row of a bulk move: its id, table and the store it left.
type MovedRow struct {
	ID    string `json:"id"`
	Table string `json:"table"`
	From  string `json:"from"`
	Title string `json:"title,omitempty"`
}

// ManyMover is the Env upgrade the bulk move needs (wire.App): the
// attached stores and their rows, the store name a flag value means, and
// engine.MoveMany behind the wire's guards. An Env without it answers
// E_UNSUPPORTED for --from.
type ManyMover interface {
	Stores() []store.Source
	List(ctx context.Context, source store.Source, table row.Table) ([]row.Row, error)
	AttachedStore(ctx context.Context, name store.Source) (store.Source, error)
	MoveMany(ctx context.Context, refs []engine.Ref, to store.Source, opt engine.MoveOptions) (engine.MovedMany, error)
	// PlanMove is the dry run of MoveMany: every refusal the real move
	// would give (the secret scan of devco D-717, the reference check and
	// role guard of D-761), before it says "would move". Nothing is
	// written.
	// It returns what the move would do, row by row (the tags it would
	// copy into --to, devco D-891), so the dry run lists it too.
	PlanMove(ctx context.Context, refs []engine.Ref, to store.Source, opt engine.MoveOptions) (engine.MovedMany, error)
}

// FolderCarrier is the optional Env upgrade (wire.App) for a bulk move
// that carries a whole folder into another store of its org under the
// same name (devco D-992, bug hunt H-260): `--from acme/shop --to
// clientshop/shop`. Folder names are unique across an org's stores, so
// the folder cannot be made in the new store first; the move makes it,
// and the folder it leaves is removed. An Env without it never carries.
type FolderCarrier interface {
	// FolderCarry is the carry this move would make (ok false: none).
	FolderCarry(ctx context.Context) (FolderCarry, bool)
	// FinishFolderCarry runs after the rows moved: the folder is made in
	// the new store, the old folder's repo links go with it, and the old
	// folder is removed (what is left of it to the trash).
	FinishFolderCarry(ctx context.Context) (FolderCarry, error)
}

// FolderCarry is a folder a bulk move carries (MoveOut.Carried).
type FolderCarry struct {
	Folder string `json:"folder"`
	// From and To are the folder's place before and after.
	From string `json:"from"`
	To   string `json:"to"`
	// Links counts the repo links (lore org link) that move with it.
	Links int `json:"links"`
	// Removed is true once the old folder is gone; Batch is the trash
	// batch holding what was left in it ("" none).
	Removed bool   `json:"removed,omitempty"`
	Batch   string `json:"batch,omitempty"`
}

// folderCarry is the carry o's Env reports for this move (ok false: none).
func (o ops) folderCarry(ctx context.Context) (FolderCarry, bool) {
	fc, ok := o.env.(FolderCarrier)
	if !ok {
		return FolderCarry{}, false
	}
	return fc.FolderCarry(ctx)
}

// NearDuplicateFinder is the optional Env upgrade (wire.App) that lists
// the rows a bulk move would bring into --to that repeat a row already
// there (devco D-724: same name, or most body words in common), as store
// adopt does. An Env without it lists none; the move is the same.
type NearDuplicateFinder interface {
	MoveNearDuplicates(ctx context.Context, moving []row.Row, to store.Source) ([]opsstores.NearDuplicate, error)
}

// placeTables are the tables a bulk move leaves where they are: the
// place's own bookkeeping (who writes there, its project and repos, its
// policy, metadata keys, kinds, secret rules, tags and scopes), which
// belongs to the folder, not to the notes in it. `lore row move --id`
// still moves one of them on purpose. Machine-local, global-key and
// team-profile tables are left too (movableTables).
var placeTables = map[row.Table]bool{
	schema.TableProjects: true, "repos": true, "policies": true, "meta_keys": true, "meta_values": true,
	"kinds": true, "kind_fields": true, "vars": true, "secret_rules": true, "secret_allows": true,
	"tags": true, "scopes": true, "teams": true,
}

// movableTables lists the tables a bulk move takes rows from, in schema
// order: every synced table except placeTables, machine-local tables (they
// never leave the machine), global-key tables (actors, machines: one id
// everywhere) and team-profile tables (never in a client repo, and the
// roster's own).
func movableTables() []row.Table { return bulkTables(false) }

// MovesInBulk reports whether a bulk move (`lore row move --from`) takes
// the rows of table: false for the place's own bookkeeping (placeTables:
// tags, projects, policies, …), which stays where it is. Why (devco:D-1100,
// hunt H-364): "this repo still keeps notes" (wire, orgcfg.HoldsNotes) must
// count only rows the printed move would take; a 0.1.17 tag the move left
// in the repo on purpose kept the repo on its own project after the move,
// so `lore tag attach` missed the tag `lore tag add` had just written in
// the linked folder.
func MovesInBulk(table row.Table) bool { return slices.Contains(movableTables(), table) }

// bulkTables is movableTables; with carry (a folder carried whole, devco
// D-992) the folder's own bookkeeping (placeTables) goes with it too, all
// but its project row: the folder in the new store has its own.
func bulkTables(carry bool) []row.Table {
	var out []row.Table
	for _, d := range schema.Builtin() {
		if !d.Synced || d.MachineLocal || d.GlobalKey || d.NeverClient {
			continue
		}
		if placeTables[d.Name] && (!carry || d.Name == schema.TableProjects) {
			continue
		}
		out = append(out, d.Name)
	}
	return out
}

// bulk reports whether in asks for the --from form, refusing a mix of
// the two forms and the bulk flags without --from.
func (in MoveIn) bulk() (bool, error) {
	id, from := strings.TrimSpace(in.ID), strings.TrimSpace(in.From)
	switch {
	case from != "" && id != "":
		return false, errs.New(errs.InvalidInput, "move: give --id <id> or --from <store>/<folder>, not both")
	case from != "" && in.WithChildren:
		return false, errs.New(errs.InvalidInput, "move --from: every row of the folder moves; --with-children is for one task (--id)")
	case from != "":
		return true, nil
	case len(in.Where) > 0 || in.DryRun || in.Copied:
		return false, errs.New(errs.InvalidInput, "move: --where, --copied and --dry-run go with --from").
			WithHint("lore move --from <store>/<folder> --to <place> --dry-run lists what would move")
	case id == "":
		return false, errs.New(errs.InvalidInput, "move: give --id <id> or --from <store>/<folder>").
			WithHint("lore move --id <id> --to <place>, or lore move --from <store>/<folder> --to <place> --dry-run")
	}
	return false, nil
}

// line is the command that runs this bulk move, as printed in hints and
// next steps: every flag named, --where values quoted, and the global
// --setup the caller gave (from the home folder with two org setups the
// line without it is refused, so it would not run where it is printed:
// devco D-712).
func (in MoveIn) line(ctx context.Context, yes bool) string {
	parts := []string{"lore move --from " + strings.TrimSpace(in.From) + " --to " + strings.TrimSpace(in.To)}
	for _, w := range in.Where {
		parts = append(parts, "--where "+shellQuote(w))
	}
	if in.Copied {
		parts = append(parts, "--copied")
	}
	if in.DropInternal {
		parts = append(parts, "--drop-internal")
	}
	if wt := strings.TrimSpace(in.WithTime); wt != "" {
		parts = append(parts, "--with-time "+wt)
	}
	if yes {
		parts = append(parts, "--yes")
	}
	return strings.Join(parts, " ") + setupFlag(ctx)
}

// bulkLine is the printed line of the bulk move planned in p, naming
// both places in full (profilestore.PlaceTo): a linked repo attaches its
// folder under the bare org name, so `--from acme/web` arrives here as
// "acme", and a line saying `--from acme` moves another place wherever an
// admin runs it (devco D-697, D-712).
func (o ops) bulkLine(ctx context.Context, in MoveIn, p bulkPlan) string {
	in.From = profilestore.PlaceTo(ctx, o.env, p.from)
	in.To = profilestore.PlaceTo(ctx, o.env, p.to)
	return in.line(ctx, true)
}

// setupFlag is " --setup <name>" when the caller named a setup, "": a
// printed command keeps the setup it was run with.
func setupFlag(ctx context.Context) string {
	if s := strings.TrimSpace(op.SetupOf(ctx)); s != "" {
		return " --setup " + s
	}
	return ""
}

// moveAsk is ctx carrying the move's own refusal wording for the write
// guard (profilestore.WithAsk): without it a member's move into a company
// folder was refused with the one-row add of the first moved row
// (`lore memory add --body … --to <org>/org --yes`), a line that copies one
// note instead of moving them (devco D-712).
func moveAsk(ctx context.Context, does, line string) context.Context {
	return profilestore.WithAsk(ctx, does, line)
}

// shellQuote single-quotes s for a printed command.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// bulkPlan is what a bulk move would move: the resolved stores and rows.
type bulkPlan struct {
	from, to store.Source
	hits     []profilestore.Placed
	// newer is how many hits of a --copied move are newer in --from than
	// the copy --to holds (their text replaces it, engine KeepNewer).
	newer int
}

// IDReader is the optional Env upgrade (wire.App) that reads rows of one
// store by id without listing its table (engine ListIDs). Why
// (devco:D-1162, bug hunt H-423): the per-row fix lint and doctor print,
// `lore row move --from repo --where id=<id> --to <store> --yes`, listed
// every movable table of --from to find one row, and every list read of a
// table reads that table in every attached store (the moved-copy
// leftovers): seconds per row once the stores hold thousands of rows.
type IDReader interface {
	ListIDs(ctx context.Context, source store.Source, table row.Table, want []ids.AnyID) ([]row.Row, error)
}

// whereID is the one row id where names when every term of it is
// `id=<that id>` (the per-row form lint and doctor print), ok false for
// any other filter.
func whereID(where []string) (ids.AnyID, bool) {
	var id ids.AnyID
	for _, w := range where {
		v, ok := strings.CutPrefix(strings.TrimSpace(w), "id=")
		if !ok {
			return ids.AnyID{}, false
		}
		got, err := ids.ParseAny(strings.Trim(strings.TrimSpace(v), `"'`))
		if err != nil || (!id.IsZero() && got != id) {
			return ids.AnyID{}, false
		}
		id = got
	}
	return id, !id.IsZero()
}

// rowsOf is the rows of table t in from the bulk move looks at: every
// copy the store holds, a stale one too (devco:D-929: the copy lint's
// copied_id fix moves out); only the row with id when one is named and
// the Env reads by id (IDReader, devco:D-1162).
func (o ops) rowsOf(ctx context.Context, mm ManyMover, from store.Source, t row.Table, id ids.AnyID) ([]row.Row, error) {
	ctx = engine.WithEveryCopy(ctx)
	if r, ok := o.env.(IDReader); ok && !id.IsZero() {
		if !holdsPrefix(t, id.Prefix()) {
			return nil, nil // the id is no row of this table
		}
		return r.ListIDs(ctx, from, t, []ids.AnyID{id})
	}
	return mm.List(ctx, from, t)
}

// planMany resolves --from and --to and lists the matching live rows of
// --from (table, then id order).
func (o ops) planMany(ctx context.Context, in MoveIn) (ManyMover, bulkPlan, error) {
	mm, ok := o.env.(ManyMover)
	if !ok {
		return nil, bulkPlan{}, errs.New(errs.Unsupported, "move --from: this build's store wiring cannot move rows in bulk")
	}
	to := strings.TrimSpace(in.To)
	if to == "" {
		return nil, bulkPlan{}, errs.New(errs.InvalidInput, "move: --to is required (a store name from .lore/stores.yaml, or repo)")
	}
	from, err := mm.AttachedStore(ctx, store.Source(strings.TrimSpace(in.From)))
	if err != nil {
		return nil, bulkPlan{}, err
	}
	if from == store.Source(to) {
		return nil, bulkPlan{}, errs.New(errs.InvalidInput, "move --from: "+string(from)+" and --to are the same store; nothing to move").
			WithHint("name another attached store with --to (`lore store list` shows them)")
	}
	_, carry := o.folderCarry(ctx)
	if carry && len(in.Where) > 0 {
		// devco D-992: a folder name lives in one store of the org, so a
		// folder carried into another store goes whole
		return nil, bulkPlan{}, errs.New(errs.InvalidInput, "move --from: "+string(from)+" moves into "+to+" under its own name, which takes the whole folder (folder names are unique across an org's stores); --where would leave rows behind in it").
			WithHint("move every row: drop --where (`lore move --from " + strings.TrimSpace(in.From) + " --to " + to + " --dry-run`), or move the matching rows into a folder of another name")
	}
	if carry && in.Copied {
		return nil, bulkPlan{}, errs.New(errs.InvalidInput, "move --from: "+string(from)+" moves into "+to+" under its own name, which takes the whole folder; --copied would leave the rows "+to+" holds no copy of behind in it").
			WithHint("move every row: drop --copied (`lore move --from " + strings.TrimSpace(in.From) + " --to " + to + " --dry-run`)")
	}
	tables := bulkTables(carry)
	match, err := wheredel.Across(in.Where, tables, "move")
	if err != nil {
		return nil, bulkPlan{}, err
	}
	p := bulkPlan{from: from, to: store.Source(to)}
	var dst store.Source // --copied: --to as attached
	if in.Copied {
		if dst, err = mm.AttachedStore(ctx, store.Source(to)); err != nil {
			return nil, bulkPlan{}, err
		}
	}
	id, _ := whereID(in.Where)
	for _, t := range tables {
		m, ok := match[t]
		if !ok {
			continue
		}
		rows, lerr := o.rowsOf(ctx, mm, from, t, id)
		if lerr != nil {
			return nil, bulkPlan{}, lerr
		}
		var there map[ids.AnyID]row.Row // --copied: --to's live rows of t
		if in.Copied {
			if there, lerr = o.liveByID(ctx, mm, dst, t, rows); lerr != nil {
				return nil, bulkPlan{}, lerr
			}
		}
		slices.SortFunc(rows, func(a, b row.Row) int { return strings.Compare(a.ID.String(), b.ID.String()) })
		for _, r := range rows {
			if r.Deleted || !m(r) {
				continue
			}
			if in.Copied {
				c, held := there[r.ID]
				if !held || !engine.SameRowCopies(r, c) {
					continue // not a copy of a row --to holds (another created_at: two rows)
				}
				if r.HLC.Compare(c.HLC) > 0 {
					p.newer++
				}
			}
			p.hits = append(p.hits, profilestore.Placed{Source: from, Row: r})
		}
	}
	return mm, p, nil
}

// holdsPrefix reports whether the built-in table t stores the ids that
// carry p.
func holdsPrefix(t row.Table, p ids.Prefix) bool {
	for _, d := range schema.Builtin() {
		if d.Name == t {
			return d.Prefix == p
		}
	}
	return false
}

// liveByID is the live rows of table t in the store to, by id, of the ids
// among rows (a bulk move's --copied: the copies --to already holds). It
// reads them by id when the Env can (IDReader), else lists the table.
func (o ops) liveByID(ctx context.Context, mm ManyMover, to store.Source, t row.Table, rows []row.Row) (map[ids.AnyID]row.Row, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	ctx = engine.WithEveryCopy(ctx)
	var got []row.Row
	var err error
	if r, ok := o.env.(IDReader); ok && len(rows) <= idReadMax {
		want := make([]ids.AnyID, len(rows))
		for i, x := range rows {
			want[i] = x.ID
		}
		got, err = r.ListIDs(ctx, to, t, want)
	} else {
		got, err = mm.List(ctx, to, t)
	}
	if err != nil {
		return nil, err
	}
	out := make(map[ids.AnyID]row.Row, len(got))
	for _, r := range got {
		if !r.Deleted {
			out[r.ID] = r
		}
	}
	return out, nil
}

// idReadMax is how many rows liveByID reads one by one before it lists
// the table instead (one read of every row file beats thousands of
// single reads).
const idReadMax = 64

// moveMany is the bulk form of row.move (see the file comment).
func (o ops) moveMany(ctx context.Context, in MoveIn) (MoveOut, error) {
	wt := engine.TimeShare(strings.TrimSpace(in.WithTime))
	if wt != "" && !slices.Contains(engine.TimeShares(), string(wt)) {
		return MoveOut{}, errs.New(errs.InvalidInput, "move: --with-time takes "+strings.Join(engine.TimeShares(), " or "))
	}
	mm, p, err := o.planMany(ctx, in)
	if err != nil {
		return MoveOut{}, err
	}
	// the full places (a linked folder arrives as the bare org name, D-697)
	out := MoveOut{From: profilestore.PlaceTo(ctx, o.env, p.from), To: profilestore.PlaceTo(ctx, o.env, p.to), DryRun: in.DryRun, copiedOnly: in.Copied}
	for _, h := range p.hits {
		def, _ := o.env.TableSchema(ctx, h.Row.Table)
		out.Rows = append(out.Rows, MovedRow{ID: h.Row.ID.String(), Table: string(h.Row.Table), From: string(h.Source), Title: opstrash.Title(h.Row, def, true)})
	}
	carry, carrying := o.folderCarry(ctx)
	if carrying {
		out.Carried = carry
	}
	if len(p.hits) == 0 {
		if carrying && !in.DryRun {
			// an empty folder still moves (D-992)
			return o.finishCarry(ctx, out)
		}
		if carrying {
			out.next = o.bulkLine(ctx, in, p)
		}
		return out, nil
	}
	// the one-row move's company-row check, for every row at once (D-659)
	if err = profilestore.RequireAdminForRows(ctx, o.env, p.hits, "move", o.bulkLine(ctx, in, p), ""); err != nil {
		return MoveOut{}, err
	}
	refs := make([]engine.Ref, len(p.hits))
	for i, h := range p.hits {
		refs[i] = engine.Ref{Store: h.Source, Table: h.Row.Table, ID: h.Row.ID}
	}
	// D-724: read before the move (after it the rows are in --to, one
	// copy each), listed by the dry run and the run alike; --copied
	// brings no row --to lacks (each is a copy of one there, D-1162)
	if !in.Copied {
		if out.Duplicates, err = o.nearDuplicates(ctx, p); err != nil {
			return MoveOut{}, err
		}
	}
	out.NewerKept = p.newer
	out.setup = setupFlag(ctx)
	does := "move " + strconv.Itoa(len(refs)) + " row(s) from " + profilestore.PlaceTo(ctx, o.env, p.from) + " to " + profilestore.PlaceTo(ctx, o.env, p.to)
	if in.DryRun {
		// the real run's refusals come first (D-717 secrets, D-761 every
		// other check): a preview never prints a next step that would be
		// refused
		plan := engine.MoveOptions{DropInternal: in.DropInternal, WithTime: wt, SecretRerun: o.bulkLine(ctx, in, p), KeepNewer: in.Copied}
		planned, perr := mm.PlanMove(moveAsk(ctx, does, o.bulkLine(ctx, in, p)), refs, p.to, plan)
		if perr != nil {
			return MoveOut{}, perr
		}
		out.addRowWarnings(planned.Rows)
		out.next = o.bulkLine(ctx, in, p)
		return out, nil
	}
	mv, err := mm.MoveMany(moveAsk(ctx, does, o.bulkLine(ctx, in, p)), refs, p.to, engine.MoveOptions{DropInternal: in.DropInternal, WithTime: wt, SecretRerun: o.bulkLine(ctx, in, p), KeepNewer: in.Copied})
	if err != nil {
		return MoveOut{}, err
	}
	out.addRowWarnings(mv.Rows)
	if carrying {
		return o.finishCarry(ctx, out)
	}
	return out, nil
}

// finishCarry ends a move that carries its folder (D-992): the folder made
// in the new store with the old one's links, the old folder removed.
func (o ops) finishCarry(ctx context.Context, out MoveOut) (MoveOut, error) {
	done, err := o.env.(FolderCarrier).FinishFolderCarry(ctx)
	if err != nil {
		return MoveOut{}, err
	}
	out.Carried = done
	return out, nil
}

// addRowWarnings files each moved row's warnings under o, prefixed with
// the row's id: an expected line (noteCode) as a note, any other as a
// warning. The dry run and the run print the same lines.
func (o *MoveOut) addRowWarnings(rows []engine.Written) {
	for _, w := range rows {
		for _, wn := range w.Warnings {
			msg := w.Row.ID.String() + ": " + wn.Message
			if noteCode(wn.Code) {
				o.Notes = append(o.Notes, msg)
			} else {
				o.Warnings = append(o.Warnings, msg)
			}
		}
	}
}

// noteCode reports whether a move's warning code is an expected line, not
// a warning: the client-move lines of TQ3, a tag copied into the
// target place (devco D-891) and the rows that moved with a row
// (devco:D-1161).
func noteCode(c engine.WarnCode) bool {
	switch c {
	case engine.WarnTimeKeptBack, engine.WarnInternalKeptBack, engine.WarnTimeTotals, engine.WarnTagCopied, engine.WarnOverlapShared, engine.WarnFollowersMoved:
		return true
	}
	return false
}

// nearDuplicates is what the Env's NearDuplicateFinder lists for the
// rows of p moving into p.to (nil without one).
func (o ops) nearDuplicates(ctx context.Context, p bulkPlan) ([]opsstores.NearDuplicate, error) {
	f, ok := o.env.(NearDuplicateFinder)
	if !ok {
		return nil, nil
	}
	moving := make([]row.Row, len(p.hits))
	for i, h := range p.hits {
		moving[i] = h.Row
	}
	moving, err := o.notHeldIn(ctx, p.to, moving)
	if err != nil || len(moving) == 0 {
		return nil, err
	}
	return f.MoveNearDuplicates(ctx, moving, p.to)
}

// notHeldIn is moving without the rows the store to already holds a live
// copy of (the same id: nothing new arrives, so no near-duplicate can).
// It looks only when the Env reads by id (IDReader) and few rows move;
// otherwise moving comes back whole. Why (devco:D-1162, bug hunt H-423):
// the per-row fix of a copied_id, `lore row move --from repo --where
// id=<id> --to <store> --yes`, spent most of its time listing every row
// of --to to compare one row that --to already holds.
func (o ops) notHeldIn(ctx context.Context, to store.Source, moving []row.Row) ([]row.Row, error) {
	if _, ok := o.env.(IDReader); !ok || len(moving) > idReadMax {
		return moving, nil
	}
	mm, ok := o.env.(ManyMover)
	if !ok {
		return moving, nil
	}
	dst, err := mm.AttachedStore(ctx, to)
	if err != nil {
		return moving, nil // an unknown --to: the move itself names it
	}
	byTable := map[row.Table][]row.Row{}
	for _, r := range moving {
		byTable[r.Table] = append(byTable[r.Table], r)
	}
	held := map[row.Table]map[ids.AnyID]row.Row{}
	for _, t := range slices.Sorted(maps.Keys(byTable)) {
		if held[t], err = o.liveByID(ctx, mm, dst, t, byTable[t]); err != nil {
			return nil, err
		}
	}
	return slices.DeleteFunc(slices.Clone(moving), func(r row.Row) bool {
		_, there := held[r.Table][r.ID]
		return there
	}), nil
}

// moveManyQuestion is the bulk move's question: where the rows go and who
// will see them, how many, and the first rows by title. A dry run asks
// nothing (engine needsConfirm).
func (o ops) moveManyQuestion(ctx context.Context, in MoveIn) (string, error) {
	_, p, err := o.planMany(ctx, in)
	if err != nil {
		return "", err
	}
	if len(p.hits) == 0 {
		if c, ok := o.folderCarry(ctx); ok {
			return "This moves the folder, which holds no rows:\n" + c.text(true) + "Move it?", nil // D-992
		}
		return "", nil // the move answers "nothing matches" without asking
	}
	if err = profilestore.RequireAdminForRows(ctx, o.env, p.hits, "move", o.bulkLine(ctx, in, p), ""); err != nil {
		return "", err // refused before any question (D-659)
	}
	var b strings.Builder
	if in.Copied {
		b.WriteString(copiedLine(len(p.hits), p.newer, string(p.from), string(p.to)) + ":\n")
	} else {
		b.WriteString("This moves " + strconv.Itoa(len(p.hits)) + " row(s) from " + string(p.from) + "; they become visible to everyone with access to " + string(p.to))
		if c, ok := o.env.(Classer); ok {
			if cl, cerr := c.StoreClass(ctx, p.to); cerr == nil && cl != "" {
				b.WriteString(" (" + string(cl) + ")")
			}
		}
		b.WriteString(":\n")
	}
	for i, h := range p.hits {
		if i == bulkListed {
			b.WriteString("  … and " + strconv.Itoa(len(p.hits)-bulkListed) + " more\n")
			break
		}
		def, _ := o.env.TableSchema(ctx, h.Row.Table)
		b.WriteString("  " + strconv.Quote(opstrash.Title(h.Row, def, true)) + " (" + h.Row.ID.String() + ")\n")
	}
	if c, ok := o.folderCarry(ctx); ok {
		b.WriteString(c.text(true))
	}
	b.WriteString("Every row keeps its id; one commit in " + string(p.to) + " and one in " + string(p.from) + ". Move them?")
	return b.String(), nil
}

// copiedLine is the question's first line for a --copied move of n rows,
// newer of them newer in from (devco:D-1162).
func copiedLine(n, newer int, from, to string) string {
	l := "This settles " + strconv.Itoa(n) + " row(s) live in both " + from + " and " + to + " (copies of one row: same id): each keeps one copy, its newest text, in " + to
	if newer > 0 {
		l += " (" + strconv.Itoa(newer) + " are newer in " + from + ": their text replaces the older copy in " + to + ")"
	}
	return l + "; the copies in " + from + " become tombstones"
}

// bulkListed is how many rows the question and the text name one by one.
const bulkListed = 20

// bulkText is the human form of a bulk move (or its dry run).
func (o MoveOut) bulkText() string {
	var b strings.Builder
	n := strconv.Itoa(len(o.Rows))
	switch {
	case len(o.Rows) == 0 && o.Carried.Folder != "":
		b.WriteString(o.Carried.text(o.DryRun))
		if o.next != "" {
			b.WriteString("next: " + o.next + "\n")
		}
		return b.String()
	case len(o.Rows) == 0 && o.copiedOnly:
		b.WriteString("no live row in " + o.From + " has a copy in " + o.To + "; nothing to settle\n")
		return b.String()
	case len(o.Rows) == 0:
		b.WriteString("no live row in " + o.From + " matches; nothing to move\n")
		return b.String()
	case o.copiedOnly && o.DryRun:
		b.WriteString("would settle " + n + " row(s) live in both " + o.From + " and " + o.To + " on one copy each, the newest text, in " + o.To + newerText(o.NewerKept, o.From, "would replace") + "; the copies in " + o.From + " would become tombstones (nothing written, --dry-run):\n")
	case o.copiedOnly:
		b.WriteString("✓ settled " + n + " row(s) live in both " + o.From + " and " + o.To + ": one copy each, the newest text, in " + o.To + newerText(o.NewerKept, o.From, "replaced") + "; the copies in " + o.From + " are tombstoned (one commit in each store)\n")
	case o.DryRun:
		b.WriteString("would move " + n + " row(s) from " + o.From + " to " + o.To + " (nothing written, --dry-run):\n")
	default:
		b.WriteString("✓ moved " + n + " row(s) from " + o.From + " to " + o.To + " (same ids; one commit in each store; the old copies are tombstoned)\n")
	}
	counts := map[string]int{}
	for _, r := range o.Rows {
		counts[r.Table]++
	}
	tables := make([]string, 0, len(counts))
	for t := range counts {
		tables = append(tables, t)
	}
	slices.Sort(tables)
	parts := make([]string, len(tables))
	for i, t := range tables {
		parts[i] = t + " " + strconv.Itoa(counts[t])
	}
	b.WriteString("  " + strings.Join(parts, ", ") + "\n")
	if o.DryRun {
		for i, r := range o.Rows {
			if i == bulkListed {
				b.WriteString("  … and " + strconv.Itoa(len(o.Rows)-bulkListed) + " more (--json lists every row)\n")
				break
			}
			b.WriteString("  " + r.ID + "  " + r.Title + "\n")
		}
	}
	// the moved row's bare id names one live row once moved (the old
	// copy is a tombstone), so no "once pushed" condition (D-724)
	for _, l := range (opsstores.NearDupPrint{Place: o.To, From: o.From, Dry: o.DryRun, Suffix: o.setup}).Lines(o.Duplicates) {
		b.WriteString(l + "\n")
	}
	if o.Carried.Folder != "" {
		b.WriteString(o.Carried.text(o.DryRun))
	}
	for _, n := range o.Notes {
		b.WriteString("  " + n + "\n")
	}
	for _, w := range o.Warnings {
		b.WriteString("  warning: " + w + "\n")
	}
	if o.next != "" {
		b.WriteString("next: " + o.next + "\n")
	}
	return b.String()
}

// newerText is the bulk text's note on the rows newer in from ("" none).
func newerText(n int, from, verb string) string {
	if n == 0 {
		return ""
	}
	return " (" + strconv.Itoa(n) + " newer in " + from + ": their text " + verb + " the older copy)"
}

// text is the carry's line: what moves with the folder and what happens to
// the folder it leaves (dry: would).
func (c FolderCarry) text(dry bool) string {
	links := ""
	if c.Links > 0 {
		links = " and its " + strconv.Itoa(c.Links) + " repo link(s)"
	}
	if dry {
		return "would move folder " + c.Folder + " from " + c.From + " to " + c.To + " with its settings" + links + "; " + c.From + " would be removed (folder names are unique across an org's stores)\n"
	}
	gone := c.From + " removed"
	if c.Batch != "" {
		gone += " (what was left in it, its old project row, is in that store's trash under " + c.Batch + ")"
	}
	return "✓ moved folder " + c.Folder + " to " + c.To + " with its settings" + links + "; " + gone + "\n"
}
