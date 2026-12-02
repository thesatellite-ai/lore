// Package batch defines the `batch` noun's read operations (layer L5,
// CLI_REFERENCE 3.10): `lore batch list` and `lore batch show`.
//
// XQ1: every bulk action of every noun writes under one bat_ id with a kind
// (task, meta, delete, resource, import, secrets), and that id is carried on
// the audit event of each row it wrote; a batch is never a row. So these
// operations only read the batch log (Env.BatchEvents). In 0.1.18 that log
// is machine-local (Q-R3-8: a batch is visible on the machine that ran it).
// `lore batch undo` (undo.go) reverts delete and create batches (FA-DEL-3).
package batch

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/plural"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/ops/internal/bulk"
	"github.com/thesatellite-ai/lore/ops/internal/dateflag"
	"github.com/thesatellite-ai/lore/ops/internal/lookup"
	"github.com/thesatellite-ai/lore/ops/internal/opclock"
	"github.com/thesatellite-ai/lore/ops/internal/textcut"
	"github.com/thesatellite-ai/lore/ops/internal/upgrade"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// Operation names (`lore batch …`, REST /v1/batches).
const (
	Noun   = "batch"
	OpList = "batch.list"
	OpShow = "batch.show"
)

// Output words.
const (
	// sampleRows is how many rows `batch show` lists without --all (the
	// CLI_REFERENCE sample shows a few ids, then the --all hint).
	sampleRows = 10
	timeLayout = "2006-01-02 15:04"
	// jsonTimeLayout is at in --json and REST: UTC RFC 3339 with
	// milliseconds, like every row time (the text keeps timeLayout).
	jsonTimeLayout = "2006-01-02T15:04:05.000Z07:00"
	dateLayout     = "2006-01-02"
	handleSign     = "@"
	fieldHand      = "handle"
	fieldName      = "display_name"
	fieldKey       = "stable_key"
	hoursInDay     = 24
	daySuffix      = "d"
)

// Kind is a batch's kind (bulk.Kind, re-exported so the composition root,
// which cannot import ops/internal, can type the log it reads).
type Kind = bulk.Kind

// Event is one audit event of a batch, as the batch log keeps it: names
// and ids only, never a field value (engine.Event's rule).
type Event struct {
	Batch  ids.ID[ids.Batch]
	Kind   Kind
	Op     string // the operation that wrote it ("resource.delete")
	Action string // create, update, delete, purge
	Store  store.Source
	Table  row.Table
	ID     ids.AnyID
	Actor  ids.ID[ids.Actor]
	At     time.Time
	// Notes is where the row went: the shared notes or a code branch's
	// notes (a branch layer); "" when the log cannot tell (a line older
	// than devco:D-1052). Branch is the code branch of a NotesLayer row.
	Notes  Notes
	Branch string
}

// Notes is where a batch's row went (devco:D-1052): `lore batch undo`
// puts shared rows back in the shared notes on any code branch, and
// refuses a layer row's undo on a branch other than the row's own.
type Notes string

// The places a batch row goes.
const (
	// NotesShared is the folder's shared notes (no branch layer).
	NotesShared Notes = "shared"
	// NotesLayer is a code branch's own notes (a branch layer).
	NotesLayer Notes = "layer"
)

// Env is what the batch operations read; *wire.App implements it.
type Env interface {
	// BatchEvents returns every event of every batch this machine
	// recorded, in the order they were written.
	BatchEvents(ctx context.Context) ([]Event, error)
}

// Actors is the optional Env upgrade `--by` uses to find an actor by
// handle, display name or stable key (wire.App has it). Without it --by
// takes an act_ id only.
type Actors interface {
	List(ctx context.Context, source store.Source, table row.Table) ([]row.Row, error)
	Stores() []store.Source
}

// ListIn is the input of batch.list.
type ListIn struct {
	// By is always an actor (XQ8): an act_ id or @handle.
	By    op.ActorRef `json:"by,omitempty" flag:"by" desc:"only batches by this actor (@handle, stable key or act_ id)"`
	Since string      `json:"since,omitempty" flag:"since" desc:"only batches since a date (YYYY-MM-DD or a date phrase: yesterday, 2 days ago, last week) or a duration (36h, 7d)"`
	Kind  string      `json:"kind,omitempty" flag:"kind" desc:"only batches of this kind: task | meta | delete | resource | import | secrets | archive | apply"`
	// --limit / --page: the shared paging flags of every list (op.PageFlags, T-4).
	op.PageFlags
}

