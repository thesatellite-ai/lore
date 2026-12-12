package settings

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/lorehome"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/estimate"
	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/ops/profilestore"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// Policy operations (CLI_REFERENCE 3.11): each rule set at a level is one
// `policies` row (pol_: key, value as JSON, scope). Lower levels may only
// tighten; logic/policy decides what "stricter" means per key.
const (
	OpPolicyShow  = "policy.show"
	OpPolicySet   = "policy.set"
	OpPolicyUnset = "policy.unset"
	// policyREST keeps the REST collection /v1/policy (spec 9.3 example).
	policyREST = "policy"
)

// policies field names (schema.Builtin).
const (
	pKey   = "key"
	pValue = "value"
	pScope = "scope"
)

// sourceDefault is the "source" word of a key no level sets.
const sourceDefault = "default"

// PolicyShowIn is the input of policy.show.
type PolicyShowIn struct {
	// --store <store> (devco D-506): the read names its store.
	op.StoreFlag
	Key string `json:"id,omitempty" arg:"0" desc:"a key or a key prefix (default every key)"`
}

// PolicySetIn is the input of policy.set.
type PolicySetIn struct {
	Key   string `json:"key" arg:"0" desc:"the policy key (lore policy show lists them)"`
	Value string `json:"value" arg:"1" desc:"the value (a list key takes a comma list)"`
	To    string `json:"to,omitempty" flag:"to" desc:"the place (repo, <store>, <store>/<folder>, <store>/org; default: the store folder this repo is linked to, else repo)"`
}

// PolicyUnsetIn is the input of policy.unset.
type PolicyUnsetIn struct {
	Key string `json:"key" arg:"0" desc:"the policy key"`
	To  string `json:"to,omitempty" flag:"to" desc:"the place whose row is removed (default: the store folder this repo is linked to, else repo)"`
	// Reason is the deleted_reason of the removed row: required while
	// delete.require_reason is true (E_REASON_REQUIRED), as for every
	// other delete; without it that policy row could never be unset.
	Reason string `json:"reason,omitempty" flag:"reason" desc:"why the row is removed (needed while delete.require_reason is true)"`
}

// PolicyRule is one key's effective value.
type PolicyRule struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// Source is "default", or the level and the pol_ row.
	Source string `json:"source"`
	Level  string `json:"level,omitempty"`
	Row    string `json:"row,omitempty"`
	Store  string `json:"store,omitempty"`
	Doc    string `json:"doc"`
}

// PolicyOut is the output of policy.show.
type PolicyOut struct {
	Count int          `json:"count"`
	Data  []PolicyRule `json:"data"`
}

// Text implements op.Texter (CLI_REFERENCE 3.11 sample).
func (o PolicyOut) Text() string {
	if len(o.Data) == 0 {
		return "(no matching policy keys)\n"
	}
	var b strings.Builder
	for _, r := range o.Data {
		fmt.Fprintf(&b, "%s\t%s\t%s\n", r.Key, orNone(r.Value), r.Source)
	}
	return b.String()
}

func orNone(s string) string {
	if s == "" {
		return "(unset)"
	}
	return s
}

func (o ops) policyOps() []op.Entry {
	return []op.Entry{
		op.Define(op.Spec{Name: OpPolicyShow, Summary: "Show the effective value of every policy rule and where it comes from", Permission: op.PermRead,
			Access: op.AccessRead, Errors: append(slices.Clone(readErrors), errs.ConfigInvalid), RESTNoun: policyREST,
			Examples: []op.Example{
				{Title: "every key, its value and where it comes from", CLI: "lore policy show", Want: "trash.retention_days"},
				{Title: "the trash keys only (a key prefix)", CLI: "lore policy show --id trash", Want: "trash.retention_days"},
			}}, o.policyShow),
		op.Define(op.Spec{Name: OpPolicySet, Summary: "Set a policy rule at a level (may only tighten a higher level)", Permission: op.PermWrite,
			Access: op.AccessWrite, Errors: writeErrors, Confirm: op.ConfirmRule{Always: true}, RESTNoun: policyREST,
			Examples: []op.Example{{Title: "keep the trash a year", CLI: "lore policy set --key trash.retention_days --value 365 --yes", Want: "pol_"}}}, o.policySet).Asks(o.policySetQuestion),
		op.Define(op.Spec{Name: OpPolicyUnset, Summary: "Remove a policy rule's row at a level (the next level up applies again)", Permission: op.PermWrite,
			Access: op.AccessWrite, Errors: append(slices.Clone(writeErrors), errs.ReasonRequired), Confirm: op.ConfirmRule{Always: true}, RESTNoun: policyREST,
			Examples: []op.Example{{Title: "back to the level above (or the default)", CLI: "lore policy unset --key trash.retention_days --yes", Want: ""}}}, o.policyUnset).Asks(o.policyUnsetQuestion),
	}
}

