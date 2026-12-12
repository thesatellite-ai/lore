package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/thesatellite-ai/lore/ops/internal/auditrec"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/contextfit"
	"github.com/thesatellite-ai/lore/logic/filter"
	"github.com/thesatellite-ai/lore/logic/fuzzyname"
	"github.com/thesatellite-ai/lore/logic/plural"
	"github.com/thesatellite-ai/lore/logic/refpoint"
	"github.com/thesatellite-ai/lore/logic/sortspec"
	"github.com/thesatellite-ai/lore/logic/textwidth"
	"github.com/thesatellite-ai/lore/model/canon"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/ops/internal/bulk"
	"github.com/thesatellite-ai/lore/ops/internal/expand"
	"github.com/thesatellite-ai/lore/ops/internal/metalist"
	"github.com/thesatellite-ai/lore/ops/internal/opclock"
	"github.com/thesatellite-ai/lore/ops/internal/resname"
	"github.com/thesatellite-ai/lore/ops/internal/trashline"
	"github.com/thesatellite-ai/lore/ops/internal/upgrade"
	"github.com/thesatellite-ai/lore/ops/internal/wheredel"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// Resource operations (CLI_REFERENCE 3.2, spec 9.6): generic ops with the
// kind as an argument; a resource row holds its values in `fields`, a JSON
// object keyed by the fld_ id of each kind field, so renaming a field never
// touches a row.
const (
	OpResAdd     = "resource.add"
	OpResEdit    = "resource.edit"
	OpResShow    = "resource.show"
	OpResList    = "resource.list"
	OpResDelete  = "resource.delete"
	OpResArchive = "resource.archive"
	OpResCheck   = "resource.check"
	OpResStale   = "resource.stale"
)

// resources field names (schema.Builtin).
const (
	rKind        = "kind"
	rName        = "name"
	rFields      = "fields"
	rArchivedAt  = "archived_at"
	rLastChecked = "last_checked"
	rReplacedBy  = "replaced_by"
)

// Limits and words of the resource ops.
const (
	maxResourceName = 128
	setSep          = "="
	maskedValue     = "•••"
	hoursPerDay     = 24
	dateOnly        = "2006-01-02"
)

// snakeName is a snake_case name (kinds, fields, resource names, keys).
var snakeName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// ResAddIn is the input of resource.add.
type ResAddIn struct {
	Kind string   `json:"kind" arg:"0" desc:"the kind (name or knd_ id)"`
	Name string   `json:"name" arg:"1" desc:"the resource name (snake_case, or DNS / IP under the kind's name format)"`
	Set  []string `json:"set,omitempty" flag:"set" desc:"field=value (repeatable; ref fields take resource names)"`
	To   string   `json:"to,omitempty" flag:"to" desc:"where the row is written (repo, <store>, <store>/<folder>; default: the store folder this repo is linked to, else repo)"`
	ResValueFlags
	// MetaFlags: --meta, --meta-json, --meta-stdin (engine binds them, R13).
	engine.MetaFlags
}

// ResValueFlags are the two other ways to give a value (RES-OQ4).
type ResValueFlags struct {
	SetJSON  []string `json:"set_json,omitempty" flag:"set-json" desc:"field=<json> (repeatable; for list and json fields)"`
	SetStdin string   `json:"set_stdin,omitempty" flag:"set-stdin" desc:"read this field's value from stdin (keeps it out of shell history)"`
	// Prompt asks for these fields at the terminal (RES 3.3; @required =
	// every required field not given, FA-RES-1); refused off a terminal.
	Prompt []string `json:"prompt,omitempty" flag:"prompt" desc:"type this field's value at the terminal, hidden when sensitive (repeatable; @required = every missing required field)"`
}

// ResEditIn is the input of resource.edit.
type ResEditIn struct {
	// --store <org>[/<folder>] (devco D-586): where the resource is, so
	// the write runs from any folder, as resource list reads.
	op.StoreFlag
	Name  string   `json:"id,omitempty" arg:"0" flag:"id" alias:"name" desc:"the resource (name or res_ id); leave out for the bulk form --where"`
	Set   []string `json:"set,omitempty" flag:"set" desc:"field=value (repeatable)"`
	Unset []string `json:"unset,omitempty" flag:"unset" desc:"field to remove (repeatable)"`
	BulkWhere
	Archive bool `json:"archive,omitempty" flag:"archive" desc:"bulk: archive every matching resource"`
	ResValueFlags
	// MetaFlags: --meta, --meta-json, --meta-stdin (engine binds them, R13).
	engine.MetaFlags
}

// ResRef names one resource.
type ResRef struct {
	Name          string `json:"id" arg:"0" flag:"id" alias:"name" desc:"the resource (name or res_ id)"`
	ShowSensitive bool   `json:"show_sensitive,omitempty" flag:"show-sensitive" desc:"print sensitive values (asks first)"`
}

// ResShowIn is the input of resource.show: the resource and --expand,
// which fills in the ${var:…}, ${res:…}, ${row:…} and ${env:…}
// references of its text values as every other show does (SECRETS 2.7,
// 12); stored values never change and a sensitive value is never expanded.
type ResShowIn struct {
	// --store <store> (devco D-499): the read names its store.
	op.StoreFlag
	// Name takes --name as well as --id (devco D-792): "the person named
	// alice-ng" reads as --kind person --name alice-ng.
	Name string `json:"id" arg:"0" flag:"id" alias:"name" desc:"the resource (name or res_ id)"`
	// Kind narrows the name to one kind, so a name two kinds share is not
	// ambiguous (devco D-792).
	Kind          string `json:"kind,omitempty" flag:"kind" desc:"only a resource of this kind (name or knd_ id)"`
	ShowSensitive bool   `json:"show_sensitive,omitempty" flag:"show-sensitive" desc:"print sensitive values (asks first)"`
	expand.Flag
	// WithRefs adds every row whose text references the resource, body in
	// full, newest first (devco D-792, owner P-19): everything about X in
	// one read. MaxRefs caps how many are printed.
	WithRefs bool `json:"with_refs,omitempty" flag:"with-refs" desc:"also print every row that references it (memories, tasks, decisions, …), body in full, newest first, from every folder of the store"`
	MaxRefs  int  `json:"max_refs,omitempty" flag:"max-refs" min:"1" desc:"with --with-refs: print at most this many rows (default 20); the rest are counted"`
}

// RoutedStore implements op.StoreRouter. With --with-refs a --store that
// names one folder (me/work) opens every folder of that store (me), so a
// note in me/journal about a person kept in me/work is listed (devco
// D-792); resShow still looks the resource up in the named folder only.
func (in ResShowIn) RoutedStore() string {
	if base, ok := in.widened(); ok {
		return base
	}
	return in.Store
}

// widened is the store a --with-refs read of one folder opens instead
// (me for --store me/work); ok is false when the read is not widened.
func (in ResShowIn) widened() (string, bool) {
	base, _, isFolder := strings.Cut(in.Store, "/")
	return base, in.WithRefs && isFolder
}

// ResDeleteIn is the input of resource.delete: one resource by name, or
// the bulk form --kind with --where (CLI_REFERENCE 3.2, XQ1, XQ2).
type ResDeleteIn struct {
	// --store <org>[/<folder>] (alias --to, devco D-615): where the row it
	// names is, so the write runs from any folder as reads take --store.
	op.StoreFlag
	Name   string   `json:"id,omitempty" arg:"0" flag:"id" alias:"name" desc:"the resource (name or res_ id); leave out for the bulk form --kind --where"`
	Reason string   `json:"reason,omitempty" flag:"reason" desc:"why (recorded in the audit log)"`
	Kind   string   `json:"kind,omitempty" flag:"kind" desc:"bulk: delete every resource of this kind matching --where (one batch)"`
	Where  []string `json:"where,omitempty" flag:"where" desc:"bulk: filter on a field, as resource list --where (repeatable; all must match)"`
	DryRun bool     `json:"dry_run,omitempty" flag:"dry-run" desc:"bulk: list what would be deleted; write nothing"`
	// WithDependents puts every resource that refers to it (recursively,
	// the impact set of 3.21) into the same batch (RES 3.23); always asks.
	WithDependents bool `json:"with_dependents,omitempty" flag:"with-dependents" desc:"also delete every resource that refers to it, recursively (one batch; asks and lists them)"`
	// PurgeFlags: --purge / --confirm (engine binds them, P3-DEL-1).
	op.PurgeFlags
}

// ResDeleteOut is the output of resource.delete: the one row's id and
// store (the single form, unchanged), or the batch and its rows (bulk).
type ResDeleteOut struct {
	ID     string   `json:"id,omitempty"`
	Store  string   `json:"store,omitempty"`
	Batch  string   `json:"batch,omitempty"`
	DryRun bool     `json:"dry_run,omitempty"`
	Count  int      `json:"count,omitempty"`
	IDs    []string `json:"ids,omitempty"`
	Human  string   `json:"-"`
}

// Text implements op.Texter.
func (o ResDeleteOut) Text() string { return o.Human }

// ResNameIn names one resource for archive and check.
type ResNameIn struct {
	// --store <org>[/<folder>] (devco D-586): where the resource is, so
	// the write runs from any folder, as resource list reads.
	op.StoreFlag
	Name string `json:"id" arg:"0" flag:"id" alias:"name" desc:"the resource (name or res_ id)"`
}

// ResListIn is the input of resource.list.
type ResListIn struct {
	// --store <store> (devco D-499): the read names its store.
	op.StoreFlag
	// Kind is optional (devco D-550): with none the list covers every
	// kind, so `resource list --store <org>` answers like the rest.
	Kind          string   `json:"kind,omitempty" arg:"0" desc:"the kind (name or knd_ id); every kind when left out"`
	Where         []string `json:"where,omitempty" flag:"where" desc:"filter on a field: = != ~= > >= < <= ? !? or field:a,b (repeatable; all must match)"`
	Sort          []string `json:"sort,omitempty" flag:"sort" desc:"sort by name, last_checked, archived_at or a field: <key>, <key>:asc or <key>:desc (repeatable; default name)"`
	Archived      bool     `json:"archived,omitempty" flag:"archived" desc:"include archived resources"`
	ShowSensitive bool     `json:"show_sensitive,omitempty" flag:"show-sensitive" desc:"print sensitive values (asks first)"`
	// Wide prints every field of the kind as a column (devco D-650: the
	// default with a kind is the narrow view, kindColumns).
	Wide bool `json:"wide,omitempty" flag:"wide" desc:"print every field of the kind as a column (default: project, url and at most two key fields; --json has every value)"`
	// Meta and Place are metalist.Flags' --meta/--place (CLI_REFERENCE 3.2
	// list --meta); the whole struct is not embedded because --sort and
	// --archived already mean the resource forms here.
	Meta  []string `json:"meta_where,omitempty" flag:"meta" desc:"filter by metadata: key=value, key!=value, key~=text, key>n, key?, key!? (repeatable, all must match)"`
	Place string   `json:"place,omitempty" flag:"place" desc:"narrow --meta names to one place: repo, project, org or a scope label"`
	// --include-deleted / --deleted-only: the shared trash flags of every
	// noun list (DELETION 3.2); trashed resources are marked in a note.
	metalist.Trash
	// --created-by / --updated-by: the shared writer filters of every
	// noun list (INTEG-AUDIT-1; engine.List applies them).
	metalist.Audit
	// --limit / --page: the shared paging flags of every list (op.PageFlags, T-4).
	op.PageFlags
}

