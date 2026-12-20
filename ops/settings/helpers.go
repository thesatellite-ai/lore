package settings

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/model/canon"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/ops/internal/lookup"
	"github.com/thesatellite-ai/lore/ops/internal/upgrade"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// Store names with a fixed settings level (STORE TARGETS).
const (
	storeMe     = "me"
	orgFolder   = "org"
	folderSep   = "/"
	scopeStore  = "store"
	scopeRepo   = "repo"
	listSep     = ","
	shortIDTail = 4
)

// writeErrors are the codes any settings write can return (engine write
// path plus the settings checks).
var writeErrors = []errs.Code{
	errs.InvalidInput, errs.InvalidID, errs.NotFound, errs.AmbiguousID, errs.SecretDetected,
	errs.NeedsConfirm, errs.Cancelled, errs.PolicyDenied, errs.ConfigInvalid, errs.Stale,
	errs.StoreReadOnly, errs.StoreLocked, errs.StoreUnreachable, errs.OldLore, errs.Internal,
	errs.NameTaken, errs.MetaTaken, errs.ResourceInUse,
}

// readErrors are the codes a settings read can return.
var readErrors = []errs.Code{errs.InvalidInput, errs.InvalidID, errs.NotFound, errs.AmbiguousID, errs.StoreUnreachable, errs.OldLore, errs.Internal}

// located is one live row and the attached store that holds it.
type located struct {
	Src store.Source
	Row row.Row
}

// Leveler is an optional Env upgrade: the settings level the engine gave
// an attached store (Attached.Level, set by wire from the store's folder).
// ok=false for a store it does not know. An org-attached store's name does
// not tell its level (`--to team` attaches the linked folder under a plain
// name), so the engine's answer wins whenever the Env has one.
type Leveler interface {
	StoreLevel(src store.Source) (policy.Level, bool)
}

// storeLevel is src's settings level: the Env's own answer (Leveler),
// else the name rule (levelByName).
func storeLevel(env Env, src store.Source) policy.Level {
	if l, ok := env.(Leveler); ok {
		if lv, known := l.StoreLevel(src); known && lv != "" {
			return lv
		}
	}
	return levelByName(src)
}

// levelByName is the settings level a store's rows count at, read from its
// name the way wire attaches it (engine.levelOf for stores without an
// explicit level): repo, me, <store>/org, <store>/<folder>, <store>. Only
// the fallback when the Env cannot say (storeLevel).
func levelByName(src store.Source) policy.Level {
	s := string(src)
	switch {
	case src == store.SourceRepo:
		return policy.LevelRepo
	case s == storeMe:
		return policy.LevelPersonal
	case strings.HasSuffix(s, folderSep+orgFolder):
		return policy.LevelOrg
	case strings.Contains(s, folderSep):
		return policy.LevelFolder
	}
	return policy.LevelStoreRoot
}

// scopeOf is the `scope` word a settings row written to src carries (spec
// 4.3: `store` for a store root, else the place's folder; `repo` for the
// repo store).
func scopeOf(src store.Source) string {
	s := string(src)
	switch {
	case src == "" || src == store.SourceRepo:
		return scopeRepo
	case strings.Contains(s, folderSep):
		_, f, _ := strings.Cut(s, folderSep)
		return f
	}
	return scopeStore
}

// targetOf is the store a write lands in: --to, else the repo store.
func targetOf(to string) store.Source {
	if to == "" {
		return store.SourceRepo
	}
	return store.Source(to)
}

// sources is every attached store, or only the one --to names.
func sources(env Env, to string) []store.Source {
	if to != "" {
		return []store.Source{store.Source(to)}
	}
	return engine.ReadStoresOf(env)
}

// liveRows reads the live rows of table in srcs, in precedence order.
func liveRows(ctx context.Context, env Env, srcs []store.Source, table row.Table) ([]located, error) {
	var out []located
	for _, src := range srcs {
		rows, err := env.List(ctx, src, table)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if !r.Deleted {
				out = append(out, located{Src: src, Row: r})
			}
		}
	}
	return out, nil
}

// where keeps the rows whose fields match every name=value pair.
func where(rows []located, match map[string]string) []located {
	var out []located
	for _, l := range rows {
		ok := true
		for f, v := range match {
			if text(l.Row, f) != v {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, l)
		}
	}
	return out
}