// policyEntries reads every live policies row with its level.
func (o ops) policyEntries(ctx context.Context) ([]policy.Entry, map[ids.AnyID]store.Source, error) {
	rows, err := liveRows(ctx, o.env, engine.ReadStoresOf(o.env), schema.TablePolicies)
	if err != nil {
		return nil, nil, err
	}
	where := map[ids.AnyID]store.Source{}
	out := make([]policy.Entry, 0, len(rows))
	for _, l := range rows {
		e, eerr := policy.EntryFromRow(storeLevel(o.env, l.Src), l.Row)
		if eerr != nil {
			return nil, nil, eerr
		}
		out = append(out, e)
		where[l.Row.ID] = l.Src
	}
	return out, where, nil
}

func (o ops) policyShow(ctx context.Context, in PolicyShowIn) (PolicyOut, error) {
	entries, where, err := o.policyEntries(ctx)
	if err != nil {
		return PolicyOut{}, err
	}
	// FQ11 / FA-AGENT-6: this machine's stricter local values take part,
	// so show names the limit a write here really meets.
	if src, ok := o.env.(MachinePolicySource); ok {
		mp, merr := src.MachinePolicy(ctx)
		if merr != nil {
			return PolicyOut{}, merr
		}
		entries = append(entries, mp...)
	}
	// devco:D-701: a read that covers several folders (a setup read from
	// a plain folder) has no single folder level; each folder resolves on
	// its own, and a key a folder sets prints once per such folder.
	base, byFolder, folders := splitByFolder(entries, where, o.readFolders())
	set, err := policy.Resolve(base)
	if err != nil {
		return PolicyOut{}, err
	}
	perFolder := make([]policy.Set, len(folders))
	for i, f := range folders {
		if perFolder[i], err = policy.Resolve(append(slices.Clone(base), byFolder[f]...)); err != nil {
			return PolicyOut{}, err
		}
	}
	out := PolicyOut{Data: []PolicyRule{}}
	for _, d := range policy.Keys() {
		if in.Key != "" && !strings.HasPrefix(string(d.Key), in.Key) {
			continue
		}
		eff, _ := set.Get(d.Key)
		var own []PolicyRule
		for i := range folders {
			fe, _ := perFolder[i].Get(d.Key)
			if fe.Source != eff.Source || display(fe.Value) != display(eff.Value) {
				own = append(own, o.policyRule(d, fe, where))
			}
		}
		r := o.policyRule(d, eff, where)
		if len(own) > 0 && len(own) < len(folders) {
			r.Source += otherFoldersNote
		}
		if len(folders) == 0 || len(own) < len(folders) {
			out.Data = append(out.Data, r)
		}
		out.Data = append(out.Data, own...)
	}
	out.Count = len(out.Data)
	return out, nil
}

// otherFoldersNote follows the source of a key's value in policy show when
// some read folders set their own value: the value holds in the others.
const otherFoldersNote = ", in every other folder"

// policyRule is the policy show line of key d's effective value eff.
func (o ops) policyRule(d policy.KeyDef, eff policy.Effective, where map[ids.AnyID]store.Source) PolicyRule {
	r := PolicyRule{Key: string(d.Key), Value: display(eff.Value), Source: sourceDefault, Doc: d.Doc}
	switch {
	case eff.Level == policy.LevelMachine:
		r.Level, r.Source = string(eff.Level), "machine ("+lorehome.Shown()+"/config.yaml policies)"
	case !eff.IsDefault:
		r.Level, r.Row, r.Store = string(eff.Level), eff.Source.String(), string(where[eff.Source])
		r.Source = fmt.Sprintf("%s %s (%s)", eff.Level, o.place(where[eff.Source]), short(eff.Source))
	}
	return r
}

// readFolders are the read stores whose rows count at the folder level.
func (o ops) readFolders() []store.Source {
	var out []store.Source
	for _, src := range engine.ReadStoresOf(o.env) {
		if storeLevel(o.env, src) == policy.LevelFolder {
			out = append(out, src)
		}
	}
	return out
}