// ResStaleIn is the input of resource.stale.
type ResStaleIn struct {
	// --store <store> (devco D-499): the read names its store.
	op.StoreFlag
	Days int `json:"days,omitempty" flag:"days" min:"1" desc:"older than this many days (default 60)"`
}

// defaultStaleDays is resource.stale's --days default (the samples' 60;
// CLI_REFERENCE finding F13 names no default).
const defaultStaleDays = 60

// Resource is one resource as shown: values keyed by field NAME.
type Resource struct {
	ID          string            `json:"id"`
	Kind        string            `json:"kind"`
	Name        string            `json:"name"`
	Store       string            `json:"store"`
	Values      map[string]string `json:"values"`
	ArchivedAt  string            `json:"archived_at,omitempty"`
	LastChecked string            `json:"last_checked,omitempty"`
	CheckedBy   string            `json:"checked_by,omitempty"`
	CheckNote   string            `json:"check_note,omitempty"`
	// ReplacedBy is "<kind> <name> (<res_ id>)" of the resource repoint put
	// in this one's place (RESOURCES 3.20); "" when none.
	ReplacedBy string `json:"replaced_by,omitempty"`
	// Conflicts are the fields a merge left for a person (by field name).
	Conflicts []Conflict `json:"conflicts,omitempty"`
	// Quarantine: values that break their field's rule (R10 3.15).
	Quarantine []Quarantined `json:"quarantine,omitempty"`
	// The row envelope's audit fields (INTEG-AUDIT-1, auditrec), last so
	// the older keys keep their order.
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	CreatedBy string `json:"created_by,omitempty"`
	UpdatedBy string `json:"updated_by,omitempty"`
	// Aliases are its other names (resource alias add, devco D-817); a
	// lookup by one finds it.
	Aliases []string `json:"aliases,omitempty"`
	// types are the value types by field name, for the text forms only
	// (shown): JSON keeps Values in the stored form (#22b).
	types map[string]value.Kind
}

// shown is field name's value as the text output prints it: a datetime
// or duration trimmed to its precision (value.ShortText), the stored
// form otherwise (and when the type is not known).
func (r Resource) shown(name string) string {
	return value.ShortText(r.types[name], r.Values[name])
}

// ResOut is the output of resource.show.
type ResOut struct {
	Data Resource `json:"data"`
	// Notes: the last good definition warning of a conflicted kind (RES 3.13).
	Notes []string `json:"notes,omitempty"`
	// Expanded is each text value --expand changed, filled in, by field
	// name (Values keeps the stored text); Refs lists every reference met.
	Expanded map[string]string `json:"expanded,omitempty"`
	Refs     []refpoint.Used   `json:"refs,omitempty"`
	// ReferencedBy are the rows whose text references the resource, newest
	// first (--with-refs, devco D-792); ReferencedTotal counts them all,
	// also those --max-refs left out. Both are absent without --with-refs.
	ReferencedBy    []RefBody `json:"referenced_by,omitempty"`
	ReferencedTotal int       `json:"referenced_total,omitempty"`
	// withRefs marks a --with-refs show, so Text says "none" too.
	withRefs bool
	// feedLast marks a --with-refs list holding rows a feed imported,
	// listed after the rows people wrote (devco D-822).
	feedLast bool
}

// Text implements op.Texter.
// Text is the show text ending with the writers line (INTEG-AUDIT-2),
// then the referencing rows of --with-refs.
func (o ResOut) Text() string {
	d := o.Data
	return o.mainText() + auditrec.Line(d.CreatedAt, d.CreatedBy, d.UpdatedAt, d.UpdatedBy) + expand.Text(o.Expanded, o.Refs) + o.refsText()
}

func (o ResOut) mainText() string {
	r := o.Data
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s  %s:%s/%s\n", r.ID, r.Kind, r.Store, r.Kind, r.Name)
	if len(r.Aliases) > 0 {
		fmt.Fprintf(&b, "  aliases: %s\n", strings.Join(r.Aliases, ", "))
	}
	keys := make([]string, 0, len(r.Values))
	for k := range r.Values {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "  %s = %s\n", k, r.shown(k))
	}
	for _, c := range r.Conflicts {
		fmt.Fprintf(&b, "  %s CONFLICT  ours %s | theirs %s | base %s  (settle: lore resource edit --id %s --set %s=…)\n", c.Field, c.Ours, c.Theirs, c.Base, r.Name, c.Field)
	}
	if q := quarantineLine(r.Quarantine); q != "" {
		fmt.Fprintf(&b, "  %s  (fix: lore resource edit --id %s --set <field>=<value>)\n", q, r.Name)
	}
	if r.LastChecked != "" {
		fmt.Fprintf(&b, "  checked %s%s\n", r.LastChecked, byWho(r.CheckedBy))
		if r.CheckNote != "" {
			fmt.Fprintf(&b, "  note: %s\n", r.CheckNote)
		}
	}
	if r.ArchivedAt != "" {
		fmt.Fprintf(&b, "  archived %s\n", r.ArchivedAt)
	}
	if r.ReplacedBy != "" {
		fmt.Fprintf(&b, "  replaced by  %s\n", r.ReplacedBy)
	}
	for _, n := range o.Notes {
		b.WriteString(n + "\n")
	}
	return b.String()
}

// ResListOut is the output of resource.list and resource.stale.
type ResListOut struct {
	Count int        `json:"count"`
	Data  []Resource `json:"data"`
	// columns are the field names printed by Text (resource.list: the
	// kind's fields; stale: none).
	columns []string
	stale   bool
	// every marks the no-kind list (resListEvery): its columns are the
	// common ones (everyColumns), not one kind's fields.
	every bool
	// narrow marks a one-kind list without --wide (devco D-650): Text
	// prints kindColumns of def, not every field.
	narrow bool
	def    kindDef
	// asked are the fields --where and --sort name: the narrow view keeps
	// them as columns (a sensitive one masked), so a filter shows what it
	// matched on.
	asked []string
	// StaleCount / NeverChecked split a resource stale answer by reason
	// (checkStateOf; the same counts resource report prints), and Days is
	// its window; all three are left out of other lists.
	StaleCount   int `json:"stale_count,omitempty"`
	NeverChecked int `json:"never_checked,omitempty"`
	Days         int `json:"days,omitempty"`
	// Notes are metalist's lines after the rows (unregistered key, …).
	Notes []string `json:"notes,omitempty"`
	// left / leftFrom count the resources a folder-scoped list left out
	// and the stores they are in (devco D-583, FolderScope.note).
	left     int
	leftFrom []store.Source
	// leftBy is the read whose whole-org form the scope note names
	// ("" for resource list).
	leftBy string
}

// addLeft counts n resources left out from the stores from.
func (o *ResListOut) addLeft(n int, from []store.Source) {
	o.left += n
	for _, s := range from {
		if !slices.Contains(o.leftFrom, s) {
			o.leftFrom = append(o.leftFrom, s)
		}
	}
}

// withScopeNote adds the folder-scope line when rows were left out.
func (o ResListOut) withScopeNote(sc FolderScope, ok bool) ResListOut {
	if ok && o.left > 0 {
		by := o.leftBy
		if by == "" {
			by = OpResList
		}
		o.Notes = append(o.Notes, sc.noteFor(o.left, o.leftFrom, by))
	}
	return o
}

// Text implements op.Texter: the CLI_REFERENCE 3.2 tables.
func (o ResListOut) Text() string {
	if len(o.Data) == 0 {
		// a folder-scoped read that left every row out still says where
		// they are (devco D-586)
		return "(no resources)\n" + strings.Join(append(slices.Clip(o.Notes), ""), "\n")
	}
	var b strings.Builder
	if o.stale {
		b.WriteString("KIND\tNAME\tLAST_CHECKED\tAGE\n")
		for _, r := range o.Data {
			age := "never"
			if t, ok := parseWhen(r.LastChecked); ok && r.LastChecked != "" {
				age = strconv.Itoa(int(time.Since(t).Hours()/hoursPerDay)) + "d"
			}
			fmt.Fprintf(&b, "%s\t%s\t%s\t%s\n", r.Kind, r.Name, dayOf(r.LastChecked), age)
		}
		b.WriteString(checkSummary(o.StaleCount, o.NeverChecked, o.Days) + "\n")
		for _, n := range o.Notes {
			b.WriteString(n + "\n") // the folder-scope line (devco D-586)
		}
		return b.String()
	}
	// devco D-572: aligned columns (terminal cells, textwidth) and a count
	// line, like every other list; the rows were raw tab-separated cells.
	// devco D-584: the no-kind list shows the common columns (project,
	// url) instead of none, CHECKED only when a row was checked, and every
	// cell is cut to listCellMax so one long value cannot widen the table.
	cols := o.columns
	if o.every {
		cols = everyColumns(o.Data)
	}
	if o.narrow {
		cols = kindColumns(o.def, o.Data, o.asked)
	}
	checked := slices.ContainsFunc(o.Data, func(r Resource) bool { return r.LastChecked != "" })
	head := []string{"KIND", "NAME"}
	for _, c := range cols {
		head = append(head, strings.ToUpper(c))
	}
	if checked {
		head = append(head, "CHECKED")
	}
	rows := [][]string{head}
	for _, r := range o.Data {
		cells := []string{r.Kind, r.Name}
		for _, c := range cols {
			cells = append(cells, contextfit.Cut(oneLine(r.shown(c)), listCellMax))
		}
		if checked {
			cells = append(cells, dayOf(r.LastChecked))
		}
		rows = append(rows, cells)
	}
	ws := textwidth.Columns(rows)
	for i, row := range rows {
		var line strings.Builder
		for j, c := range row {
			if j > 0 {
				line.WriteString("  ")
			}
			line.WriteString(textwidth.PadRight(c, ws[j]))
		}
		b.WriteString(strings.TrimRight(line.String(), " ") + "\n")
		if i == 0 {
			continue
		}
		if q := quarantineLine(o.Data[i-1].Quarantine); q != "" {
			b.WriteString("  " + o.Data[i-1].Name + " " + q + "\n") // R10: marked, never hidden
		}
	}
	b.WriteString(plural.Count(len(o.Data), "resource") + "\n")
	if o.narrow && len(cols) < len(o.columns) {
		// devco D-650: say the view is narrow and how to see the rest
		fmt.Fprintf(&b, "%s not shown: add --wide for every field, or --json\n", plural.Count(len(o.columns)-len(cols), "more field"))
	}
	for _, n := range o.Notes {
		b.WriteString(n + "\n")
	}
	return b.String()
}