// byNameOrID finds one live row whose id is key or whose nameField is key
// (plus the extra match), the nearest store first. More than one at the
// SAME nearest store is E_AMBIGUOUS_ID; several stores is fine (the nearest
// wins, as a name resolves to the nearest definition).
func byNameOrID(ctx context.Context, env Env, srcs []store.Source, table row.Table, nameField, key string, extra map[string]string) (located, error) {
	rows, err := liveRows(ctx, env, srcs, table)
	if err != nil {
		return located{}, err
	}
	var hits []located
	for _, l := range where(rows, extra) {
		if l.Row.ID.String() == key || text(l.Row, nameField) == key {
			hits = append(hits, l)
		}
	}
	switch {
	case len(hits) == 0:
		if terr := inTrashByKey(ctx, env, srcs, table, func(l located) bool {
			return len(where([]located{l}, extra)) == 1 && (l.Row.ID.String() == key || text(l.Row, nameField) == key)
		}); terr != nil {
			return located{}, terr // DELETION 3.2: a trashed row answers E_IN_TRASH, not "no row"
		}
		return located{}, errs.New(errs.NotFound, "no "+string(table)+" row named "+quote(key))
	case len(hits) > 1 && hits[1].Src == hits[0].Src:
		return located{}, errs.New(errs.AmbiguousID, "several "+string(table)+" rows are named "+quote(key)+" in "+string(hits[0].Src)).
			WithHint("name it by its id")
	}
	return hits[0], nil
}

// inTrashByKey is E_IN_TRASH for the first row of table in srcs that is
// in the trash and matches (DELETION 3.2: show, edit and delete of a
// trashed settings row say where it is), else nil. Only the lookup's own
// table is read with the trash mode.
func inTrashByKey(ctx context.Context, env Env, srcs []store.Source, table row.Table, match func(located) bool) error {
	dctx := engine.WithDeleted(ctx, engine.DeletedOnly, table)
	for _, src := range srcs {
		rows, err := env.List(dctx, src, table)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if match(located{Src: src, Row: r}) {
				return lookup.InTrash(ctx, env, engine.Ref{Store: src, Table: table, ID: r.ID})
			}
		}
	}
	return nil
}

// create writes a new settings row, refusing first when a LIVE row with the
// same natural key (match) exists in target (a clearer message than the
// engine's). A natural id held by a tombstone (the row was deleted before)
// is re-created under a fresh random id by engine.Create itself.
func create(ctx context.Context, env Env, target store.Source, table row.Table, match map[string]string, fields map[string]value.Value) (engine.Written, error) {
	if len(match) > 0 {
		rows, err := liveRows(ctx, env, []store.Source{target}, table)
		if err != nil {
			return engine.Written{}, err
		}
		if hit := where(rows, match); len(hit) > 0 {
			return engine.Written{}, errs.New(takenCode(table), string(table)+": "+describeMatch(match)+" already exists in "+string(target)+" ("+hit[0].Row.ID.String()+")").
				WithHint("edit the existing row instead")
		}
	}
	return env.Create(ctx, target, table, fields)
}

// takenCode is the refusal of a create onto a live natural key: metadata
// keys and values answer E_META_TAKEN, every other settings row
// E_NAME_TAKEN.
func takenCode(table row.Table) errs.Code {
	if table == schema.TableMetaKeys || table == schema.TableMetaValues {
		return errs.MetaTaken
	}
	return errs.NameTaken
}

func describeMatch(m map[string]string) string {
	parts := make([]string, 0, len(m))
	for k, v := range m {
		parts = append(parts, k+" "+quote(v))
	}
	return strings.Join(parts, ", ")
}

// text is a field's text form ("" when absent or null).
func text(r row.Row, f string) string {
	v, ok := r.Fields[f]
	if !ok || v == nil || v.Kind() == value.KindNull {
		return ""
	}
	return v.String()
}

// flag is a bool field (false when absent).
func flag(r row.Row, f string) bool {
	b, ok := r.Fields[f].(value.Bool)
	return ok && b.Bool()
}

// texts is a list-of-text field's items, the same for a field built in
// memory (a List) and one decoded from its row file (value.ItemStrings).
func texts(r row.Row, f string) []string {
	return value.ItemStrings(r.Fields[f])
}