// splitByFolder separates the folder-level entries by their folder when
// the read covers two folders or more: base holds every other entry (the
// machine's included), byFolder each folder's own rows, folders the read
// folders in order. With one folder or none, base is entries unchanged
// and folders is nil (that folder is the single folder level).
func splitByFolder(entries []policy.Entry, where map[ids.AnyID]store.Source, read []store.Source) ([]policy.Entry, map[store.Source][]policy.Entry, []store.Source) {
	if len(read) < 2 {
		return entries, nil, nil
	}
	base := make([]policy.Entry, 0, len(entries))
	byFolder := map[store.Source][]policy.Entry{}
	for _, e := range entries {
		if src, ok := where[e.Source]; ok && e.Level == policy.LevelFolder && slices.Contains(read, src) {
			byFolder[src] = append(byFolder[src], e)
			continue
		}
		base = append(base, e)
	}
	return base, byFolder, read
}

// policyValue parses CLI text for key d.
func policyValue(d policy.KeyDef, raw string) (value.Value, error) {
	if d.Shape == policy.ShapeSet || d.Shape == policy.ShapeAllow {
		return textList(splitList(raw))
	}
	if d.Shape == policy.ShapeFlag {
		// CONTEXT_BUDGET 6.2.7 / CQ10 write `policy set context.dir_files
		// on|off`: on and off are the flag's spoken spellings of true and
		// false (P3-CTX-3); any other text still fails the shape check.
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case flagOn:
			return value.BoolOf(true), nil
		case flagOff:
			return value.BoolOf(false), nil
		}
	}
	return inferText(raw)
}

// policyTakes says, per key shape, what value a key accepts: the hint of
// a refused policy set, so a person or an agent learns the key's value
// type from the refusal instead of guessing (G-META-13). It follows the
// shape rules of logic/policy (Shape* docs, check in resolve).
func policyTakes(d policy.KeyDef) string {
	switch d.Shape {
	case policy.ShapeRank:
		return "one of: " + strings.Join(d.Choices, ", ")
	case policy.ShapeAllow:
		return "a comma-separated list from: " + strings.Join(d.Choices, ", ")
	case policy.ShapeFlag:
		return "true or false (" + flagOn + " or " + flagOff + ")"
	case policy.ShapeLimit:
		if d.Ceiling > 0 {
			return "a whole number from 0 to " + strconv.FormatInt(d.Ceiling, 10)
		}
		return "a whole number, 0 or more"
	case policy.ShapeWeight:
		c := strconv.FormatInt(d.Ceiling, 10)
		return "a number with at most two decimals, from -" + c + " to " + c
	case policy.ShapeSet:
		return "a comma-separated list"
	case policy.ShapeText:
		return "text"
	}
	return "a value of shape " + string(d.Shape)
}

// flagOn / flagOff are the on|off spellings a flag key accepts.
const (
	flagOn  = "on"
	flagOff = "off"
)

// MachinePolicySource is an optional Env upgrade: this machine's local
// policy values (wire.App reads ~/.lore/config.yaml `policies:`, FQ11).
type MachinePolicySource interface {
	MachinePolicy(ctx context.Context) ([]policy.Entry, error)
}

// rankOf is a level's distance (0 = nearest; -1 for LevelMachine, which
// holds no rows and so never blocks a policy set).
func rankOf(l policy.Level) int { return slices.Index(policy.Levels(), l) }

// policyAdminDoes is what only an admin does, in the refusal of a member's
// policy write to company ground (devco D-637, D-681: every folder of the
// company store, not only its org folder).
const policyAdminDoes = "change a policy of a company folder (it applies to every repo that reads the folder)"

// requirePolicyAdmin is the role check of a policy write of key to target:
// company ground takes it from an admin of the org only
// (profilestore.RequireAdminAt), every key: the owner's role rule (devco
// D-694) took branch share/isolate back from members, so no key is
// exempt. line is the command the admin runs.
func (o ops) requirePolicyAdmin(ctx context.Context, target store.Source, _ policy.Key, line string) error {
	return profilestore.RequireAdminAt(ctx, o.env, target, policyAdminDoes, line)
}

// adminTo is the --to of the line a refused member hands an admin: the
// full place (profilestore.PlaceTo, devco D-697), so the admin's run from
// any folder changes exactly the folder the member meant; the person's
// own spelling for the repo of a code repo, which is never company ground.
func (o ops) adminTo(ctx context.Context, target store.Source, to string) string {
	full := profilestore.PlaceTo(ctx, o.env, target)
	if full == "" || store.Source(full) == store.SourceRepo {
		return to
	}
	return full
}