// ShowIn is the input of batch.show.
type ShowIn struct {
	ID  string `json:"id" arg:"0" desc:"the batch id (bat_…)"`
	All bool   `json:"all,omitempty" flag:"all" desc:"list every row instead of a sample"`
}

// Summary is one batch as listed.
type Summary struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	Op    string `json:"op"`
	Actor string `json:"actor"`
	At    string `json:"at"`
	// Rows is how many distinct rows the batch wrote (BUGFIX-08): a row
	// the batch deleted and a later `lore trash restore` brought back
	// (logged under the same bat_ id) is one row, not two. Stores counts
	// distinct rows per store the same way.
	Rows   int     `json:"rows"`
	Stores []Count `json:"stores"`
	// Actions counts the logged writes per action (trash 1, restore 1):
	// every event of the batch, so a restore stays visible.
	Actions []Count `json:"actions"`
	// stores and actions are the tallies Stores and Actions are built from.
	stores, actions map[string]int
	// seen is the distinct rows counted in Rows.
	seen map[rowKey]bool
	// shown is At as the text prints it (local, minutes); "" for a
	// summary decoded from JSON, which prints At as given.
	shown string
	// byLabel is Actor as the text shows it: the @handle or display name
	// the roster knows ("" = the act_ id; --json keeps the id).
	byLabel string
}

// Count is how many rows of a batch one store (or one action) holds.
type Count struct {
	Name string `json:"name"`
	Rows int    `json:"rows"`
}

// RowRef is one row a batch wrote.
type RowRef struct {
	ID     string `json:"id"`
	Table  string `json:"table"`
	Store  string `json:"store"`
	Action string `json:"action"`
}

// ListOut is the output of batch.list.
type ListOut struct {
	Data  []Summary `json:"data"`
	Count int       `json:"count"`
}

// ShowOut is the output of batch.show.
type ShowOut struct {
	Data    Summary  `json:"data"`
	RowList []RowRef `json:"row_list"`
	// Shown is how many of RowList the human text printed.
	Shown int `json:"-"`
}

// Ops returns the batch operations bound to env, for op.NewRegistry.
func Ops(env Env) []op.Entry {
	o := ops{env: env}
	errsRead := []errs.Code{errs.InvalidInput, errs.InvalidID, errs.NotFound, errs.Internal}
	return []op.Entry{
		op.Define(op.Spec{Name: OpList, Summary: "List bulk actions (batches) run on this machine",
			Permission: op.PermRead, Access: op.AccessRead, Errors: errsRead,
			Examples: []op.Example{{Title: "import batches as JSON", CLI: "lore batch list --kind import --json", Want: `"data"`}}}, o.list),
		op.Define(op.Spec{Name: OpShow, Summary: "Show one batch: its kind, who ran it and the rows it wrote",
			Permission: op.PermRead, Access: op.AccessRead, Errors: errsRead, Examples: []op.Example{{Title: "what one bulk action wrote", CLI: "lore batch show --id bat_9e02"}}}, o.show),
		undoEntry(o),
		applyEntry(o),
		importDocsEntry(o),
	}
}

// ops binds the run functions to one Env.
type ops struct{ env Env }

func (o ops) list(ctx context.Context, in ListIn) (ListOut, error) {
	var kind bulk.Kind
	if in.Kind != "" {
		kind = bulk.Kind(in.Kind)
		if !kind.Valid() {
			return ListOut{}, errs.New(errs.InvalidInput, "batch list: --kind "+strconv.Quote(in.Kind)+" is not one of "+kindNames())
		}
	}
	since, err := sinceOf(in.Since, opclock.Now(o.env)) // the app clock the batch rows were stamped with
	if err != nil {
		return ListOut{}, err
	}
	by, err := o.actorOf(ctx, string(in.By))
	if err != nil {
		return ListOut{}, err
	}
	evs, err := o.env.BatchEvents(ctx)
	if err != nil {
		return ListOut{}, err
	}
	out := ListOut{Data: []Summary{}}
	for _, s := range summarize(evs) {
		if kind != "" && s.Kind != string(kind) || by != "" && s.Actor != by || !since.IsZero() && s.at.Before(since) {
			continue
		}
		out.Data = append(out.Data, s.Summary)
	}
	out.Count = len(out.Data)
	names := o.actorNames(ctx)
	for i := range out.Data {
		out.Data[i].byLabel = names[out.Data[i].Actor]
	}
	return out, nil
}

// maxQuotedID caps how much of a bad id an error repeats (the same cap
// ops/content uses), so a huge value never floods the message.
const maxQuotedID = 48

