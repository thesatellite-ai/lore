package engine

import (
	"context"
	"math"

	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/logic/scan"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// secret_allows field names (schema.Builtin).
const (
	allowRowID  = "row_id"
	allowField  = "field"
	allowRule   = "rule_id"
	allowHash   = "match_hash"
	allowReason = "reason"
)

// storeSettings is the engine's default Settings: the policies,
// secret_rules and secret_allows rows of EVERY attached store, each counted
// at its store's level (Attached.Level), resolved by logic/policy
// (stricter wins for policies; a rule off at any level is off, a personal
// off only for own captures; D2/D9, BATCH 8). Every store the repo sees
// takes part, so a store's stricter policy can never be skipped.
//
// It reads the backends on every call: settings rows are few, and a cache
// would be hidden state that could disagree with what is stored.
type storeSettings struct{ e *Engine }

// levelOf is the settings level of an attached store.
func levelOf(a Attached) policy.Level {
	switch {
	case a.Level != "":
		return a.Level
	case a.Name == store.SourceRepo:
		return policy.LevelRepo
	}
	return policy.LevelStoreRoot
}

// settingsRows reads the live rows of table in every attached store with
// their levels, in precedence order.
func (s storeSettings) settingsRows(ctx context.Context, table row.Table) ([]policy.Leveled[row.Row], error) {
	if _, skip := ctx.Value(settingsSkipKey{}).(map[store.Source]bool); skip {
		return s.readSettingsRows(ctx, table) // a narrowed read is never the staged memo (WithoutSettingsOf)
	}
	e := s.e
	e.openMu.Lock()
	staging := len(e.open) > 0
	memo, ok := e.settingsMemo[table]
	e.openMu.Unlock()
	if staging && ok {
		return memo, nil
	}
	out, err := s.readSettingsRows(ctx, table)
	if err != nil || !staging {
		return out, err
	}
	e.openMu.Lock()
	if len(e.open) > 0 { // staged rows are not visible to reads, so the stores read the same until it lands
		if e.settingsMemo == nil {
			e.settingsMemo = map[row.Table][]policy.Leveled[row.Row]{}
		}
		e.settingsMemo[table] = out
	}
	e.openMu.Unlock()
	return out, nil
}

// readSettingsRows is settingsRows read from the stores, under the
// caller's ctx: a store read is where the command's first fetch and its
// read-or-write decision happen (wire storePush), so a settings read under
// a fresh context.Background() lost the command's marks (a read never
// pushes; the pick-up of a hand edit commits before any fetch) and spent
// the command's one fetch before the pick-up had committed.
func (s storeSettings) readSettingsRows(ctx context.Context, table row.Table) ([]policy.Leveled[row.Row], error) {
	var out []policy.Leveled[row.Row]
	skip, _ := ctx.Value(settingsSkipKey{}).(map[store.Source]bool)
	for _, name := range s.e.order {
		if skip[name] {
			continue // WithoutSettingsOf
		}
		a := s.e.stores[name]
		rows, err := s.e.List(ctx, name, table)
		if err != nil {
			return nil, errs.Prefix("read the "+string(table)+" rows of store "+string(name), err)
		}
		for _, r := range rows {
			out = append(out, policy.Leveled[row.Row]{Level: levelOf(a), Source: r.ID, Value: r})
		}
	}
	return out, nil
}

// Policy implements Settings.
func (s storeSettings) Policy(ctx context.Context, _ store.Source) (policy.Set, policy.Rules, error) {
	pols, err := s.settingsRows(ctx, schema.TablePolicies)
	if err != nil {
		return policy.Set{}, policy.Rules{}, err
	}
	entries := make([]policy.Entry, 0, len(pols))
	for _, p := range pols {
		en, perr := policy.EntryFromRow(p.Level, p.Value)
		if perr != nil {
			return policy.Set{}, policy.Rules{}, perr
		}
		entries = append(entries, en)
	}
	entries = append(entries, s.e.machinePolicy...) // FQ11: may only tighten
	set, err := policy.Resolve(entries)
	if err != nil {
		return policy.Set{}, policy.Rules{}, err
	}
	s.e.noteUnknownPolicy(set.Unknown())
	rs, err := s.settingsRows(ctx, schema.TableSecretRules)
	if err != nil {
		return policy.Set{}, policy.Rules{}, err
	}
	rules := make([]policy.RuleEntry, 0, len(rs))
	for _, r := range rs {
		re, err := policy.RuleEntryFromRow(r.Level, r.Value)
		if err != nil {
			return policy.Set{}, policy.Rules{}, err
		}
		rules = append(rules, re)
	}
	return set, policy.ResolveRules(rules), nil
}

// Policy is the effective policy set a write to target sees: the same
// Settings source the write path reads (WithSettings, else every attached
// store's policies rows at their levels). A malformed row fails closed
// (E_CONFIG_INVALID naming it).
func (e *Engine) Policy(ctx context.Context, target store.Source) (policy.Set, error) {
	set, _, err := e.settings.Policy(ctx, target)
	return set, err
}

// Allows implements Settings: every secret_allows row of every store. A
// malformed row fails closed (E_CONFIG_INVALID naming it).
func (s storeSettings) Allows(ctx context.Context, _ store.Source) ([]scan.Allow, error) {
	rs, err := s.settingsRows(ctx, schema.TableSecretAllows)
	if err != nil {
		return nil, err
	}
	out := make([]scan.Allow, 0, len(rs))
	for _, l := range rs {
		a, err := allowOf(l.Value)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

// allowOf reads one secret_allows row.
func allowOf(r row.Row) (scan.Allow, error) {
	bad := func(why string) error {
		return errs.New(errs.ConfigInvalid, "secret_allows row "+r.ID.String()+" "+why)
	}
	target, err := ids.ParseAny(textOf(r, allowRowID))
	if err != nil {
		return scan.Allow{}, bad("has no valid row_id")
	}
	n, ok := r.Fields[allowHash].(value.Number)
	if !ok {
		return scan.Allow{}, bad("has no match_hash")
	}
	h, err := n.Int64()
	if err != nil || h < 0 || h > math.MaxUint32 {
		return scan.Allow{}, bad("has a match_hash out of range")
	}
	return scan.Allow{RowID: target, Field: textOf(r, allowField), RuleID: textOf(r, allowRule), MatchHash: uint32(h)}, nil
}

// textOf is a text field of r ("" when absent).
func textOf(r row.Row, f string) string {
	if t, ok := r.Fields[f].(value.Text); ok {
		return t.String()
	}
	return ""
}

// Level is the settings level an attached store's rows count at: its
// Attached.Level when the opener set one, else the repo / store_root
// defaults levelOf applies. An unknown name gets levelOf's zero-Attached
// answer; callers check Stores() first.
func (e *Engine) Level(name store.Source) policy.Level { return levelOf(e.stores[name]) }

// noteUnknownPolicy says once per key and process that a policy row a
// newer lore wrote is ignored here, with the upgrade line (devco:V-16):
// the row neither fails the command nor goes unmentioned.
func (e *Engine) noteUnknownPolicy(unknown []policy.Entry) {
	if e.notice == nil || len(unknown) == 0 {
		return
	}
	e.unknownMu.Lock()
	defer e.unknownMu.Unlock()
	if e.unknownSaid == nil {
		e.unknownSaid = map[policy.Key]bool{}
	}
	for _, u := range unknown {
		if e.unknownSaid[u.Key] {
			continue
		}
		e.unknownSaid[u.Key] = true
		e.notice(UnknownPolicyNote(u))
	}
}

// UnknownPolicyNote is the line for a policy row this build does not know
// (devco:V-16): it names the key and the row, says it is ignored and how
// to get the build that knows it.
func UnknownPolicyNote(u policy.Entry) string {
	return "note: policy " + string(u.Key) + " (row " + u.Source.String() + ") was set by a newer lore and is ignored here; run `lore upgrade` to use it"
}

// settingsSkipKey is the ctx key of the stores a settings read leaves out
// (WithoutSettingsOf).
type settingsSkipKey struct{}

// WithoutSettingsOf returns ctx whose settings reads (Policy, Allows and
// the secret rules) leave out the stores in skip. Why (devco:D-1173, bug
// hunt H-434): a git hook's check reads the commit's secret policy and
// the leak index from one open that also attaches the org folders only the
// leak index reads; their policies were never this repo's, and the check
// must answer as it did when the secret rules had an open of their own.
func WithoutSettingsOf(ctx context.Context, skip map[store.Source]bool) context.Context {
	if len(skip) == 0 {
		return ctx
	}
	return context.WithValue(ctx, settingsSkipKey{}, skip)
}