func (o ops) policySet(ctx context.Context, in PolicySetIn) (RowOut, error) {
	d, ok := policy.Lookup(policy.Key(in.Key))
	if !ok {
		return RowOut{}, errs.New(errs.InvalidInput, "unknown policy key "+quote(in.Key)).WithHint("lore policy show lists the keys")
	}
	target, herr := o.home(ctx, in.To, schema.TablePolicies)
	if herr != nil {
		return RowOut{}, herr
	}
	if string(target) == storeMe {
		return RowOut{}, errs.New(errs.InvalidInput, "--to me: a personal store holds no team rules").WithHint("--to repo, --to <store> or --to <store>/<folder>")
	}
	if err := o.requirePolicyAdmin(ctx, target, d.Key, policyCommand("set", in.Key, in.Value, o.adminTo(ctx, target, in.To))); err != nil {
		return RowOut{}, err
	}
	if d.Key == policy.KeyContextTargets {
		// Q-R2-3: only known tool profiles (built-ins + the user's own).
		if err := checkContextTargets(ctx, o.env, in.Value); err != nil {
			return RowOut{}, err
		}
	}
	v, err := policyValue(d, in.Value)
	if err != nil {
		return RowOut{}, err
	}
	if d.Shape == policy.ShapeSet {
		if err = o.checkSetItems(d, splitList(in.Value)); err != nil { // policy_items.go
			return RowOut{}, err
		}
	}
	if d.Key == policy.KeyTasksEstimateUnit && display(v) == string(estimate.Days) {
		// OWNERQ-21: no day unit. "days" stays a choice only so a policy
		// row written by an earlier build still reads (its estimates read,
		// new ones are refused); nothing sets it any more.
		return RowOut{}, errs.New(errs.InvalidInput, "policy set tasks.estimate_unit: days is not a unit any more (estimates are points or hours; OWNERQ-21)").
			WithHint("lore policy set --key tasks.estimate_unit --value hours (hours also take 90m), or --value points")
	}
	level := storeLevel(o.env, target)
	if _, err = policy.Resolve([]policy.Entry{{Level: level, Key: d.Key, Value: v}}); err != nil {
		return RowOut{}, errs.Wrap(errs.InvalidInput, "policy set "+in.Key+": "+quote(in.Value)+" is not a valid value", err).
			WithHint(in.Key + " takes " + policyTakes(d))
	}
	entries, where, err := o.policyEntries(ctx)
	if err != nil {
		return RowOut{}, err
	}
	higher := []policy.Entry{{Level: level, Key: d.Key, Value: v}}
	for _, e := range entries {
		if e.Key == d.Key && rankOf(e.Level) > rankOf(level) {
			higher = append(higher, e)
		}
	}
	set, err := policy.Resolve(higher)
	if err != nil {
		return RowOut{}, err
	}
	if eff, _ := set.Get(d.Key); !eff.Source.IsZero() {
		return RowOut{}, errs.New(errs.PolicyDenied, fmt.Sprintf("%s: %s sets %s, so %s may only set a value at least as strict",
			in.Key, o.place(where[eff.Source]), display(eff.Value), o.place(target))).
			WithHint(policyDeniedHint(in.Key, display(eff.Value), where[eff.Source]))
	}
	note, err := o.unitNote(ctx, d.Key, entries, v)
	if err != nil {
		return RowOut{}, err
	}
	// CONTEXT_BUDGET 6.1 / D8 (FA-CTX-8): a budget above 80% of the tool's
	// documented limit is allowed (this write already asked) and warned.
	bn, err := o.budgetNote(ctx, d.Key, v)
	if err != nil {
		return RowOut{}, err
	}
	note += bn
	jv, err := asJSON(v)
	if err != nil {
		return RowOut{}, err
	}
	rows, err := liveRows(ctx, o.env, []store.Source{target}, schema.TablePolicies)
	if err != nil {
		return RowOut{}, err
	}
	var w engine.Written
	if hit := where2(rows, in.Key); hit != nil {
		w, err = o.env.Update(ctx, engine.Ref{Store: target, Table: schema.TablePolicies, ID: hit.Row.ID}, map[string]value.Value{pValue: jv})
	} else {
		fields := map[string]value.Value{pValue: jv}
		if err = optTexts(fields, map[string]string{pKey: in.Key, pScope: scopeOf(target)}); err != nil {
			return RowOut{}, err
		}
		w, err = create(ctx, o.env, target, schema.TablePolicies, map[string]string{pKey: in.Key}, fields)
	}
	if err != nil {
		return RowOut{}, err
	}
	return RowOut{ID: w.Row.ID.String(), Store: string(target),
		Human: fmt.Sprintf("✓ %s = %s (%s, %s)\n", in.Key, display(v), o.place(target), short(w.Row.ID)) + note}, nil
}