func (o ops) show(ctx context.Context, in ShowIn) (ShowOut, error) {
	id, err := ids.Parse[ids.Batch](strings.TrimSpace(in.ID))
	if err != nil {
		// The one lookup rule (ops/internal/lookup): a value that cannot be
		// a bat_ id names no batch, so it answers E_NOT_FOUND like an
		// unknown batch, never E_INVALID_ID (that stays for new rows).
		return ShowOut{}, lookup.BadID("batch: \""+textcut.Cut(strings.TrimSpace(in.ID), maxQuotedID, maxQuotedID)+"\" is not a batch id (bat_…)", err)
	}
	evs, err := o.env.BatchEvents(ctx)
	if err != nil {
		return ShowOut{}, err
	}
	var mine []Event
	for _, ev := range evs {
		if ev.Batch == id {
			mine = append(mine, ev)
		}
	}
	if len(mine) == 0 {
		return ShowOut{}, errs.New(errs.NotFound, "batch "+id.String()+" is not in this machine's batch log").
			WithHint("lore batch list shows the batches run on this machine")
	}
	sums := summarize(mine)
	out := ShowOut{Data: sums[0].Summary, RowList: make([]RowRef, 0, len(mine))}
	for _, ev := range mine {
		out.RowList = append(out.RowList, RowRef{ID: ev.ID.String(), Table: ev.Table.String(), Store: string(ev.Store), Action: ev.Action})
	}
	out.Shown = len(out.RowList)
	if !in.All && out.Shown > sampleRows {
		out.Shown = sampleRows
	}
	out.Data.byLabel = o.actorNames(ctx)[out.Data.Actor]
	return out, nil
}

// actorNames maps each live actor of the attached stores to how a line
// names it: "@handle", else its display name (bug hunt B3-11: batch and
// trash lines printed act_ ids while every other list printed the name).
// An Env without the Actors upgrade, or a roster read that fails, gives
// no names, so the lines keep the ids.
func (o ops) actorNames(ctx context.Context) map[string]string {
	out := map[string]string{}
	a, ok := upgrade.As[Actors](o.env)
	if !ok {
		return out
	}
	for _, src := range engine.ReadStoresOf(a) {
		rows, err := a.List(ctx, src, schema.TableActors)
		if err != nil {
			return out
		}
		for _, r := range rows {
			if r.Deleted {
				continue
			}
			if h := text(r, fieldHand); h != "" {
				out[r.ID.String()] = handleSign + h
			} else if n := text(r, fieldName); n != "" {
				out[r.ID.String()] = n
			}
		}
	}
	return out
}

// rowKey is one row of a batch (store, table, id).
type rowKey struct {
	store store.Source
	table row.Table
	id    ids.AnyID
}

// summary is a Summary plus its time for filtering.
type summary struct {
	Summary
	at time.Time
}

// summarize groups events by batch, newest batch first. A batch's kind,
// op and actor are its first event's (one bulk action has one of each).
func summarize(evs []Event) []summary {
	by := map[ids.ID[ids.Batch]]*summary{}
	var order []ids.ID[ids.Batch]
	for _, ev := range evs {
		s, ok := by[ev.Batch]
		if !ok {
			s = &summary{Summary: Summary{ID: ev.Batch.String(), Kind: string(ev.Kind), Op: ev.Op, Actor: ev.Actor.String(),
				At: ev.At.UTC().Format(jsonTimeLayout), shown: ev.At.Local().Format(timeLayout), stores: map[string]int{}, actions: map[string]int{}, seen: map[rowKey]bool{}}, at: ev.At}
			by[ev.Batch] = s
			order = append(order, ev.Batch)
		}
		s.actions[ev.Action]++
		if k := (rowKey{store: ev.Store, table: ev.Table, id: ev.ID}); !s.seen[k] {
			s.seen[k] = true
			s.Rows++
			s.stores[string(ev.Store)]++
		}
	}
	out := make([]summary, 0, len(order))
	for _, id := range order {
		s := by[id]
		s.Stores, s.Actions = tally(s.stores), tally(s.actions)
		out = append(out, *s)
	}
	slices.SortStableFunc(out, func(a, b summary) int { return b.at.Compare(a.at) })
	return out
}