// listCellMax is the widest a resource list cell prints (as sql's
// table cells); the full value is in resource show and --json.
const listCellMax = 60

// everyColumnNames are the fields the no-kind list prints when any of its
// rows sets them (devco D-584): the folder a resource belongs to and where
// it is, the two most kinds share.
var everyColumnNames = []string{resProjectField, "url"}

// kindKeyColumnsMax is how many of a kind's own fields the narrow one-kind
// list adds after project and url (devco D-650).
const kindKeyColumnsMax = 2

// kindColumns are the narrow one-kind list's field columns (devco D-650:
// `resource list --kind server` printed every field, ~15 columns and ~400
// characters a line): the everyColumnNames the kind defines and some row
// sets, the fields --where and --sort name, then at most kindKeyColumnsMax key fields, required ones first,
// then those the most rows set (ties by name). A sensitive field prints
// masked, as in the wide view. --wide and --json carry every field.
func kindColumns(d kindDef, data []Resource, asked []string) []string {
	set := func(c string) int {
		n := 0
		for _, r := range data {
			if strings.TrimSpace(r.Values[c]) != "" {
				n++
			}
		}
		return n
	}
	var out []string
	for _, c := range everyColumnNames {
		if _, ok := d.byName[c]; ok && set(c) > 0 {
			out = append(out, c)
		}
	}
	for _, c := range asked {
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	type cand struct {
		name     string
		required bool
		set      int
	}
	var cands []cand
	for _, n := range d.fieldNames() {
		f := d.byName[n]
		if slices.Contains(out, n) {
			continue
		}
		if c := set(n); c > 0 {
			cands = append(cands, cand{n, flag(f.Row, fRequired), c})
		}
	}
	slices.SortStableFunc(cands, func(a, b cand) int {
		if a.required != b.required {
			if a.required {
				return -1
			}
			return 1
		}
		return b.set - a.set
	})
	for i := 0; i < len(cands) && i < kindKeyColumnsMax; i++ {
		out = append(out, cands[i].name)
	}
	return out
}

// askedFields are the fields of d that --where and --sort terms name
// ("env=prod", "has:tags", "cores:desc"), in order, each once.
func askedFields(d kindDef, terms []string) []string {
	var out []string
	for _, t := range terms {
		t = strings.TrimPrefix(strings.TrimSpace(t), "has:")
		end := strings.IndexFunc(t, func(r rune) bool { return !(r == '_' || r == '.' || unicode.IsLetter(r) || unicode.IsDigit(r)) })
		if end >= 0 {
			t = t[:end]
		}
		if _, ok := d.byName[t]; ok && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// everyColumns are the everyColumnNames some row of data sets.
func everyColumns(data []Resource) []string {
	var out []string
	for _, c := range everyColumnNames {
		if slices.ContainsFunc(data, func(r Resource) bool { return strings.TrimSpace(r.Values[c]) != "" }) {
			out = append(out, c)
		}
	}
	return out
}

// oneLine folds a multi-line value into one table line.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// byWho is " (by <how>)" for a checked_by value, "" when unset (RQ8).
func byWho(by string) string {
	if by == "" {
		return ""
	}
	return " (by " + by + ")"
}

// dayOf is the date part of an RFC 3339 time ("" stays "").
func dayOf(s string) string {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC().Format(dateOnly)
	}
	return s
}

// Every resource op that resolves a kind by name lists E_KIND_CONFLICT and
// E_RESOURCE_STALE beside E_KIND_UNKNOWN: lookupKind answers them under
// layering (RES 3.6, OV35).
func (o ops) resourceOps() []op.Entry {
	return append([]op.Entry{
		op.Define(op.Spec{Name: OpResAdd, Summary: "Add a resource of a kind", Permission: op.PermWrite, Access: op.AccessWrite,
			Errors: append(slices.Clone(writeErrors), errs.ResourceInvalid, errs.ResourceName, errs.KindUnknown, errs.KindConflict, errs.ResourceStale, errs.ResourcePlace, errs.ResourceTaken, errs.ResourceArchived, errs.ResourceAmbiguous), Confirm: op.ConfirmRule{MayAsk: true},
			Examples: []op.Example{{Title: "add a host", CLI: "lore resource add --kind host --name hub_prod --set provider=hetzner", Want: "res_"}}}, o.resAdd),
		op.Define(op.Spec{Name: OpResEdit, Summary: "Edit a resource's values (stamps last_checked)", Permission: op.PermWrite, Access: op.AccessWrite,
			Errors: append(slices.Clone(writeErrors), errs.ResourceInvalid, errs.KindUnknown, errs.KindConflict, errs.ResourceStale, errs.ResourceArchived, errs.ResourceAmbiguous), Confirm: op.ConfirmRule{MayAsk: true},
			Examples: []op.Example{{Title: "bulk edit", CLI: "lore resource edit --kind service --where runs_on=hub_prod --set runs_on=hub_prod_2 --yes", Want: "batch bat_"}}}, o.resEdit),
		op.Define(op.Spec{Name: OpResShow, Summary: "Show one resource", Permission: op.PermRead, Access: op.AccessRead,
			// XQ3: --show-sensitive always confirms; without a terminal it needs --yes.
			Errors: append(slices.Clone(readErrors), errs.NeedsConfirm, errs.ResourceAmbiguous, errs.Unsupported, errs.KindUnknown, errs.KindConflict, errs.ResourceStale), Confirm: op.ConfirmRule{When: "show_sensitive"},
			Examples: []op.Example{{Title: "one resource", CLI: "lore resource show --id prod_db"}, {Title: "fill in its ${var:…} references", CLI: "lore resource show --id prod_db --expand"}, {Title: "everything about a person: the resource and every note that mentions it, newest first", CLI: "lore resource show --kind person --name alice-ng --with-refs"}}}, o.resShow),
		op.Define(op.Spec{Name: OpResList, Summary: "List resources of a kind (every kind when none is given)", Permission: op.PermRead, Access: op.AccessRead,
			Errors: append(slices.Clone(readErrors), errs.KindUnknown, errs.KindConflict, errs.ResourceStale, errs.NeedsConfirm), Confirm: op.ConfirmRule{When: "show_sensitive"}, Examples: []op.Example{{Title: "every database", CLI: "lore resource list --kind database"}}}, o.resList),
		// XQ2: MayAsk, not Always: the bulk form must count its rows before
		// it may ask (a preview above batch.preview_rows); the one-row form
		// still always asks, in resDelete (bulk.Ask).
		op.Define(op.Spec{Name: OpResDelete, Summary: "Delete a resource, or every resource of a kind matching --where (to the trash)", Permission: op.PermWrite, Access: op.AccessWrite,
			Errors: append(slices.Clone(writeErrors), errs.HasDependents, errs.KindUnknown, errs.KindConflict, errs.ResourceStale), Confirm: op.ConfirmRule{MayAsk: true},
			Examples: []op.Example{{Title: "bulk delete without a terminal", CLI: "lore resource delete --kind host --where provider=linode --yes", Want: "batch bat_"}}}, o.resDelete),
		op.Define(op.Spec{Name: OpResArchive, Summary: "Archive a resource (refs stay; new refs are refused)", Permission: op.PermWrite, Access: op.AccessWrite,
			Errors: writeErrors, Examples: []op.Example{{Title: "archive a resource", CLI: "lore resource archive --id res_4c71"}}}, o.resArchive),
		op.Define(op.Spec{Name: OpResCheck, Summary: "Stamp last_checked: a person or agent looked and the facts are right", Permission: op.PermWrite, Access: op.AccessWrite,
			Errors: append(slices.Clone(writeErrors), errs.KindUnknown, errs.KindConflict, errs.ResourceStale), Confirm: op.ConfirmRule{MayAsk: true}, Examples: []op.Example{{Title: "check every database resource", CLI: "lore resource check --kind database"}}}, o.resCheck),
		op.Define(op.Spec{Name: OpResStale, Summary: "Resources whose last_checked is older than --days, or never set", Permission: op.PermRead, Access: op.AccessRead,
			Errors: readErrors, Examples: []op.Example{{Title: "resources not checked for 90 days", CLI: "lore resource stale --days 90"}}}, o.resStale),
	}, append(append(append(append(o.resourceIOOps(), o.graphOps()...), o.maintOps()...), o.historyOps()...), o.aliasOps()...)...) // alias add|remove|list (resources_alias.go); history, report (resources_history.go); import, export, repoint, clone (resources_io.go); graph, impact (resources_graph.go)
}

// fieldEntry is one entry of a resource's `fields` object, the stored
// shape of STORE_SERVER_SPEC 4.4:
//
//	"fields": { "fld_…": { "name": "ip", "v": "203.0.113.10" } }
//
// keyed by the field's permanent fld_ id (a rename keeps the key, so the
// value survives), with the field's name carried beside the value so a row
// file reads on its own. The cache projection (adapters/cache/sqlite
// project.go entryValue) reads exactly this shape; a flat {fld: value}
// object would project as NULL columns, which is why a reader refuses it.
type fieldEntry struct {
	Name string          `json:"name"`
	V    json.RawMessage `json:"v"`
	// VName is the value name beside a closed value's val_ id in V (OQ-AV,
	// FA-RES-OQAV): a label, refreshed from the field row by id on read.
	VName json.RawMessage `json:"v_name,omitempty"`
	// Label is a ref value's readable target label "<kind>/<name>" beside
	// the target's res_ id in V (OQ17, P3-RES-1): written fresh on every
	// write of the row, or for all referrers by resource rename
	// --rewrite-rows; readers take the name from the target by id.
	Label string `json:"v_label,omitempty"`
}

// resValues is a decoded `fields` object: the values by fld_ id (what every
// reader works on) and the stored name of each entry (kept for an id the
// kind no longer lists, so a re-write never loses it).
type resValues struct {
	vals  map[string]json.RawMessage
	names map[string]string
	// conflicts are the entries a strict merge clash left for a person
	// (logic/merge entries_by_id, RESOURCES 3.13/R4): {"name", "strict":
	// true, "conflict": {base, ours, theirs}} with no "v". The field reads
	// as unset; a re-write keeps the entry as is until --set (or --unset)
	// on that field settles it.
	conflicts map[string]json.RawMessage
	// valIDs are the stored val_ id(s) of closed-value entries (OQ-AV), by
	// fld_ id; vals holds their names.
	valIDs map[string]json.RawMessage
	// labels are the stored ref labels (v_label) by fld_ id: kept on a
	// re-write while the target is not visible (a dangling ref keeps its
	// label, RES 3.4).
	labels map[string]string
}

// Conflict is one unsettled field of a resource as shown: the three sides
// of a strict merge clash, each as display text (sensitive ones masked).
type Conflict struct {
	Field  string `json:"field"`
	Base   string `json:"base"`
	Ours   string `json:"ours"`
	Theirs string `json:"theirs"`
}

// conflictBody is the "conflict" member of a conflict entry.
type conflictBody struct {
	Base   json.RawMessage `json:"base"`
	Ours   json.RawMessage `json:"ours"`
	Theirs json.RawMessage `json:"theirs"`
}

// entryConflictKey is the member of a conflict entry (logic/merge).
const entryConflictKey = "conflict"

// decodeValues reads resource r's `fields` object. Any entry that is not
// {name, v} (a flat value, a missing "v") is E_RESOURCE_INVALID naming the
// row: showing it as unset would hide a broken row.
func decodeValues(r located) (resValues, error) {
	out := resValues{vals: map[string]json.RawMessage{}, names: map[string]string{}, conflicts: map[string]json.RawMessage{}}
	raw := fieldsRaw(r)
	if len(raw) == 0 {
		return out, nil
	}
	bad := func(why string, err error) error {
		e := errs.New(errs.ResourceInvalid, "resource "+r.Row.ID.String()+" ("+text(r.Row, rName)+"): fields "+why)
		if err != nil {
			e = errs.Wrap(errs.ResourceInvalid, e.Error(), err)
		}
		return e.WithHint(`each entry must be {"name": <field>, "v": <value>}`)
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return resValues{}, bad("is not a JSON object", err)
	}
	for id, e := range entries {
		var probe map[string]json.RawMessage
		if json.Unmarshal(e, &probe) != nil {
			return resValues{}, bad("entry "+id+" is not a {name, v} object", nil)
		}
		v, hasV := probe[entryValueKey]
		var name string
		if _, isConflict := probe[entryConflictKey]; isConflict && !hasV {
			if err := json.Unmarshal(probe[entryNameKey], &name); err != nil || name == "" {
				return resValues{}, bad("conflict entry "+id+" lacks its name", nil)
			}
			out.conflicts[id], out.names[id] = e, name
			continue
		}
		if err := json.Unmarshal(probe[entryNameKey], &name); err != nil || !hasV || name == "" {
			return resValues{}, bad("entry "+id+" lacks its name or value", nil)
		}
		// OQ-AV: a closed value stores its val_ id in v and its name in
		// v_name; readers work on the name (decodeNamed refreshes it by id).
		if vn, ok := probe[entryVNameKey]; ok && len(vn) > 0 {
			if out.valIDs == nil {
				out.valIDs = map[string]json.RawMessage{}
			}
			out.valIDs[id] = v
			v = vn
		}
		if lb, ok := probe[entryLabelKey]; ok {
			var label string
			if json.Unmarshal(lb, &label) == nil && label != "" {
				if out.labels == nil {
					out.labels = map[string]string{}
				}
				out.labels[id] = label
			}
		}
		out.vals[id], out.names[id] = v, name
	}
	return out, nil
}

// Keys of one fieldEntry (the json tags above).
const (
	entryNameKey  = "name"
	entryValueKey = "v"
	entryVNameKey = "v_name"
	entryLabelKey = "v_label"
)

// valuesPatchLabeled builds the `fields` patch from vals in the spec shape: each
// entry named after d's field with that fld_ id, or, for an id d no longer
// lists, the name the row stored (prev); an id with neither is a bug of the
// caller and refused.
//
// Conflict entries of prev whose field vals does not set are kept as they
// are (a merge clash stays for a person until that field is set).
//
// labels are the ref labels to store by fld_ id (refLabels); an entry
// without one is written without a label.
func valuesPatchLabeled(d kindDef, vals map[string]json.RawMessage, prev resValues, labels map[string]string) (map[string]value.Value, error) {
	entries := make(map[string]json.RawMessage, len(vals)+len(prev.conflicts))
	for id, c := range prev.conflicts {
		if _, set := vals[id]; !set {
			entries[id] = c
		}
	}
	for id, v := range vals {
		name := prev.names[id]
		entry := fieldEntry{V: v}
		if f, ok := d.byID[id]; ok {
			name = text(f.Row, kName)
			// OQ-AV: a closed value is stored as its val_ id + v_name.
			if ids, ok := valueIDsOf(f.Row, v); ok {
				entry.V, entry.VName = ids, v
			}
		}
		if name == "" {
			return nil, errs.New(errs.Internal, "resource: no field name for "+id)
		}
		entry.Name = name
		entry.Label = labels[id]
		e, err := json.Marshal(entry)
		if err != nil {
			return nil, errs.Wrap(errs.Internal, "resource: encode field "+id, err)
		}
		entries[id] = e
	}
	b, err := json.Marshal(entries)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "resource: encode fields", err)
	}
	j, err := value.JSONOf(b)
	if err != nil {
		return nil, err
	}
	return map[string]value.Value{rFields: j}, nil
}