// jsonText is a value's JSON form ("" for none).
func jsonText(v value.Value) string {
	if v == nil {
		return ""
	}
	b, err := v.MarshalJSON()
	if err != nil {
		return ""
	}
	return string(b)
}

// txt builds a text value.
func txt(s string) (value.Value, error) { return value.TextOf(s) }

// textList builds a list of text.
func textList(xs []string) (value.Value, error) {
	items := make([]value.Value, 0, len(xs))
	for _, x := range xs {
		t, err := value.TextOf(x)
		if err != nil {
			return nil, err
		}
		items = append(items, t)
	}
	return value.ListOf(value.KindText, items...)
}

// splitList splits a comma list, trimming and dropping empty items.
func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, listSep) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// parseAs parses CLI text as a value of kind k: number, bool, json and list
// read the text as JSON; every other kind reads it as a string.
func parseAs(k value.Kind, raw string) (value.Value, error) {
	switch k {
	case value.KindNumber, value.KindBool, value.KindJSON:
		return value.Parse(k, []byte(raw))
	case value.KindDuration:
		// #22b: one grammar with --remind-before (30d, 2w beside Go's
		// 1h30m); stored in Go's form.
		return value.DurationInputOf(raw)
	case value.KindList:
		if canon.KindOf([]byte(raw)) == canon.KindArray {
			return value.Parse(k, []byte(raw))
		}
		return textList(splitList(raw))
	default:
		// Every other kind (text, date, ip, url, ref, …) reads the CLI text
		// as a JSON string.
		return value.Parse(k, canon.String(raw))
	}
}

// inferText reads CLI text as plain JSON when it is JSON (365, true,
// ["a"]), else as text (ask).
func inferText(raw string) (value.Value, error) {
	if v, err := value.Infer([]byte(raw)); err == nil {
		return v, nil
	}
	return value.TextOf(raw)
}

// asJSON wraps a value as a json field.
func asJSON(v value.Value) (value.Value, error) {
	b, err := v.MarshalJSON()
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "settings: encode a value", err)
	}
	return value.JSONOf(b)
}

// fromJSON reads a json field back as its inferred value, from either
// form of the field (value.JSONForm: a JSON value in memory, an inferred
// number, list or text from the row file).
func fromJSON(v value.Value) value.Value {
	if b, ok := value.JSONForm(v); ok {
		if in, err := value.Infer(b); err == nil {
			return in
		}
	}
	return v
}

// display prints a value for a person: text as is, a list (a List in
// memory, a JSON array from a row file) as its items joined by ", ",
// anything else as JSON.
func display(v value.Value) string {
	if v == nil {
		return ""
	}
	if t, ok := v.(value.Text); ok {
		return t.String()
	}
	if b, ok := value.JSONForm(v); ok && canon.KindOf(b) == canon.KindArray {
		return strings.Join(value.ItemStrings(v), listJoin)
	}
	return jsonText(v)
}

// formNote is " (want <form>)" naming kind k's accepted input with an
// example (value.Form), "" when the kind has no fixed form; a refusal of a
// typed value ends with it (#22b, INTEG-QUESTIONS-10).
func formNote(k value.Kind) string {
	if f := value.Form(k); f != "" {
		return " (want " + f + ")"
	}
	return ""
}

// listJoin separates a list's items in human output.
const listJoin = ", "

// short is v0.1.17's short id form for human lines: the prefix and the
// last four characters (pol_…7e5f).
func short(id ids.AnyID) string {
	s := id.String()
	p, rest, ok := strings.Cut(s, "_")
	if !ok || len(rest) <= shortIDTail {
		return s
	}
	return p + "_…" + rest[len(rest)-shortIDTail:]
}

// quote is a value in double quotes for messages.
func quote(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return s
	}
	return string(b)
}

// ref builds a reference value.
func ref(id ids.AnyID) (value.Value, error) { return value.RefOf(id) }

// place names a store for a human line ("this repo" for the repo store).
func place(src store.Source) string {
	if src == store.SourceRepo || src == "" {
		return "this repo"
	}
	return string(src)
}