// sinceOf parses --since: a date, a Go duration or a day count ("7d").
func sinceOf(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if t, err := time.ParseInLocation(dateLayout, s, time.Local); err == nil {
		return t, nil
	}
	if n, ok := strings.CutSuffix(s, daySuffix); ok {
		if d, err := strconv.Atoi(n); err == nil && d >= 0 {
			return now.Add(-time.Duration(d) * hoursInDay * time.Hour), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(-d), nil
	}
	if at, ok := dateflag.SinceAt(now, s); ok {
		return at, nil
	}
	return time.Time{}, errs.New(errs.InvalidInput, "batch list: --since "+strconv.Quote(s)+": want a date (YYYY-MM-DD or a date phrase: 2 days ago, last week) or a duration (36h, 7d)")
}

// actorOf resolves --by to an act_ id string ("" = no filter).
func (o ops) actorOf(ctx context.Context, by string) (string, error) {
	by = strings.TrimSpace(by)
	if by == "" {
		return "", nil
	}
	if id, err := ids.Parse[ids.Actor](by); err == nil {
		return id.String(), nil
	}
	name := strings.TrimPrefix(by, handleSign)
	a, ok := upgrade.As[Actors](o.env)
	if !ok {
		return "", errs.New(errs.InvalidInput, "batch list: --by "+by+": this surface resolves no handles or stable keys; pass the act_ id")
	}
	for _, src := range engine.ReadStoresOf(a) {
		rows, err := a.List(ctx, src, schema.TableActors)
		if err != nil {
			return "", err
		}
		for _, r := range rows {
			if r.Deleted {
				continue
			}
			if text(r, fieldHand) == name || text(r, fieldName) == name || text(r, fieldKey) == by {
				return r.ID.String(), nil
			}
		}
	}
	return "", errs.New(errs.NotFound, "batch list: no actor "+by+" in the attached stores").WithHint("lore actor list")
}

// text reads a text field ("" when absent).
func text(r row.Row, name string) string {
	v, ok := r.Fields[name]
	if !ok || v == nil || v.Kind() == value.KindNull {
		return ""
	}
	return v.String()
}

// kindNames lists the kinds for a message.
func kindNames() string {
	ks := bulk.Kinds()
	out := make([]string, len(ks))
	for i, k := range ks {
		out[i] = string(k)
	}
	return strings.Join(out, ", ")
}

// Text implements op.Texter.
func (o ListOut) Text() string {
	if len(o.Data) == 0 {
		return "no batches on this machine\n"
	}
	var b strings.Builder
	for _, s := range o.Data {
		b.WriteString(s.line(true))
	}
	return b.String()
}

// by is who ran the batch as a line shows it (byLabel, else the act_ id).
func (s Summary) by() string {
	if s.byLabel != "" {
		return s.byLabel
	}
	return s.Actor
}

// line is the CLI_REFERENCE 3.10 header line of a batch.
// withActions adds the per-action counts when the batch holds more than
// one action (list; show prints them on its own kind line).
func (s Summary) line(withActions bool) string {
	at := s.shown
	if at == "" {
		at = s.At
	}
	line := "batch " + s.ID + "  " + s.Kind + "  " + strings.ReplaceAll(s.Op, ".", " ") + "  by " + s.by() + "  " + at + "  " +
		plural.Count(s.Rows, "row") + " (" + counts(s.Stores) + ")"
	if withActions && len(s.Actions) > 1 { // a later restore or purge of the batch: say so beside the row count
		line += "; " + counts(s.Actions)
	}
	return line + "\n"
}

// tally turns counts by name into a list in name order.
func tally(m map[string]int) []Count {
	out := make([]Count, 0, len(m))
	for k, n := range m {
		out = append(out, Count{Name: k, Rows: n})
	}
	slices.SortFunc(out, func(a, b Count) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// counts renders "agency 5, repo 9".
func counts(cs []Count) string {
	parts := make([]string, len(cs))
	for i, c := range cs {
		parts[i] = c.Name + " " + strconv.Itoa(c.Rows)
	}
	return strings.Join(parts, ", ")
}

// Text implements op.Texter.
func (o ShowOut) Text() string {
	var b strings.Builder
	b.WriteString(o.Data.line(false))
	b.WriteString("  kind: " + o.Data.Kind + "; " + counts(o.Data.Actions) + "\n")
	for _, r := range o.RowList[:o.Shown] {
		b.WriteString("  " + r.Action + " " + r.ID + " (" + r.Table + ", " + r.Store + ")\n")
	}
	if rest := len(o.RowList) - o.Shown; rest > 0 {
		b.WriteString("  … " + strconv.Itoa(rest) + " more (lore batch show --id " + o.Data.ID + " --all)\n")
	}
	return b.String()
}