// budgetNote is the warning line for a context.budget.<profile> value
// above toolprofile.LimitWarnPct of that profile's documented limit; ""
// for any other key, an unknown profile or a profile with no limit.
func (o ops) budgetNote(ctx context.Context, key policy.Key, v value.Value) (string, error) {
	name, ok := strings.CutPrefix(string(key), contextBudgetPrefix)
	if !ok {
		return "", nil
	}
	n, err := strconv.Atoi(v.String())
	if err != nil {
		return "", nil // not a byte count (the key's shape already checked it)
	}
	reg, err := toolRegistry(ctx, o.env)
	if err != nil {
		return "", err
	}
	p, found := reg.Lookup(name)
	if !found {
		return "", nil
	}
	if w := p.LimitNote(n); w != "" {
		return w + "\n", nil
	}
	return "", nil
}

// contextBudgetPrefix starts every per-profile budget key (6.1).
const contextBudgetPrefix = "context.budget."

// unitNote is the line `policy set tasks.estimate_unit` prints when the
// unit changes and tasks carry estimates (TSQ4, OV59): the change asks
// first (policy set always confirms) and never converts values, so it
// says how many estimates now read in the new unit. "" for any other key,
// an unchanged unit or no estimates.
func (o ops) unitNote(ctx context.Context, key policy.Key, entries []policy.Entry, next value.Value) (string, error) {
	if key != policy.KeyTasksEstimateUnit {
		return "", nil
	}
	set, err := policy.Resolve(entries)
	if err != nil {
		return "", err
	}
	cur, _ := set.Get(key)
	from, to := display(cur.Value), display(next)
	if from == to {
		return "", nil
	}
	tasks, err := liveRows(ctx, o.env, engine.ReadStoresOf(o.env), schema.TableTasks)
	if err != nil {
		return "", err
	}
	n := 0
	for _, t := range tasks {
		if e, ok := t.Row.Fields[schema.FieldTaskEstimate]; ok && e != nil && e.String() != "" {
			n++
		}
	}
	if n == 0 {
		return "", nil
	}
	return fmt.Sprintf("  %d task estimate(s) were not converted: they now read as %s, not %s\n", n, to, from), nil
}

// where2 is the live row of key among rows (nil when none).
func where2(rows []located, key string) *located {
	if hit := where(rows, map[string]string{pKey: key}); len(hit) > 0 {
		return &hit[0]
	}
	return nil
}

func (o ops) policyUnset(ctx context.Context, in PolicyUnsetIn) (RowOut, error) {
	// The same refusal as policy set: a typo is not "not set here".
	if _, ok := policy.Lookup(policy.Key(in.Key)); !ok {
		return RowOut{}, errs.New(errs.InvalidInput, "unknown policy key "+quote(in.Key)).WithHint("lore policy show lists the keys")
	}
	target, herr := o.home(ctx, in.To, schema.TablePolicies)
	if herr != nil {
		return RowOut{}, herr
	}
	if err := o.requirePolicyAdmin(ctx, target, policy.Key(in.Key), policyCommand("unset", in.Key, "", o.adminTo(ctx, target, in.To))); err != nil {
		return RowOut{}, err
	}
	rows, err := liveRows(ctx, o.env, []store.Source{target}, schema.TablePolicies)
	if err != nil {
		return RowOut{}, err
	}
	hit := where2(rows, in.Key)
	if hit == nil {
		return RowOut{}, errs.New(errs.NotFound, in.Key+" is not set in "+o.place(target)).WithHint("lore policy show --id " + in.Key + " shows where it is set")
	}
	ctx = engine.WithDeleteReason(ctx, in.Reason) // E_REASON_REQUIRED under delete.require_reason
	if _, err := o.env.Delete(ctx, engine.Ref{Store: target, Table: schema.TablePolicies, ID: hit.Row.ID}); err != nil {
		return RowOut{}, err
	}
	return RowOut{ID: hit.Row.ID.String(), Store: string(target),
		Human: fmt.Sprintf("✓ %s unset in %s (%s); the next level up or the default applies\n", in.Key, o.place(target), short(hit.Row.ID))}, nil
}

// policyDeniedHint is the way out of a looser value under a stricter
// level: keep a value at least as strict here, or change the rule where it
// is set (which needs write access to that place). "nothing written" alone
// left the person with no next step.
func policyDeniedHint(key, strict string, at store.Source) string {
	to := string(at)
	if at == "" {
		to = string(store.SourceRepo)
	}
	return "nothing written; keep " + key + " at least as strict as " + strict +
		" here, or change it where it is set: lore policy set --key " + key + " --value <value> --to " + to + " --yes"
}