// place is src as a person reads it in a result or refusal line: "this
// repo" for the repo store, else the <store>/<folder> label search and the
// lists use (placeLabel). devco D-689 (owner use pass 4 weak 6): in a
// linked repo the org store is attached under the bare org name, and
// `policy set --to <org>/<folder>` said "(<org>, pol_…)"; the line now names
// the folder the row went to.
func (o ops) place(src store.Source) string {
	if src == store.SourceRepo || src == "" {
		return place(src)
	}
	return o.placeLabel(src)
}

// repoHomer is the optional Env upgrade (wire.App) naming the store a
// write with no --to that means "this repo" goes to: the repo store, or in
// a linked repo the store folder its link names (devco D-736: a linked
// repo's .lore/data holds no rows). An error is a linked folder not open
// here (E_STORE_UNREACHABLE), so the write is refused, never put in the
// repo.
type repoHomer interface {
	RepoHomeStore(ctx context.Context) (src store.Source, linked bool, err error)
}

// settingsHomer is the optional Env upgrade (wire.App.SettingsHomeStore)
// naming the store a settings write of table with no --to goes to: where
// the one default-target resolution routes it (in a linked repo the store
// folder its link names, whatever its .lore/data still holds), else the
// repo's home (repoHomer). An error is a linked folder not open here.
type settingsHomer interface {
	SettingsHomeStore(ctx context.Context, table row.Table) (store.Source, error)
}

// committedRenderer is the optional Env upgrade (wire.App) telling a repo
// whose rendered files are committed (a .lore folder) from a linked repo
// that gets the private render only.
type committedRenderer interface {
	HasCommittedRender(ctx context.Context) bool
}

// policyHome is the store a policy write of key with --to to goes to:
// home, except that a key that shapes the committed render
// (policy.ShapesCommittedRender) goes to the repo itself in a repo with a
// committed render. Why (devco:D-1175, bug hunt H-436): render reads such
// a key from the repo's own rows only, so the default write lands where
// every clone reads it; the linked store folder is attached on some
// machines only.
func (o ops) policyHome(ctx context.Context, to string, key policy.Key) (store.Source, error) {
	if to == "" && policy.ShapesCommittedRender(key) {
		if c, ok := upgrade.As[committedRenderer](o.env); ok && c.HasCommittedRender(ctx) {
			return store.SourceRepo, nil
		}
	}
	return o.home(ctx, to, schema.TablePolicies)
}

// home is the store a settings write of table goes to: --to as given,
// else settingsHomer, else the repo's home (repoHomer; the repo store
// without either). Every settings writer whose default is "this repo"
// goes through it (secrets rule and allow, policy, vars, meta, kinds,
// resources), so none writes a row into a linked repo (devco D-736), and
// a linked repo that ran `lore init` files them in its folder like every
// note (devco:D-1090, owner decision 17).
func (o ops) home(ctx context.Context, to string, table row.Table) (store.Source, error) {
	if to != "" {
		return store.Source(to), nil
	}
	if h, ok := upgrade.As[settingsHomer](o.env); ok {
		return h.SettingsHomeStore(ctx, table)
	}
	h, ok := upgrade.As[repoHomer](o.env)
	if !ok {
		return store.SourceRepo, nil
	}
	src, _, err := h.RepoHomeStore(ctx)
	return src, err
}

// projecter is the optional Env upgrade (wire.App) answering this repo's
// project: in a linked repo with no project row of its own, the linked
// folder's project (devco D-736).
type projecter interface {
	Project(ctx context.Context) (ids.ID[ids.Project], error)
}

// homeProject is the project a file allow entry names as its row_id (a
// placeholder older releases read as a row entry that allows nothing):
// this repo's project (projecter), else the first live project row of
// home. None is E_NOT_A_STORE with the init hint, as before.
func (o ops) homeProject(ctx context.Context, home store.Source) (ids.AnyID, error) {
	if p, ok := upgrade.As[projecter](o.env); ok {
		pid, err := p.Project(ctx)
		if err == nil {
			return pid.Any(), nil
		}
		if errs.CodeOf(err) == errs.StoreUnreachable {
			return ids.AnyID{}, err
		}
	}
	projects, err := liveRows(ctx, o.env, []store.Source{home}, schema.TableProjects)
	if err != nil {
		return ids.AnyID{}, err
	}
	if len(projects) == 0 {
		return ids.AnyID{}, errs.New(errs.NotAStore, "secrets allow --file: this repo has no lore project").WithHint("run lore init here first")
	}
	return projects[0].Row.ID, nil
}