// fromJSONRaw infers a stored value (nil when it is not JSON).
func fromJSONRaw(raw json.RawMessage) value.Value {
	v, err := value.Infer(raw)
	if err != nil {
		return nil
	}
	return v
}

// kindDef is a kind with its fields indexed by name.
type kindDef struct {
	kind   located
	byName map[string]located
	byID   map[string]located
	// note is set only by kindDefRead when this is a conflicted kind's
	// last good definition (RES 3.13); never on a definition used to write.
	note string
}

func (o ops) kindDef(ctx context.Context, key string) (kindDef, error) {
	k, err := o.kindByName(ctx, key)
	if err != nil {
		return kindDef{}, err
	}
	raw, err := o.rawFieldsOf(ctx, k)
	if err != nil {
		return kindDef{}, err
	}
	// RES 3.13: a kind or field row with conflict markers refuses writes
	// (read ops fall back through kindDefRead).
	if marked := markedRows(k, raw); len(marked) > 0 {
		return kindDef{}, conflicted(k, marked)
	}
	fs, err := effectiveFields(raw)
	if err != nil {
		return kindDef{}, err
	}
	d := kindDef{kind: k, byName: map[string]located{}, byID: map[string]located{}}
	for _, f := range fs {
		d.byName[text(f.Row, kName)] = f
		d.byID[f.Row.ID.String()] = f
	}
	return d, nil
}

func (d kindDef) name() string { return text(d.kind.Row, kName) }

func (d kindDef) fieldNames() []string {
	out := make([]string, 0, len(d.byName))
	for n := range d.byName {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// types maps each field name to its value type (text output trimming,
// Resource.shown); a field with an unknown type word is left out.
func (d kindDef) types() map[string]value.Kind {
	out := make(map[string]value.Kind, len(d.byName))
	for n, f := range d.byName {
		if k, err := value.ParseKind(text(f.Row, fType)); err == nil {
			out[n] = k
		}
	}
	return out
}

func invalid(d kindDef, name, msg string) error {
	return errs.New(errs.ResourceInvalid, d.name()+" "+name+": "+msg).WithHint("lore resource kind show --id " + d.name())
}

// applySets parses --set field=value pairs into vals (keyed by fld_ id).
func (o ops) applySets(ctx context.Context, d kindDef, name string, sets []string, vals map[string]json.RawMessage) error {
	for _, s := range sets {
		f, raw, ok := strings.Cut(s, setSep)
		if !ok || f == "" {
			return errs.New(errs.InvalidInput, "--set "+quote(s)+": want field=value")
		}
		if raw == "" {
			return errs.New(errs.InvalidInput, "--set "+f+"=: an empty value is refused").WithHint("use --unset " + f)
		}
		def, ok := d.byName[f]
		if !ok {
			return invalid(d, name, "unknown field "+f+" (fields: "+strings.Join(d.fieldNames(), ", ")+")")
		}
		v, err := o.fieldValue(ctx, d, name, def, raw)
		if err != nil {
			return err
		}
		b, err := v.MarshalJSON()
		if err != nil {
			return errs.Wrap(errs.Internal, "resource: encode "+f, err)
		}
		vals[def.Row.ID.String()] = b
	}
	return nil
}

// fieldValue parses raw by the field's type; a ref takes a resource name
// (or res_ id) of the ref kind and stores its id.
func (o ops) fieldValue(ctx context.Context, d kindDef, name string, def located, raw string) (value.Value, error) {
	fname := text(def.Row, kName)
	raw = normaliseValue(def.Row, raw) // OQ-AV: a label or val_ id names the value
	if vs := texts(def.Row, fValues); len(vs) > 0 && !slices.Contains(vs, raw) {
		return nil, invalid(d, name, fname+" "+quote(raw)+" is not one of "+strings.Join(vs, ", "))
	}
	k, err := value.ParseKind(text(def.Row, fType))
	if err != nil {
		return nil, errs.Wrap(errs.ConfigInvalid, "kind field "+def.Row.ID.String()+" has an unknown type", err)
	}
	if k == value.KindRef {
		target, rerr := o.resourceByName(ctx, raw, text(def.Row, fRefKind))
		if errs.Has(rerr, errs.ResourceAmbiguous) { // RES 3.4: the code stays, the hint names the qualified names
			e := errs.EnvelopeOf(rerr).Error
			return nil, errs.Wrap(errs.ResourceAmbiguous, d.name()+" "+name+": "+fname+": "+e.Message, rerr).WithHint(e.Hint)
		}
		if rerr != nil {
			return nil, invalid(d, name, fname+": "+rerr.Error())
		}
		if text(target.Row, rArchivedAt) != "" {
			// RES 3.4: a new ref to an archived resource is refused, naming
			// its replacement when repoint recorded one.
			e := errs.New(errs.ResourceArchived, d.name()+" "+name+": "+fname+": "+raw+" is archived")
			if rb := text(target.Row, rReplacedBy); rb != "" {
				return nil, e.WithHint("ref its replacement " + o.resourceLabel(ctx, rb))
			}
			// No unarchive verb exists (INTEG-QUESTIONS-5: archive is one
			// way), so the hint names only what a person can do.
			return nil, e.WithHint("ref another resource of that kind")
		}
		return ref(target.Row.ID)
	}
	if k == value.KindSecretRef {
		return secretRefValue(d.name()+" "+name+": field "+fname, raw, text(d.kind.Row, kSecretMgr))
	}
	v, err := parseAs(k, raw)
	if err != nil {
		return nil, invalid(d, name, fname+" "+quote(raw)+" is not a "+string(k)+formNote(k))
	}
	// RES 3.1 pattern / min / max refuse a value outside them.
	if err = checkFieldRules(d, name, def, k, v); err != nil {
		return nil, err
	}
	return v, nil
}

// resourceByName finds a live resource by a bare name, a qualified name
// <place>:<kind>/<name>, the short form <kind>/<name>, or an id,
// optionally of one kind id, through the one shared resolver
// (ops/internal/resname, RES 3.4): several matches (two levels, two kinds)
// are E_RESOURCE_AMBIGUOUS naming the qualified names, never the nearest.
// The shared byNameOrID (nearest store wins) is not used here, because
// other nouns keep that rule.
func (o ops) resourceByName(ctx context.Context, key, kindID string) (located, error) {
	return o.resourceIn(ctx, key, kindID, "")
}

// resourceIn is resourceByName limited to the resources of store only
// ("" for every store of the view): resource show --with-refs --store
// <store>/<folder> reads the whole store for the rows that reference the
// resource but names it in that folder (devco D-792).
func (o ops) resourceIn(ctx context.Context, key, kindID string, only store.Source) (located, error) {
	kindName := func(id string) string { return o.kindName(ctx, id) }
	if l, ok, err := pendingRow(ctx, key, kindID, kindName); ok { // FB-RES-1: a row this import creates
		return l, err
	}
	srcs := o.resStores()
	rows, err := liveRows(ctx, o.env, srcs, schema.TableResources)
	if err != nil {
		return located{}, err
	}
	forms := resname.Forms(key)
	// by id or name first; an alias (Bobby, the CFO) only when no name
	// matched, so a name always wins (resname.Pick, devco D-817)
	inScope := func(l located) bool {
		c := resname.Of(l.Src, l.Row)
		return (only == "" || l.Src == only) && (kindID == "" || c.KindID == kindID)
	}
	byName := func(l located) bool {
		return inScope(l) && resname.Matches(resname.Of(l.Src, l.Row), key, forms, kindName)
	}
	byAlias := func(l located) bool {
		return inScope(l) && resname.ByAlias(resname.Of(l.Src, l.Row), key, forms, kindName)
	}
	match := func(l located) bool { return byName(l) || byAlias(l) }
	var hits []located
	for _, by := range []func(located) bool{byName, byAlias} {
		for _, l := range rows {
			if by(l) {
				hits = append(hits, l)
			}
		}
		if len(hits) > 0 {
			break
		}
	}
	switch {
	case len(hits) == 0:
		if terr := inTrashByKey(ctx, o.env, srcs, schema.TableResources, match); terr != nil {
			return located{}, terr // DELETION 3.2: a trashed row answers E_IN_TRASH, not "no row"
		}
		nf := errs.New(errs.NotFound, "no resources row named "+quote(key))
		if strings.HasPrefix(key, string(ids.PrefixResource)+"_") {
			// A res_ id that matches nothing: no hint here, so the host's
			// not-found pass can say whether it landed on the default branch
			// (`lore sync peek …`, TestNotFoundHintForEveryCoreNoun).
			return located{}, nf
		}
		if near := nearNames(rows, key, inScope, kindName); len(near) > 0 && !strings.HasPrefix(key, string(ids.PrefixResource)+"_") {
			// a typo of a name or an alias (devco D-817): say which
			return located{}, nf.WithHint("did you mean " + strings.Join(near, " or ") + "? name it exactly, as <kind>/<name>, or by its res_ id")
		}
		return located{}, nf.WithHint("name it as <kind>/<name> or by its res_ id; lore resource list --kind <kind> prints them")
	case len(hits) > 1:
		cs := make([]resname.Candidate, len(hits))
		for i, h := range hits {
			cs[i] = resname.Of(h.Src, h.Row)
		}
		return located{}, resname.Ambiguous(key, cs, kindName)
	}
	return hits[0], nil
}

// nearNames are the resources of rows (those keep accepts) whose name or
// alias is a letter or two off key, closest first, as <kind>/<name>
// (with the alias it is near): a not-found lookup names them so a typo
// is one step from the right resource (devco D-817).
func nearNames(rows []located, key string, keep func(located) bool, kindName func(id string) string) []string {
	idx := fuzzyname.New()
	for i, l := range rows {
		if !keep(l) {
			continue
		}
		idx.Add(text(l.Row, rName), i)
		for _, a := range texts(l.Row, rAliases) {
			idx.Add(a, i)
		}
	}
	_, bare, _ := strings.Cut(key, resname.KindSep)
	if bare == "" {
		bare = key
	}
	var out []string
	for _, h := range idx.Near(bare, fuzzyname.Budget(bare)) {
		l := rows[h.Owner]
		s := kindName(text(l.Row, rKind)) + resname.KindSep + text(l.Row, rName)
		if !strings.EqualFold(h.Term, text(l.Row, rName)) {
			s += " (alias " + h.Term + ")"
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// resourceLabel is a resource id's "<kind> <name>" (the id when unseen).
func (o ops) resourceLabel(ctx context.Context, id string) string {
	r, err := o.resourceByName(ctx, id, "")
	if err != nil {
		return id
	}
	return o.kindName(ctx, text(r.Row, rKind)) + " " + text(r.Row, rName)
}

// requireFields refuses a resource missing a required field.
func requireFields(d kindDef, name string, vals map[string]json.RawMessage) error {
	for _, n := range d.fieldNames() {
		f := d.byName[n]
		if _, ok := vals[f.Row.ID.String()]; flag(f.Row, fRequired) && !ok {
			return invalid(d, name, "required field "+n+" is missing")
		}
	}
	return nil
}

// nameRefusal is invalid's twin for a resource name that breaks its
// format: E_RESOURCE_NAME (RES 3.1, error table), not E_RESOURCE_INVALID.
func nameRefusal(d kindDef, name, msg string) error {
	return errs.New(errs.ResourceName, d.name()+" "+name+": "+msg).WithHint("lore resource kind show --id " + d.name())
}

func checkResourceName(d kindDef, name string) error {
	if len(name) > maxResourceName {
		return nameRefusal(d, name, "a name has at most "+strconv.Itoa(maxResourceName)+" characters")
	}
	var err error
	switch text(d.kind.Row, kNameFormat) {
	case NameFormatDNS:
		_, err = value.DNSOf(name)
	case NameFormatIP:
		_, err = value.IPOf(name)
	case NameFormatText:
		_, err = value.TextOf(name)
	default:
		if !snakeName.MatchString(name) {
			err = errs.New(errs.InvalidInput, "not snake_case")
		}
	}
	if err != nil {
		return nameRefusal(d, name, "the name does not fit the kind's name format")
	}
	return nil
}

func (o ops) resAdd(ctx context.Context, in ResAddIn) (RowOut, error) {
	d, err := o.kindDef(ctx, in.Kind)
	if err != nil {
		return RowOut{}, err
	}
	if err = checkResourceName(d, in.Name); err != nil {
		return RowOut{}, err
	}
	target, herr := o.home(ctx, in.To, schema.TableResources)
	if herr != nil {
		return RowOut{}, herr
	}
	if string(target) == storeMe {
		return RowOut{}, errs.New(errs.ResourcePlace, "--to me: resources are team facts, not personal ones").WithHint("--to repo or --to <store>[/<folder>]")
	}
	// RQ2: resources.allowed_in names the places a resource may live.
	if err = checkPlace(ctx, o.env, target); err != nil {
		return RowOut{}, err
	}
	sets, err := valueSets(in.Set, in.SetJSON, in.SetStdin)
	if err != nil {
		return RowOut{}, err
	}
	if sets, err = promptSets(ctx, d, in.Prompt, sets); err != nil {
		return RowOut{}, err
	}
	rows, err := liveRows(ctx, o.env, []store.Source{target}, schema.TableResources)
	if err != nil {
		return RowOut{}, err
	}
	if hit := where(rows, map[string]string{rKind: d.kind.Row.ID.String(), rName: in.Name}); len(hit) > 0 {
		return RowOut{}, errs.New(errs.ResourceTaken, d.name()+" "+in.Name+" already exists in "+string(target)+" ("+hit[0].Row.ID.String()+")").
			WithHint("edit it with lore resource edit --id " + hit[0].Row.ID.String() + " --set …, or pick another name")
	}
	fields, vals, defaults, err := o.resAddFields(ctx, d, in.Name, sets)
	if err != nil {
		return RowOut{}, err
	}
	notes := deprecationNotes(d, vals)
	w, err := o.createRes(ctx, target, d.kind.Row.ID.String(), in.Name, fields)
	if err != nil {
		return RowOut{}, err
	}
	human := fmt.Sprintf("created %s  %s  %s:%s/%s\n", short(w.Row.ID), d.name(), resname.Place(target), d.name(), in.Name)
	if line := o.valuesLine(ctx, d, vals, false); line != "" {
		human += "  " + line + "\n"
	}
	human += defaults + notes
	human += sizeWarning(ctx, o.env, target, w.Row.Fields) // RQ4
	human += o.staleNote(ctx, d, target)                   // RES 3.6 stale_after
	// OV10: --meta notes like meta set
	for _, x := range w.Warnings {
		human += metalist.NoteLine(string(x.Code), x.Message)
	}
	return RowOut{ID: w.Row.ID.String(), Store: string(target), Human: human}, nil
}

// resAddFields builds the row fields a resource add writes for name from
// sets (values, defaults, the required check, kind, name, history), with
// the values and the defaults note. Nothing is written: resource import
// screens these exact fields for secrets before its first write (D-717).
func (o ops) resAddFields(ctx context.Context, d kindDef, name string, sets []string) (map[string]value.Value, map[string]json.RawMessage, string, error) {
	vals := map[string]json.RawMessage{}
	if err := o.applySets(ctx, d, name, sets, vals); err != nil {
		return nil, nil, "", err
	}
	// RES 3.1: a default fills an unset field on add, before the required check.
	defaults, err := o.applyDefaults(ctx, d, name, vals)
	if err != nil {
		return nil, nil, "", err
	}
	if err = requireFields(d, name, vals); err != nil {
		return nil, nil, "", err
	}
	fields, err := o.valuesPatch(ctx, d, vals, resValues{})
	if err != nil {
		return nil, nil, "", err
	}
	if fields[rKind], err = ref(d.kind.Row.ID); err != nil {
		return nil, nil, "", err
	}
	if fields[rName], err = txt(name); err != nil {
		return nil, nil, "", err
	}
	if err = o.withHistory(ctx, d, nil, fields); err != nil { // RES 3.22
		return nil, nil, "", err
	}
	return fields, vals, defaults, nil
}

// valuesLine prints "f = v; …" (sensitive values masked unless shown).
func (o ops) valuesLine(ctx context.Context, d kindDef, vals map[string]json.RawMessage, show bool) string {
	m := o.named(ctx, d, vals, show)
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, 0, len(keys))
	types := d.types()
	for _, k := range keys {
		parts = append(parts, k+" = "+value.ShortText(types[k], m[k]))
	}
	return strings.Join(parts, "; ")
}

// named turns fld_-keyed values into name-keyed display text.
func (o ops) named(ctx context.Context, d kindDef, vals map[string]json.RawMessage, show bool) map[string]string {
	out := map[string]string{}
	for id, raw := range vals {
		f, ok := d.byID[id]
		name := id
		if ok {
			name = text(f.Row, kName)
		}
		v := fromJSONRaw(raw)
		s := display(v)
		switch {
		case ok && flag(f.Row, fSensitive) && !show:
			s = maskedValue
		case ok && text(f.Row, fType) == string(value.KindRef):
			if r, err := o.resourceByName(ctx, s, ""); err == nil {
				s = text(r.Row, rName)
			}
		}
		out[name] = s
	}
	return out
}

func (o ops) resEdit(ctx context.Context, in ResEditIn) (RowOut, error) {
	if in.bulk() || in.Archive {
		if in.Name != "" {
			return RowOut{}, errs.New(errs.InvalidInput, "resource edit: name one resource or use --kind with --where, not both")
		}
		return o.resEditWhere(ctx, in)
	}
	r, err := o.resourceInScope(ctx, in.Name, OpResEdit)
	if err != nil {
		return RowOut{}, err
	}
	d, err := o.kindDef(ctx, text(r.Row, rKind))
	if err != nil {
		return RowOut{}, err
	}
	sets, err := valueSets(in.Set, in.SetJSON, in.SetStdin)
	if err != nil {
		return RowOut{}, err
	}
	if sets, err = promptSets(ctx, d, in.Prompt, sets); err != nil {
		return RowOut{}, err
	}
	if len(sets) == 0 && len(in.Unset) == 0 && in.Empty() {
		return RowOut{}, errs.New(errs.InvalidInput, "resource edit: nothing to change").WithHint("give --set field=value, --unset field or --meta key=value")
	}
	stored, err := d.decode(r)
	if err != nil {
		return RowOut{}, err
	}
	vals := stored.vals
	name := text(r.Row, rName)
	if err = o.applySets(ctx, d, name, sets, vals); err != nil {
		return RowOut{}, err
	}
	for _, f := range in.Unset {
		def, ok := d.byName[f]
		if !ok {
			return RowOut{}, invalid(d, name, "unknown field "+f)
		}
		delete(vals, def.Row.ID.String())
		delete(stored.conflicts, def.Row.ID.String()) // --unset settles a clash too
	}
	if err = requireFields(d, name, vals); err != nil {
		return RowOut{}, err
	}
	patch, err := o.valuesPatch(ctx, d, vals, stored)
	if err != nil {
		return RowOut{}, err
	}
	// RQ8: every edit stamps last_checked, and records that an edit did it.
	patch[rLastChecked] = value.DateTimeFrom(opclock.Now(o.env))
	if patch[rCheckedBy], err = txt(CheckedEdit); err != nil {
		return RowOut{}, err
	}
	if text(r.Row, rCheckNote) != "" {
		patch[rCheckNote] = value.Null{} // the last check's note no longer describes the row (OV32)
	}
	out, err := o.patchRow(ctx, r, patch, "edited "+d.name()+" "+name)
	if err == nil {
		setNow := map[string]json.RawMessage{}
		for _, s := range sets {
			if f, _, ok := strings.Cut(s, setSep); ok {
				if def, known := d.byName[f]; known {
					setNow[def.Row.ID.String()] = nil
				}
			}
		}
		out.Human += deprecationNotes(d, setNow)
		all := maps.Clone(r.Row.Fields)
		maps.Copy(all, patch)
		out.Human += sizeWarning(ctx, o.env, r.Src, all) // RQ4
		out.Human += o.staleNote(ctx, d, r.Src)          // RES 3.6 stale_after
	}
	return out, err
}

// fieldsRaw is a resource row's `fields` JSON bytes.
func fieldsRaw(r located) []byte {
	switch v := r.Row.Fields[rFields].(type) {
	case value.JSON:
		return v.Raw()
	case nil:
		return nil
	default:
		b, err := v.MarshalJSON()
		if err != nil {
			return nil
		}
		return b
	}
}

func (o ops) view(ctx context.Context, r located, show bool) (Resource, error) {
	d, err := o.kindDefRead(ctx, text(r.Row, rKind))
	if err != nil {
		return Resource{}, err
	}
	stored, err := d.decode(r)
	if err != nil {
		return Resource{}, err
	}
	vals := stored.vals
	return Resource{ID: r.Row.ID.String(), Kind: d.name(), Name: text(r.Row, rName), Store: string(r.Src),
		Values: o.named(ctx, d, vals, show), ArchivedAt: text(r.Row, rArchivedAt), LastChecked: text(r.Row, rLastChecked),
		CheckedBy: text(r.Row, rCheckedBy), CheckNote: text(r.Row, rCheckNote), Conflicts: o.conflictsView(d, stored, show), ReplacedBy: o.successor(ctx, r),
		Quarantine: quarantineOf(d, stored),
		CreatedAt:  auditStamp(r.Row.CreatedAt), UpdatedAt: auditStamp(r.Row.UpdatedAt),
		CreatedBy: auditrec.Of(r.Row).CreatedBy, UpdatedBy: auditrec.Of(r.Row).UpdatedBy, Aliases: texts(r.Row, rAliases), types: d.types()}, nil
}

// auditStamp is an envelope time as RFC 3339 UTC ("" when unset).
func auditStamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// successor is "<kind> <name> (<id>)" of r's replaced_by, the bare id when
// that row is not visible here, "" when unset (RESOURCES 3.20).
func (o ops) successor(ctx context.Context, r located) string {
	id := text(r.Row, rReplacedBy)
	if id == "" {
		return ""
	}
	rows, err := liveRows(ctx, o.env, o.resStores(), schema.TableResources)
	if err != nil {
		return id
	}
	for _, s := range rows {
		if s.Row.ID.String() == id {
			return o.kindName(ctx, text(s.Row, rKind)) + " " + text(s.Row, rName) + " (" + id + ")"
		}
	}
	return id
}

func (o ops) resShow(ctx context.Context, in ResShowIn) (ResOut, error) {
	kindID := ""
	if strings.TrimSpace(in.Kind) != "" {
		k, kerr := o.kindByName(ctx, in.Kind)
		if kerr != nil {
			return ResOut{}, kerr
		}
		kindID = k.Row.ID.String()
	}
	only := store.Source("")
	if _, ok := in.widened(); ok { // the read opened the whole store: name the resource in its folder
		only = store.Source(in.Store)
	}
	r, err := o.resourceIn(ctx, in.Name, kindID, only)
	if err != nil {
		return ResOut{}, err
	}
	v, err := o.view(ctx, r, in.ShowSensitive)
	if err != nil {
		return ResOut{}, err
	}
	// view read the kind through kindDefRead; read it again for its note
	// (RES 3.13: a conflicted kind's last good definition warns).
	d, err := o.kindDefRead(ctx, text(r.Row, rKind))
	if err != nil {
		return ResOut{}, err
	}
	out := ResOut{Data: v, Notes: d.noteLines()}
	if in.Expand {
		ex, _ := o.env.(expand.Env)
		b, xerr := expand.Resource(ctx, ex, r.Row)
		if xerr != nil {
			return ResOut{}, xerr
		}
		out.Expanded, out.Refs = b.Expanded, b.Refs
	}
	if in.WithRefs {
		if out, err = o.withRefs(ctx, out, r.Row.ID.String(), in.MaxRefs); err != nil {
			return ResOut{}, err
		}
	}
	return out, nil
}

func (o ops) resList(ctx context.Context, in ResListIn) (ResListOut, error) {
	if strings.TrimSpace(in.Kind) == "" {
		return o.resListEvery(ctx, in)
	}
	out, err := o.resListKind(ctx, in)
	if err != nil {
		return ResListOut{}, err
	}
	sc, scoped := o.folderScope()
	return out.withScopeNote(sc, scoped), nil
}

// resListKind is resource list of one kind, without the folder-scope
// note (resListEvery sums the left-out rows of every kind into one).
func (o ops) resListKind(ctx context.Context, in ResListIn) (ResListOut, error) {
	d, err := o.kindDefRead(ctx, in.Kind)
	if err != nil {
		return ResListOut{}, err
	}
	m, err := resourceMatcher(d, in.Where)
	if err != nil {
		return ResListOut{}, err
	}
	specs, err := resourceSort(d, in.Sort)
	if err != nil {
		return ResListOut{}, err
	}
	// DELETION 3.2: only the resources table reads the trash mode; the
	// kind and ref lookups below stay live.
	rows, err := liveRows(in.Deleted(ctx, schema.TableResources), o.env, o.resStores(), schema.TableResources)
	if err != nil {
		return ResListOut{}, err
	}
	out := ResListOut{Data: []Resource{}, columns: d.fieldNames(), narrow: !in.Wide, def: d, asked: askedFields(d, append(slices.Clone(in.Where), in.Sort...))}
	type hit struct {
		res Resource
		row located
		got resValues
	}
	var hits []hit
	sc, scoped := o.folderScope()
	for _, r := range where(rows, map[string]string{rKind: d.kind.Row.ID.String()}) {
		if text(r.Row, rArchivedAt) != "" && !in.Archived {
			continue
		}
		stored, derr := d.decode(r)
		if derr != nil {
			return ResListOut{}, derr
		}
		// XQ7: the one --where grammar; values compare as stored (a
		// sensitive field still matches, it only prints masked: RES 3.12).
		if !m.Match(o.resourceGetter(ctx, d, stored)) {
			continue
		}
		v, verr := o.view(ctx, r, in.ShowSensitive)
		if verr != nil {
			return ResListOut{}, verr
		}
		if scoped && !sc.keeps(r.Src, v) {
			// devco D-583: a folder's list keeps its own resources
			out.addLeft(1, []store.Source{r.Src})
			continue
		}
		hits = append(hits, hit{res: v, row: r, got: stored})
	}
	if mf := (metalist.Flags{Meta: in.Meta, Place: in.Place, Archived: in.Archived}); !mf.Empty() {
		plain := make([]row.Row, len(hits))
		for i, h := range hits {
			plain[i] = h.row.Row
		}
		sel, serr := metalist.Select(ctx, o.env, mf, plain)
		if serr != nil {
			return ResListOut{}, serr
		}
		kept := make([]hit, 0, len(sel.Order))
		for _, i := range sel.Order {
			kept = append(kept, hits[i])
		}
		hits, out.Notes = kept, sel.Notes
	}
	slices.SortFunc(hits, func(a, b hit) int { return strings.Compare(a.res.Name, b.res.Name) })
	// XQ10: --sort key[:asc|:desc]; ties keep the name order (stable).
	slices.SortStableFunc(hits, func(a, b hit) int {
		return sortspec.Compare(specs, resourceSortValue(d, a.row, a.got), resourceSortValue(d, b.row, b.got))
	})
	shown := make([]row.Row, len(hits))
	for i, h := range hits {
		out.Data = append(out.Data, h.res)
		shown[i] = h.row.Row
	}
	out.Notes = append(out.Notes, in.TrashNotes(shown)...)
	out.Notes = append(out.Notes, d.noteLines()...) // RES 3.13 last good warning
	if !in.ShowSensitive && filtersSensitive(d, m) {
		out.Notes = append(out.Notes, noteSensitiveFilter)
	}
	out.Count = len(out.Data)
	return out, nil
}

// resListEvery is resource list with no kind (devco D-550: `resource
// list --store <org>` refused while `--kind <kind> --store <org>`
// answered): every kind's list, one after another (kind, then name), with
// no field columns since kinds differ in their fields. --where and --sort
// name a kind's fields, so they still need --kind.
func (o ops) resListEvery(ctx context.Context, in ResListIn) (ResListOut, error) {
	if len(in.Where) > 0 || len(in.Sort) > 0 {
		return ResListOut{}, errs.New(errs.InvalidInput, "resource list: --where and --sort filter on a kind's fields, so they need --kind").
			WithHint("lore resource list --kind <kind> --where <field>=<value>; lore resource kinds names the kinds")
	}
	ks, err := o.kindList(ctx, KindsIn{})
	if err != nil {
		return ResListOut{}, err
	}
	out := ResListOut{Data: []Resource{}, every: true}
	seen := map[string]bool{}
	for _, k := range ks.Data {
		if seen[k.ID] {
			continue
		}
		seen[k.ID] = true
		one := in
		one.Kind = k.ID
		got, lerr := o.resListKind(ctx, one)
		if lerr != nil {
			return ResListOut{}, lerr
		}
		out.Data = append(out.Data, got.Data...)
		out.addLeft(got.left, got.leftFrom)
		for _, n := range got.Notes {
			if !slices.Contains(out.Notes, n) {
				out.Notes = append(out.Notes, n)
			}
		}
	}
	slices.SortStableFunc(out.Data, func(a, b Resource) int {
		if c := strings.Compare(a.Kind, b.Kind); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	out.Count = len(out.Data)
	sc, scoped := o.folderScope()
	return out.withScopeNote(sc, scoped), nil
}

// noteSensitiveFilter is RES 3.12's line under a list whose --where
// matched a sensitive field: the filter compared the stored values, the
// table prints them masked.
const noteSensitiveFilter = "note: filtered on a sensitive field; values are masked"

// filtersSensitive reports whether a --where term of m names a sensitive
// field of d.
func filtersSensitive(d kindDef, m filter.Matcher) bool {
	for _, k := range m.Keys() {
		if def, ok := d.byName[k.Name]; ok && !k.Meta && flag(def.Row, fSensitive) {
			return true
		}
	}
	return false
}

// resourceMatcher binds --where to a kind's fields (XQ7): the key part of
// a resource filter is a field name of the kind (CLI_REFERENCE 4.3); a
// metadata key is --meta's job, so meta.<key> is an unknown field here.
// Exported to the bulk ops of this package (resource delete --where).
func resourceMatcher(d kindDef, where []string) (filter.Matcher, error) {
	f, err := filter.Parse(where)
	if err != nil {
		return filter.Matcher{}, err
	}
	return f.Bind(func(k filter.Key) (filter.Field, error) {
		def, ok := d.byName[k.Name]
		if !ok || k.Meta {
			return filter.Field{}, invalid(d, "--where", "unknown field "+k.String()+" (fields: "+strings.Join(d.fieldNames(), ", ")+")")
		}
		kind, perr := value.ParseKind(text(def.Row, fType))
		if perr != nil {
			return filter.Field{}, errs.Wrap(errs.ConfigInvalid, "kind field "+def.Row.ID.String()+" has an unknown type", perr)
		}
		// OQ-AV: a closed value may be named by its name, label or val_ id.
		return filter.Field{Kind: kind, Elem: value.KindText, Values: texts(def.Row, fValues), Aliases: valueAliases(def.Row)}, nil
	})
}

// resourceGetter reads a resource's stored values for the matcher: a list
// gives its items, a ref gives the target id and, when it resolves, the
// target name (a ref filter takes a resource name or res_ id).
func (o ops) resourceGetter(ctx context.Context, d kindDef, stored resValues) filter.Getter {
	return func(k filter.Key) []string {
		def := d.byName[k.Name]
		raw, ok := stored.vals[def.Row.ID.String()]
		if !ok {
			return nil
		}
		v := fromJSONRaw(raw)
		if v == nil || v.Kind() == value.KindNull {
			return nil
		}
		if b, isJSON := value.JSONForm(v); isJSON && canon.KindOf(b) == canon.KindArray {
			return withAliases(def.Row, value.ItemStrings(v))
		}
		s := display(v)
		if len(valueEntries(def.Row)) > 0 {
			return withAliases(def.Row, []string{s})
		}
		if text(def.Row, fType) == string(value.KindRef) {
			if r, err := o.resourceByName(ctx, s, ""); err == nil {
				return []string{s, text(r.Row, rName)}
			}
		}
		return []string{s}
	}
}

// Resource sort keys besides the kind's fields.
const (
	sortName = "name"
)

// resourceSortKeys are the keys resource list --sort accepts.
func resourceSortKeys(d kindDef) []string {
	return append([]string{sortName, rLastChecked, rArchivedAt}, d.fieldNames()...)
}

// resourceSort parses and checks --sort (XQ10).
func resourceSort(d kindDef, raw []string) ([]sortspec.Spec, error) {
	specs, err := sortspec.Parse(raw)
	if err != nil {
		return nil, err
	}
	return specs, sortspec.Check(specs, resourceSortKeys(d))
}

// resourceSortValue types a resource's value for sorting: numbers
// numerically, dates and datetimes by instant, the rest as text.
func resourceSortValue(d kindDef, r located, stored resValues) func(string) sortspec.Value {
	return func(key string) sortspec.Value {
		switch key {
		case sortName:
			return sortspec.Text(text(r.Row, rName))
		case rLastChecked, rArchivedAt:
			t, _ := time.Parse(time.RFC3339Nano, text(r.Row, key))
			return sortspec.Time(t)
		}
		def := d.byName[key]
		raw, ok := stored.vals[def.Row.ID.String()]
		if !ok {
			return sortspec.Missing
		}
		v := fromJSONRaw(raw)
		if v == nil {
			return sortspec.Missing
		}
		s := display(v)
		switch value.Kind(text(def.Row, fType)) {
		case value.KindNumber:
			if n, err := strconv.ParseFloat(s, 64); err == nil {
				return sortspec.Number(n)
			}
		case value.KindDate, value.KindDateTime:
			if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
				return sortspec.Time(t)
			}
			if t, err := time.Parse(dateOnly, s); err == nil {
				return sortspec.Time(t)
			}
		default:
			// text and text-like kinds sort as shown.
		}
		return sortspec.Text(s)
	}
}

func (o ops) resDelete(ctx context.Context, in ResDeleteIn) (ResDeleteOut, error) {
	if in.Reason != "" {
		// DELETION 2.1: --reason becomes deleted_reason on every deleted row.
		ctx = engine.WithDeleteReason(ctx, in.Reason)
	}
	if in.WithDependents {
		if in.Kind != "" || len(in.Where) > 0 || in.Name == "" {
			return ResDeleteOut{}, errs.New(errs.InvalidInput, "resource delete: --with-dependents takes one named resource")
		}
		return o.resDeleteWithDependents(ctx, in)
	}
	bulkForm := in.Kind != "" || len(in.Where) > 0
	switch {
	case bulkForm && in.Name != "":
		return ResDeleteOut{}, errs.New(errs.InvalidInput, "resource delete: name one resource or use --kind with --where, not both")
	case bulkForm:
		return o.resDeleteWhere(ctx, in)
	case in.Name == "":
		return ResDeleteOut{}, errs.New(errs.InvalidInput, "resource delete: name the resource with --id, or use --kind with --where").
			WithHint(`lore resource delete --id <name or res_ id> (or --kind <kind> --where "<field>=<value>" for the bulk form)`)
	case in.DryRun:
		return ResDeleteOut{}, errs.New(errs.InvalidInput, "resource delete: --dry-run belongs to the bulk form --kind --where")
	}
	// The name is looked up first, so a mistyped name is E_NOT_FOUND
	// rather than a question about a resource that does not exist.
	r, err := o.resourceByName(ctx, in.Name, "")
	if err != nil {
		return ResDeleteOut{}, err
	}
	// A single delete always asks (CLI_REFERENCE 2.12), as before.
	if err = bulk.Ask(ctx, "run resource delete?"); err != nil {
		return ResDeleteOut{}, err
	}
	referrers, err := o.referrers(ctx, r.Row.ID)
	if err != nil {
		return ResDeleteOut{}, err
	}
	if _, err := o.env.Delete(ctx, engine.Ref{Store: r.Src, Table: schema.TableResources, ID: r.Row.ID}); err != nil {
		return ResDeleteOut{}, err
	}
	human := trashline.Moved(short(r.Row.ID)+" ("+text(r.Row, rName)+")", r.Row.ID.String())
	if len(referrers) > 0 {
		human += "  still pointing at it: " + strings.Join(referrers, ", ") + "; they show the old id until you repoint them\n"
	}
	return ResDeleteOut{ID: r.Row.ID.String(), Store: string(r.Src), Human: human}, nil
}

// resDeleteWhere is the bulk form: every live resource of --kind matching
// --where (the one grammar, XQ7) is deleted in ONE batch of kind delete
// (XQ1: one bat_ id on every row's audit event), after a preview that asks
// above batch.preview_rows (XQ2). Archived resources match too: a delete
// by filter means every row the filter names.
func (o ops) resDeleteWhere(ctx context.Context, in ResDeleteIn) (ResDeleteOut, error) {
	if in.Kind == "" || len(in.Where) == 0 {
		return ResDeleteOut{}, errs.New(errs.InvalidInput, "resource delete: the bulk form needs both --kind and --where").
			WithHint("lore resource delete --kind <kind> --where <field>=<value>")
	}
	d, err := o.kindDef(ctx, in.Kind)
	if err != nil {
		return ResDeleteOut{}, err
	}
	m, err := resourceMatcher(d, in.Where)
	if err != nil {
		return ResDeleteOut{}, err
	}
	rows, err := liveRows(ctx, o.env, o.resStores(), schema.TableResources)
	if err != nil {
		return ResDeleteOut{}, err
	}
	var hits []located
	for _, r := range where(rows, map[string]string{rKind: d.kind.Row.ID.String()}) {
		stored, derr := d.decode(r)
		if derr != nil {
			return ResDeleteOut{}, derr
		}
		if m.Match(o.resourceGetter(ctx, d, stored)) {
			hits = append(hits, r)
		}
	}
	slices.SortFunc(hits, func(a, b located) int { return strings.Compare(text(a.Row, rName), text(b.Row, rName)) })
	out := ResDeleteOut{DryRun: in.DryRun, Count: len(hits), IDs: make([]string, 0, len(hits))}
	items := make([]bulk.Item, 0, len(hits))
	for _, r := range hits {
		out.IDs = append(out.IDs, r.Row.ID.String())
		items = append(items, bulk.Item{ID: r.Row.ID.String(), Label: text(r.Row, rName)})
	}
	if len(hits) == 0 {
		out.Human = "no " + d.name() + " resources match; nothing deleted\n"
		return out, nil
	}
	if in.DryRun {
		// D-931: every row's real delete, check-only (Run marks a preview
		// so too): a row the write refuses (role, policy, a stale row) is
		// refused here with the write's code, and nothing is written.
		cctx := engine.WithConfirmed(engine.WithCheckOnly(ctx))
		for _, r := range hits {
			if _, derr := o.env.Delete(cctx, engine.Ref{Store: r.Src, Table: schema.TableResources, ID: r.Row.ID}); derr != nil {
				return ResDeleteOut{}, errs.Prefix("resource delete --dry-run: "+text(r.Row, rName)+" would fail (nothing written)", derr)
			}
		}
		var b strings.Builder
		b.WriteString("would delete " + plural.Count(len(hits), d.name()+" resource") + " (dry run, nothing written)\n")
		for _, it := range items {
			b.WriteString("  " + it.String() + "\n")
		}
		out.Human = b.String()
		return out, nil
	}
	if err = bulk.Preview(ctx, o.env, hits[0].Src, "resource delete", items); err != nil {
		return ResDeleteOut{}, err
	}
	// One confirm rule: below batch.preview_rows the bulk form still asks
	// (Preview only lists above it), naming every row it would delete.
	labels := make([]string, len(items))
	for i, it := range items {
		labels[i] = it.String()
	}
	if err = bulk.Ask(ctx, "move "+plural.Count(len(hits), d.name()+" resource")+" to the trash: "+strings.Join(labels, ", ")+"?"); err != nil {
		return ResDeleteOut{}, err
	}
	bctx, bid, err := bulk.Begin(ctx, bulk.KindDelete)
	if err != nil {
		return ResDeleteOut{}, err
	}
	out.Batch = bid.String()
	if md, ok := upgrade.As[wheredel.ManyDeleter](o.env); ok && !engine.PurgeAsked(bctx) {
		// one delete for every resource: one store write per store, not
		// one commit per row (devco:D-1000)
		refs := make([]engine.Ref, 0, len(hits))
		for _, r := range hits {
			refs = append(refs, engine.Ref{Store: r.Src, Table: schema.TableResources, ID: r.Row.ID})
		}
		if derr := md.DeleteMany(bctx, refs); derr != nil {
			return ResDeleteOut{}, errs.Prefix("resource delete: the "+plural.Count(len(hits), "resource")+" could not go to the trash (batch "+out.Batch+"; `lore trash restore --id "+out.Batch+"` brings back any that did)", derr)
		}
		hits = nil
	}
	for i, r := range hits {
		if _, derr := o.env.Delete(bctx, engine.Ref{Store: r.Src, Table: schema.TableResources, ID: r.Row.ID}); derr != nil {
			return ResDeleteOut{}, errors.Join(derr, errs.New(errs.InvalidInput, "resource delete: stopped after "+strconv.Itoa(i)+
				" of "+strconv.Itoa(len(hits))+" resources; the ones deleted are in batch "+out.Batch))
		}
	}
	out.Human = trashline.MovedBatch(plural.Count(len(out.IDs), d.name()+" resource"), out.Batch)
	return out, nil
}

// referrers names the live resources holding a ref to id.
func (o ops) referrers(ctx context.Context, id ids.AnyID) ([]string, error) {
	rows, err := liveRows(ctx, o.env, engine.ReadStoresOf(o.env), schema.TableResources)
	if err != nil {
		return nil, err
	}
	needle := quote(id.String())
	var out []string
	for _, r := range rows {
		if r.Row.ID != id && strings.Contains(string(fieldsRaw(r)), needle) {
			out = append(out, text(r.Row, rName))
		}
	}
	return out, nil
}

func (o ops) resArchive(ctx context.Context, in ResNameIn) (RowOut, error) {
	r, err := o.resourceInScope(ctx, in.Name, OpResArchive)
	if err != nil {
		return RowOut{}, err
	}
	return o.patchRow(ctx, r, map[string]value.Value{rArchivedAt: value.DateTimeFrom(opclock.Now(o.env))}, "archived "+text(r.Row, rName))
}

func (o ops) resCheck(ctx context.Context, in ResCheckIn) (RowOut, error) {
	if in.bulk() {
		if in.Name != "" {
			return RowOut{}, errs.New(errs.InvalidInput, "resource check: name one resource or use --kind with --where, not both")
		}
		return o.resCheckWhere(ctx, in)
	}
	r, err := o.resourceInScope(ctx, in.Name, OpResCheck)
	if err != nil {
		return RowOut{}, err
	}
	patch, err := o.checkPatch(r, in.Note)
	if err != nil {
		return RowOut{}, err
	}
	return o.patchRow(ctx, r, patch, "checked "+text(r.Row, rName)+" now")
}

func (o ops) resStale(ctx context.Context, in ResStaleIn) (ResListOut, error) {
	days := in.Days
	if days <= 0 {
		days = defaultStaleDays
	}
	cut := opclock.Now(o.env).Add(-time.Duration(days) * hoursPerDay * time.Hour)
	rows, err := liveRows(ctx, o.env, o.resStores(), schema.TableResources)
	if err != nil {
		return ResListOut{}, err
	}
	out := ResListOut{Data: []Resource{}, stale: true, Days: days, leftBy: OpResStale}
	// a folder's stale list keeps that folder's resources, as its list
	// does (devco D-586)
	var left int
	var leftFrom []store.Source
	rows, left, leftFrom = o.inFolderScope(ctx, rows)
	out.addLeft(left, leftFrom)
	for _, r := range rows {
		if text(r.Row, rArchivedAt) != "" {
			continue
		}
		switch checkStateOf(r.Row, cut) {
		case checkFresh:
			continue
		case checkStale:
			out.StaleCount++
		case checkNever:
			out.NeverChecked++
		}
		v, verr := o.view(ctx, r, false)
		if verr != nil {
			return ResListOut{}, verr
		}
		out.Data = append(out.Data, v)
	}
	out.Count = len(out.Data)
	sc, scoped := o.folderScope()
	return out.withScopeNote(sc, scoped), nil
}

// conflictsView shows a row's conflict entries by field name; a sensitive
// field's sides are masked unless shown, like its value.
func (o ops) conflictsView(d kindDef, stored resValues, show bool) []Conflict {
	if len(stored.conflicts) == 0 {
		return nil
	}
	out := make([]Conflict, 0, len(stored.conflicts))
	for id, raw := range stored.conflicts {
		var e struct {
			Conflict conflictBody `json:"conflict"`
		}
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		name := stored.names[id]
		f, known := d.byID[id]
		if known {
			name = text(f.Row, kName)
		}
		side := func(b json.RawMessage) string {
			if len(b) == 0 {
				return "(unset)"
			}
			if known && flag(f.Row, fSensitive) && !show {
				return maskedValue
			}
			return display(fromJSONRaw(b))
		}
		out = append(out, Conflict{Field: name, Base: side(e.Conflict.Base), Ours: side(e.Conflict.Ours), Theirs: side(e.Conflict.Theirs)})
	}
	slices.SortFunc(out, func(a, b Conflict) int { return strings.Compare(a.Field, b.Field) })
	return out
}
