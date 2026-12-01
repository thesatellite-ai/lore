package wire

import (
	"context"
	"fmt"
	opsmigrate "github.com/thesatellite-ai/lore/ops/migrate"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/identity"
	"github.com/thesatellite-ai/lore/adapters/lorehome"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/orgconf"
	"github.com/thesatellite-ai/lore/logic/storepush"
	"github.com/thesatellite-ai/lore/logic/textnorm"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/op"
	opsagent "github.com/thesatellite-ai/lore/ops/agent"
	opsaudit "github.com/thesatellite-ai/lore/ops/audit"
	opsinfra "github.com/thesatellite-ai/lore/ops/infra"
	"github.com/thesatellite-ai/lore/ops/profilestore"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// The roster verbs (ops/infra roster.go) and the audit reads (ops/audit)
// as wire runs them.
//
// Flow:
//
//	App.Run ──▶ hostRunOp(name)? ──▶ runDirect: decode + invoke, no repo
//	                                   engine open (the op picks its own
//	                                   App / sink)
//	actor.register|deactivate ──▶ Options.Roster set? ──▶ the host's roster
//	                              (the old binary: org situation, v0.1.17
//	                               org stores, store-only App, autopush)
//	                           └▶ else the repo's own roster on this App
//	                              (no org, coordinator answer Q4)
//
// Why direct: the roster may live in an org store opened store-only
// outside any repo (FA-AGENT-9, BUG-T3), where the repo engine cannot
// open; the audit reads must not open anything that records (ops/audit
// package comment); actor.delete always refuses (BATCH2 #8).

var _ opsinfra.Roster = (*App)(nil)

// repoRosterWhere names the repo's own roster in messages (v0.1.17
// roster_cmd.go wording).
const repoRosterWhere = "this repo"

// rosterHandleMark prefixes a handle.
const rosterHandleMark = "@"

// hostRunOp reports whether wire runs the operation name directly.
func hostRunOp(name string) bool {
	return opsaudit.IsAuditOp(name) || opsinfra.IsRosterOp(name) || opsagent.IsDirectOp(name) || profilestore.IsDirect(name)
}

// runDirect decodes and invokes e with no engine around it. A list's
// --created-by / --updated-by are bound here as Engine.Run binds them
// (engine.BindListAuthors), because the roster lists read through an
// engine of their own that never sees the input.
func runDirect(ctx context.Context, e op.Entry, d op.Decoder) (op.Result, error) {
	in, err := e.Decode(d)
	if err != nil {
		return op.Result{}, err
	}
	reg, err := builtinRegistry()
	if err != nil {
		return op.Result{}, err
	}
	if ctx, err = engine.BindListAuthors(ctx, reg, in); err != nil {
		return op.Result{}, err
	}
	// A roster op's --meta flags (team add, actor edit, member add/edit)
	// ride on its own roster write, as Engine.Run binds them for a repo
	// op; flags no write took are refused, never dropped (owner org-setup
	// item 3).
	ctx, metaUsed, err := engine.BindInputMeta(ctx, in)
	if err != nil {
		return op.Result{}, err
	}
	// B2-4 / R-1: a store commit made by a direct operation (actor
	// register, …) is titled after it too, as engine.Run does.
	res, err := e.Invoke(store.WithCommitOp(ctx, e.Spec().Name), in)
	if err != nil {
		return res, err
	}
	if err := metaUsed(); err != nil {
		return op.Result{}, err
	}
	return res, nil
}

// ActorRegister implements opsinfra.Roster.
func (a *App) ActorRegister(ctx context.Context, in opsinfra.ActorRegisterIn) (opsinfra.ActorRegisterOut, error) {
	if a.opts.Roster != nil {
		return a.opts.Roster.ActorRegister(ctx, in)
	}
	r, err := a.repoRoster(ctx)
	if err != nil {
		return opsinfra.ActorRegisterOut{}, err
	}
	x, done, err := a.rosterApp(ctx, r)
	if err != nil {
		return opsinfra.ActorRegisterOut{}, err
	}
	defer done()
	who, err := x.rosterCaller(ctx, r)
	if err != nil {
		return opsinfra.ActorRegisterOut{}, err
	}
	sp := RosterActor{Kind: schema.ActorKindHuman, StableKey: who.StableKey, Name: who.DisplayName, Handle: defaultRosterHandle(who.Handle, who.StableKey)}
	if in.Kind == opsinfra.RegisterKindAgent || opsinfra.IsBotKind(in.Kind) {
		owner, oerr := x.rosterOwner(ctx, r, in.Owner, who.StableKey)
		if oerr != nil {
			return opsinfra.ActorRegisterOut{}, oerr
		}
		sp = RosterActor{Kind: schema.ActorKindAgent, StableKey: agentStableKeyPrefix + in.Label, Name: in.Label, Label: in.Label, OwnerID: owner.ID}
		if opsinfra.IsBotKind(in.Kind) {
			// H-116: a bot (system/cron/plugin) writes as <kind>:<label>; its
			// display name carries its owner, so every row it writes shows
			// who answers for it.
			sp = RosterActor{Kind: in.Kind, StableKey: in.Kind + ":" + in.Label, Name: botDisplayName(in.Label, in.Kind, owner), Label: in.Label, OwnerID: owner.ID}
			ctx = withBotOwner(ctx, rosterShown(owner))
		}
		if lerr := x.rosterLabelFree(ctx, r, sp); lerr != nil {
			return opsinfra.ActorRegisterOut{}, lerr
		}
		if owner.StableKey == who.StableKey {
			// J-15: a contractor's own agent (lore agent start) is part of
			// their identity on the roster, like their own register; an
			// agent for someone else stays refused
			ctx = withOwnRosterRow(ctx)
		}
	} else {
		ctx = withOwnRosterRow(ctx) // J-15: a contractor still registers themselves
	}
	return x.registerSpec(ctx, r, sp, in.Kind)
}

// registerSpec is ActorRegister's write once the actor spec is known (x
// is the roster App): the identity-contact match (people only), the
// handle check, the row, the push. setup join reuses it (registerCaller).
func (x *App) registerSpec(ctx context.Context, r rosterAt, sp RosterActor, kind string) (opsinfra.ActorRegisterOut, error) {
	if kind != opsinfra.RegisterKindAgent && !opsinfra.IsBotKind(kind) { // a person ("" from a direct call, as before)
		if err := x.rosterFresh(ctx, r); err != nil {
			return opsinfra.ActorRegisterOut{}, err
		}
		// TEAM_PROFILES 6.3 (TP-4): a key that is an identity contact of an
		// existing actor is that person already; nothing is written, so a
		// second email never becomes a second actor.
		if out, ok, cerr := x.rosterContactMatch(ctx, r, sp.StableKey); cerr != nil || ok {
			return out, cerr
		}
	}
	if sp.Handle != "" {
		if herr := x.rosterHandleFree(ctx, r, sp.Handle, sp.StableKey); herr != nil {
			return opsinfra.ActorRegisterOut{}, herr
		}
	}
	if r.src == store.SourceRepo {
		// Q12, BUG-T1 (v0.1.17 liveCmdState): a no-org register puts its
		// actors row on the live ref, so the next command of every other
		// clone resolves the handle (`task add --assign @h`, Recipe02).
		ctx = store.WithLiveChoice(ctx, store.LiveChoice{Mode: store.LiveOn, Table: schema.TableActors})
	}
	id, created, err := x.RosterRegister(ctx, r.src, sp)
	if err != nil {
		return opsinfra.ActorRegisterOut{}, err
	}
	x.rosterPush(ctx, r)
	return opsinfra.ActorRegisterOut{ID: id, Kind: kind, Name: sp.Name, Handle: sp.Handle, Label: sp.Label, Owner: botOwnerOf(ctx), Created: created, Where: r.shown()}, nil
}

// rosterLabelFree refuses an agent or bot label another active agent or
// bot of another kind holds (H-116): @<label> names it in deactivate,
// assign and handoff, so cron:nightly and system:nightly would make
// @nightly name two actors.
func (x *App) rosterLabelFree(ctx context.Context, r rosterAt, sp RosterActor) error {
	other, taken, err := x.rosterFind(ctx, r, func(o RosterActor) bool {
		return o.Active && o.StableKey != sp.StableKey && agentLabelIs(o, sp.Label)
	})
	if err != nil || !taken {
		return err
	}
	return errs.New(errs.InvalidInput, "the label "+sp.Label+" is taken on "+r.of()+" by "+other.StableKey+" ("+other.ID+"): @"+sp.Label+" must name one agent or bot").
		WithHint("pick another label, e.g. lore actor register --kind " + sp.Kind + " --label " + sp.Label + "-" + sp.Kind + " (or stop the other one first: lore actor deactivate --handle @" + sp.Label + ")")
}

// botDisplayName is a bot's roster display name, "<label> (<kind>, owner
// <name>)": rows show their writer's display name, so the owner is on
// every row the bot writes (H-116).
func botDisplayName(label, kind string, owner RosterActor) string {
	name := owner.Name
	if name == "" {
		name = rosterHandleMark + owner.Handle
	}
	return label + " (" + kind + ", owner " + name + ")"
}

// botOwnerKey carries a bot registration's owner, as rosterShown names
// it, from ActorRegister to registerSpec's answer.
type botOwnerKey struct{}

// withBotOwner records owner (rosterShown) for the registration's answer.
func withBotOwner(ctx context.Context, owner string) context.Context {
	return context.WithValue(ctx, botOwnerKey{}, owner)
}

// botOwnerOf is the owner withBotOwner recorded ("" for people and agents).
func botOwnerOf(ctx context.Context) string {
	s, _ := ctx.Value(botOwnerKey{}).(string)
	return s
}

// rosterFresh brings the local copy of r's org store up to the remote
// before a person registers on it (devco D-277). The refusal of a person
// who left (RosterRegister, INTEG-ORG-1) reads their row from the local
// copy, and the fetch before a write is skipped or cut short whenever the
// last fetch is recent, autopush is off, or a held store's bounded fetch
// times out on a loaded machine: an offboard a teammate pushed a moment
// ago was then not seen and the register put the person back. So the
// register always fetches (merge only, nothing is pushed), and a remote it
// cannot reach refuses instead of deciding on an old roster. A repo
// roster has no store to fetch.
func (x *App) rosterFresh(ctx context.Context, r rosterAt) error {
	if r.src == store.SourceRepo {
		return nil
	}
	rep, err := x.Sync(fetchOnly(ctx), r.src)
	switch {
	case err == nil && !rep.Offline:
		return nil
	case err != nil && !errs.Has(err, errs.Offline):
		return fmt.Errorf("actor register: read the latest %s: %w", r.of(), err) // its own code (a refused merge, a bad store) stays
	}
	return errs.Wrap(errs.Offline, "cannot register on "+r.of()+": its store's remote could not be reached, and registering needs the latest roster (someone who left is refused)", err).
		WithHint("run `lore actor register` again once the store's remote is reachable (`lore whoami` shows the store's status)")
}

// registerCaller registers the caller (a person, or the person an agent
// acts for: rosterCaller) on r's roster, as
// `lore actor register` would, with x the roster App.
func (x *App) registerCaller(ctx context.Context, r rosterAt) (opsinfra.ActorRegisterOut, error) {
	who, err := x.rosterCaller(ctx, r)
	if err != nil {
		return opsinfra.ActorRegisterOut{}, err
	}
	sp := RosterActor{Kind: schema.ActorKindHuman, StableKey: who.StableKey, Name: who.DisplayName, Handle: defaultRosterHandle(who.Handle, who.StableKey)}
	return x.registerSpec(ctx, r, sp, opsinfra.RegisterKindHuman)
}

// ActorDeactivate implements opsinfra.Roster.
func (a *App) ActorDeactivate(ctx context.Context, handle string) (opsinfra.ActorDeactivateOut, error) {
	if a.opts.Roster != nil {
		return a.opts.Roster.ActorDeactivate(ctx, handle)
	}
	r, err := a.repoRoster(ctx)
	if err != nil {
		return opsinfra.ActorDeactivateOut{}, err
	}
	x, done, err := a.rosterApp(ctx, r)
	if err != nil {
		return opsinfra.ActorDeactivateOut{}, err
	}
	defer done()
	if _, err = x.rosterCaller(ctx, r); err != nil {
		return opsinfra.ActorDeactivateOut{}, err
	}
	act, err := x.rosterByHandle(ctx, r, handle)
	if err != nil {
		if gone := x.rosterInactive(ctx, r, handle); gone != nil && (errs.Has(err, errs.InvalidInput) || errs.Has(err, errs.NotFound)) {
			return opsinfra.ActorDeactivateOut{}, gone
		}
		return opsinfra.ActorDeactivateOut{}, err
	}
	if r.src == store.SourceRepo {
		// Same as register (Q12): the no-org roster change rides the live
		// ref so other clones see the actor gone on their next command.
		ctx = store.WithLiveChoice(ctx, store.LiveChoice{Mode: store.LiveOn, Table: schema.TableActors})
	}
	if err := x.RosterDeactivate(ctx, r.src, act.ID); err != nil {
		return opsinfra.ActorDeactivateOut{}, err
	}
	x.rosterPush(ctx, r)
	return opsinfra.ActorDeactivateOut{ID: act.ID, Name: act.Name, Kind: act.Kind}, nil
}

// rosterInactive is the refusal of deactivating @handle when the roster
// holds them but not as active (offboarded: left or archived, or a
// v0.1.17 deactivate): E_STATUS_CHANGE naming their status and the way
// back, the same answer as a second `lore actor offboard`. nil when no
// inactive actor has the handle (the caller's "no one is @h" stands).
// A read error is nil too: the lookup's own error is the one to show.
func (a *App) rosterInactive(ctx context.Context, r rosterAt, handle string) error {
	ref := strings.TrimPrefix(strings.TrimSpace(handle), rosterHandleMark)
	h := handleKey(ref)
	actors, err := a.RosterActors(ctx, r.src)
	if err != nil {
		return nil
	}
	for _, x := range actors {
		if x.Active || (x.Handle != h && !agentLabelIs(x, h) && x.ID != ref) {
			continue
		}
		if x.Kind == schema.ActorKindAgent {
			// devco:S-14: a stopped agent comes back with its owner's
			// `lore agent start --label`, not a person's register.
			return errs.New(errs.StatusChange, "agent @"+x.Label+" ("+x.ID+") is already deactivated; nothing to deactivate").
				WithHint("its owner starts it again with `lore agent start --label " + x.Label + " --yes`")
		}
		if x.Status == "" {
			// v0.1.17 deactivate (active=false only): they come back by
			// registering again (rosterNotOwner).
			return errs.New(errs.StatusChange, rosterShown(x)+" is already deactivated; nothing to deactivate").
				WithHint("they run `lore actor register` in a repo of the org to come back")
		}
		e := errs.New(errs.StatusChange, rosterShown(x)+" is already "+x.Status+"; nothing to deactivate")
		if x.Kind == schema.ActorKindHuman {
			return e.WithHint("to bring them back: lore actor rejoin --actor " + rosterRef(x) + " --type employee|contractor|intern|client_contact")
		}
		return e
	}
	return nil
}

// rosterAt is the roster a verb works on: the repo's own (no org, Q4) or
// the org folder of the resolved org's store ("<org>/<folder>", CFG1,
// P3-CMDLORE-5).
type rosterAt struct {
	src store.Source
	// where is the repo's own roster's name ("this repo"); an org roster
	// is named by label from src, "northwind (northwind/org)". An org
	// folder is no secret: it is printed as it is, in a pipe and in CI too.
	where string
	// org is the org's name for an org roster ("" for the repo's own): a
	// person who left is named as having left the org (rosterLeftErr).
	org string
}

// newRosterAt is the roster at src named where.
func newRosterAt(src store.Source, where string) rosterAt {
	return rosterAt{src: src, where: where}
}

// shown is the roster for output: the `where` of every op's JSON and the
// place a success line names after "in the roster of" ("acme (acme/org)",
// "this repo"). It is label: a line that named the folder ("registered in
// acme org/") was a third shape beside "the roster of acme (acme/org)"
// (devco D-668).
func (r rosterAt) shown() string { return r.label() }

// label names an org roster as the person knows it: the org entry, then
// the store folder holding it ("acme (acme/org)"); the repo's own roster
// keeps where ("this repo"). profilestore.Roster.Label is this, as the
// ops print "the roster of <label>" (devco D-647: "no teams on acmeops
// org/'s roster" glued a possessive onto a folder path).
func (r rosterAt) label() string {
	org, _, ok := strings.Cut(string(r.src), targetSep)
	if r.src == store.SourceRepo || !ok || org == "" {
		return r.where
	}
	return org + " (" + string(r.src) + ")"
}

// of is r in a sentence, "the roster of acme (acme/org)" or "the roster
// of this repo": every refusal and step line names a roster this one way,
// as team list does (devco D-663: "the roster in acme org/" was a second
// shape beside D-647's "the roster of <entry> (<org>/org)").
func (r rosterAt) of() string { return "the roster of " + r.label() }

// handleTakenErr refuses a handle another actor or team holds on r.
func (r rosterAt) handleTakenErr(handle, holder string) error {
	org := r.org // devco:D-670: the roster's org is known; "<org>" only for a roster with none
	if org == "" {
		org = "<org>"
	}
	return errs.New(errs.InvalidInput, fmt.Sprintf("handle @%s is taken by %s on %s", handle, holder, r.of())).
		WithHint("choose another handle (`lore identity set --org " + org + " --handle <h>`); handles are unique per roster")
}

// handleMissErr refuses a handle no active actor of r has.
func (r rosterAt) handleMissErr(handle string) error {
	return errs.New(errs.InvalidInput, "no one is @"+handle+" on "+r.of()).WithHint(r.missHint())
}

// goneErr refuses agents to a caller who left r (status left|archived).
func (r rosterAt) goneErr(status, ref string) error {
	return errs.New(errs.StatusChange, "you are "+status+" on "+r.of()+", so you cannot start agents there").
		WithHint("ask an admin to run `lore actor rejoin --actor " + ref + " --type …`")
}

// unregisteredErr refuses agents to a caller with no row on r.
func (r rosterAt) unregisteredErr() error {
	return errs.New(errs.InvalidInput, "you are not on "+r.of()+" yet").WithHint("run `lore actor register` first")
}

// deletedRowErr is a roster row of table found only as a tombstone.
func (r rosterAt) deletedRowErr(table row.Table, id ids.AnyID) error {
	return errs.New(errs.NotFound, "no "+string(table)+" row "+id.String()+" on "+r.of()+" (deleted)")
}

// actorMissErr is an actor reference no row of r matches.
func (r rosterAt) actorMissErr(ref string) error {
	return errs.New(errs.NotFound, "no actor "+ref+" on "+r.of()).WithHint(r.missHint())
}

// missHint is the hint for a handle missing from the roster.
func (r rosterAt) missHint() string {
	if r.src == store.SourceRepo {
		return repoRosterMissHint
	}
	// devco D-224: a register is committed in the teammate's store clone
	// and reaches the store with their `lore sync` (owner rule U-2), so
	// "lore sync here" alone left the handle missing. devco D-662: the
	// teammate's commands name their setup, so each runs as printed from
	// any folder (a bare `lore actor register` printed in the home folder
	// was refused there, E_NOT_A_STORE).
	return "they run `lore actor register --setup <setup>` and `lore sync --setup <setup>`, then `lore sync` here"
}

// repoRosterMissHint is the next step for a name the repo's own roster
// lacks. devco:S-5: a register or `lore agent start` in a teammate's clone
// is a live row kept in that clone until their `lore sync`, so the likely
// cause of a fresh name is a sync on both sides, named before registering.
const repoRosterMissHint = "if they registered (or started the agent) in another clone, they run `lore sync`, then you run `lore sync`; not registered yet: `lore actor register` (a person, run by them) or `lore agent start --label <label>` (an agent, run by its owner)"

// rosterLookups bounds a handle lookup: the store copy, then once more
// after syncing the roster's store.
const rosterLookups = 2

// rosterPush syncs an org roster's store at once (v0.1.17 autopush); a
// failure leaves the change committed in the local copy for `lore sync`.
// It reports whether the roster's commit stayed in the local clone (held):
// the store waits for `lore sync`, or the push did not reach the remote.
func (a *App) rosterPush(ctx context.Context, r rosterAt) (held bool) {
	if r.src == store.SourceRepo {
		return false
	}
	// C5 (B-16): nothing reaches a remote unless a person asked. The
	// roster's commit stays in the local clone (the write said so once)
	// unless the person chose push: now for that store.
	if v, err := a.StorePush(ctx, string(r.src)); err != nil || v.Push != string(storepush.ModeNow) {
		return true
	}
	out, err := a.SyncStores(ctx, string(r.src)) // best effort: committed locally, `lore sync` pushes
	if err != nil {
		return true
	}
	for _, rep := range out.Stores {
		if rep.Offline || rep.Refused > 0 || rep.HeldBy != "" {
			return true
		}
	}
	return false
}

// fetchOnly marks ctx so a store sync under it fetches and merges but never
// pushes (a lookup that missed reads the remote again; C5: a read never
// sends the person's waiting commits).
func fetchOnly(ctx context.Context) context.Context { return opsmigrate.WithNoPush(ctx) }

// rosterApp is the App the roster verbs write r with: a itself inside a
// git work tree or for the repo's own roster, else a store-only App on r's
// org folder store (BUG-T3, FA-AGENT-9: `lore actor register` outside any
// repo on a binary without a roster host, cmd/lore), closed by done. The
// old binary reaches the same App through its roster host (rosterCoreApp).
func (a *App) rosterApp(ctx context.Context, r rosterAt) (*App, func(), error) {
	noop := func() {}
	if r.src == store.SourceRepo {
		return a, noop, nil
	}
	if p, ok := pinnedRoster(ctx); ok && p.at.src == r.src {
		// a read naming its org (--store <org>, D-499) and the write
		// guard's roster of another org (RosterOfOrg): that org's roster
		// alone, whatever this folder's repo or org is, read as the person
		// that org knows (asOrg, devco D-694)
		alone, err := storeOnlyApp(ctx, asOrg(a.opts, p.at.org), p.one)
		if err != nil {
			return nil, noop, err
		}
		return alone, func() { _ = alone.Close() }, nil
	}
	if one, ok := a.cloneRosterStore(r.src); ok {
		// a store clone's company folder (D-445): the setup's org stores
		// do not name it, so StoreOnlyRoster would not find it
		alone, err := storeOnlyApp(ctx, a.opts, one)
		if err != nil {
			return nil, noop, err
		}
		return alone, func() { _ = alone.Close() }, nil
	}
	alone, ok, err := StoreOnlyRoster(ctx, a.opts, r.src)
	if err != nil {
		return nil, noop, err
	}
	if !ok {
		return a, noop, nil
	}
	return alone, func() { _ = alone.Close() }, nil
}

// repoRoster picks the roster (the caller is rosterCaller's). With an org,
// the roster is its org folder store when OrgStores attaches one; an org
// without one is refused rather than written to the wrong place.
func (a *App) repoRoster(ctx context.Context) (rosterAt, error) {
	if p, ok := pinnedRoster(ctx); ok { // a read naming its org (rosterstore.go)
		return p.at, nil
	}
	r := newRosterAt(store.SourceRepo, repoRosterWhere)
	if a.opts.Org != nil {
		org, err := a.opts.Org(ctx)
		if err != nil {
			return r, err
		}
		if org != nil {
			src, folder, ok, serr := a.orgRosterSource(ctx, org.Name)
			if serr != nil {
				return r, serr
			}
			if !ok {
				return r, errs.New(errs.NotImplemented, "org "+org.Name+"'s roster is kept in its org store, which this lore build does not reach for the roster").
					WithHint("set org_folder on one of the org's stores in " + lorehome.Shown() + "/config.yaml")
			}
			r = newRosterAt(src, org.Name+" "+folder+"/")
			return r, nil
		}
	}
	if c, ok := a.cloneRoster(); ok { // a store clone (scope.go)
		return c, nil
	}
	return r, nil
}

// rosterCaller is the person a roster change is made as (x is the roster
// App, rosterApp; r the roster). Owner rule 2026-11-11: a coding agent
// acts for its person and may do anything the person tells it, so its
// changes are made AS that person, and the write itself still records the
// agent ("<person> via <tool>", like every other write of it):
//
//	a person                         ─▶ themselves
//	a detected coding agent          ─▶ the person it was detected for (Resolved.Owner)
//	an agent actor (LORE_ACTOR)      ─▶ the owner its roster row names
//	an agent with no person behind   ─▶ E_INVALID_INPUT naming the fix
//
// An agent's change then passes agents.may_manage_people (default true; a
// team that sets it false opts into the refusal, profileWriter). No
// identity is refused.
func (a *App) rosterCaller(ctx context.Context, r rosterAt) (whoIs, error) {
	who, err := a.Who(ctx)
	if err != nil {
		return whoIs{}, err
	}
	if who.StableKey == "" {
		return whoIs{}, errs.New(errs.InvalidInput, "no identity: lore cannot tell who you are").WithHint("run `lore whoami` to see the identity chain")
	}
	person := whoIs{StableKey: who.StableKey, DisplayName: who.DisplayName, Handle: who.Handle}
	if who.Kind == schema.ActorKindAgent {
		if person, err = a.personBehind(ctx, r, who, "change the roster"); err != nil {
			return whoIs{}, err
		}
	}
	if a.agentCaller(ctx, who) {
		st, serr := a.rosterState(ctx, r.src, false)
		if serr != nil {
			return whoIs{}, serr
		}
		if serr = a.profileWriter(ctx, st, r.src); serr != nil {
			return whoIs{}, serr
		}
	}
	return person, nil
}

// agentCaller reports a caller lore sees as an agent: an agent identity
// (detected or LORE_ACTOR=agent:…), or a surface that fixed an agent on the
// call (REST X-Lore-Agent, profileContext).
func (a *App) agentCaller(ctx context.Context, who identity.Resolved) bool {
	if who.Kind == schema.ActorKindAgent || who.PolicyAgent() != "" {
		return true // a bot too: agents.may_manage_people binds it (H-259)
	}
	if creditedAgent(ctx) != "" {
		return true // a person-credited setup step run through an agent (D-424)
	}
	c, ok := ctx.Value(profileCallerKey{}).(op.Caller)
	return ok && c.Agent != ""
}

// personBehind is the person agent who acts for on r: the person a coding
// agent was detected for, else the owner the agent actor's roster row
// names. An agent with neither has no person behind it and is refused for
// what (the change it tried), with the two ways to give it one.
func (a *App) personBehind(ctx context.Context, r rosterAt, who identity.Resolved, what string) (whoIs, error) {
	if o := who.Owner; o != nil && o.StableKey != "" {
		id, err := o.ActorID()
		if err != nil {
			return whoIs{}, err
		}
		return whoIs{StableKey: o.StableKey, DisplayName: o.DisplayName, Handle: o.Handle, ID: id}, nil
	}
	ag, ok, err := a.rosterFind(ctx, r, func(x RosterActor) bool { return x.StableKey == who.StableKey })
	if err != nil {
		return whoIs{}, err
	}
	if ok && ag.OwnerID != "" {
		own, found, ferr := a.rosterFind(ctx, r, func(x RosterActor) bool { return x.ID == ag.OwnerID && x.Kind == schema.ActorKindHuman })
		if ferr != nil {
			return whoIs{}, ferr
		}
		if found {
			id, perr := ids.Parse[ids.Actor](own.ID)
			if perr != nil {
				return whoIs{}, errs.Wrap(errs.Internal, "roster: owner id of "+who.StableKey, perr)
			}
			return whoIs{StableKey: own.StableKey, DisplayName: own.Name, Handle: own.Handle, ID: id}, nil
		}
	}
	e := errs.New(errs.InvalidInput, "the agent "+who.StableKey+" has no person behind it on "+r.of()+", so it cannot "+what).
		WithHint("its person runs it in their own terminal" + errs.HintOr + "register the agent with an owner: `lore agent start --label <l> --owner @<person>`")
	e.NeedsPerson = true
	return whoIs{}, e
}

// rosterPerson is the actor id of the person st's caller is or acts for on
// r (profilestore.Roster.Caller): the caller's own actor for a person (or
// their identity in r's org when a write there is stamped with it,
// storeWho), the person behind a coding agent (personBehind). An agent
// with no person behind it keeps its own id; its writes are refused by
// rosterCaller.
func (a *App) rosterPerson(ctx context.Context, st *state, r rosterAt) ids.ID[ids.Actor] {
	if st.who.Kind != schema.ActorKindAgent && !botWithOwner(st.who) {
		if w, ok := st.writerOfOrg(r.src); ok {
			return w.id
		}
		return st.actor
	}
	p, err := a.personBehind(ctx, r, st.who, "act on the roster")
	if err != nil || p.ID.IsZero() {
		return st.actor
	}
	return p.ID
}

// botWithOwner reports a bot actor (system/cron/plugin) whose owner the
// open bound from the roster (bindBotOwner): it acts for that person on
// the roster, as a coding agent acts for its person (H-116).
func botWithOwner(who identity.Resolved) bool {
	return identity.IsBotKind(who.Kind) && who.Owner != nil && who.Owner.StableKey != ""
}

// orgRosterSource is the "<org>/<org folder>" store OrgStores attaches for
// org (ok false when none).
func (a *App) orgRosterSource(ctx context.Context, org string) (store.Source, string, bool, error) {
	if a.opts.OrgStores == nil {
		return "", "", false, nil
	}
	list, err := a.opts.OrgStores(ctx)
	if err != nil {
		return "", "", false, err
	}
	prefix := org + orgconf.RefSep
	for _, st := range list {
		if folder, ok := strings.CutPrefix(string(st.Name), prefix); ok && folder != "" {
			return st.Name, folder, true, nil
		}
	}
	return "", "", false, nil
}

// whoIs is the part of the identity a registration uses. ID is the
// person's actor id when an agent acts for them (personBehind); zero for a
// person, whose id is the App's own actor.
type whoIs struct {
	StableKey, DisplayName, Handle string
	ID                             ids.ID[ids.Actor]
}

// agentStableKeyPrefix starts an agent actor's stable key (F18).
const agentStableKeyPrefix = "agent:"

// humanStableKeyPrefix starts a person's stable key (human:<email>).
const humanStableKeyPrefix = "human:"

// defaultRosterHandle is the handle when the identity names none: the local
// part of the email of a human stable key (v0.1.17 defaultHandle, cookbook 2).
func defaultRosterHandle(handle, stableKey string) string {
	if handle != "" {
		return handle
	}
	email, ok := strings.CutPrefix(stableKey, humanStableKeyPrefix)
	if !ok {
		return ""
	}
	if local, _, found := strings.Cut(email, "@"); found {
		return local
	}
	return ""
}

// rosterHandleFree refuses a handle another active actor or team holds.
func (a *App) rosterHandleFree(ctx context.Context, r rosterAt, handle, stableKey string) error {
	actors, err := a.RosterActors(ctx, r.src)
	if err != nil {
		return err
	}
	holder := ""
	for _, x := range actors {
		if x.Active && x.Handle == handle && x.StableKey != stableKey {
			holder = "actor " + x.Name
		}
	}
	if holder == "" {
		teams, terr := a.RosterTeams(ctx, r.src)
		if terr != nil {
			return terr
		}
		for _, t := range teams {
			if t.Active && t.Handle == handle {
				holder = "team " + t.Handle
			}
		}
	}
	if holder == "" {
		return nil
	}
	return r.handleTakenErr(handle, holder)
}

// rosterByHandle finds the active actor @handle on the repo's roster. An
// act_ id names its actor, and an agent (which has a label, no handle) is
// named by @<label> as a fallback when no person holds the handle
// (devco:S-14: `lore actor deactivate --handle @agent-lead-2` and every
// other roster verb resolve an agent the way `lore handoff add --for` does).
func (a *App) rosterByHandle(ctx context.Context, r rosterAt, handle string) (RosterActor, error) {
	if id, perr := ids.Parse[ids.Actor](strings.TrimPrefix(strings.TrimSpace(handle), rosterHandleMark)); perr == nil {
		x, ok, err := a.rosterFind(ctx, r, func(x RosterActor) bool { return x.ID == id.String() })
		if err != nil || ok {
			return x, err
		}
		return RosterActor{}, r.actorMissErr(id.String())
	}
	h := handleKey(handle)
	x, ok, err := a.rosterFind(ctx, r, func(x RosterActor) bool { return x.Handle == h })
	if err != nil || ok {
		return x, err
	}
	if x, ok, err = a.rosterFind(ctx, r, func(x RosterActor) bool { return agentLabelIs(x, h) }); err != nil || ok {
		return x, err
	}
	if near, found := a.nearHandle(ctx, r, h); found {
		return RosterActor{}, errs.New(errs.InvalidInput, "no one is @"+h+" on "+r.of()).WithHint(nearHandleHint(near, h))
	}
	return RosterActor{}, r.handleMissErr(h)
}

// agentLabelIs reports whether x is an agent with no handle whose label is
// h: an agent is registered by label (`lore agent start --label`), so
// @<label> is how people name it.
func agentLabelIs(x RosterActor, h string) bool {
	return (x.Kind == schema.ActorKindAgent || opsinfra.IsBotKind(x.Kind)) && x.Handle == "" && x.Label != "" && x.Label == h
}

// handleKey is a typed @handle as roster handles are stored: without its
// @, accents folded and lowercased (ops/team personHandle), so @chloé,
// @Chloe and @chloe name the same person (I-10). Stored handles are one
// ASCII word, so the fold never hides a match.
func handleKey(handle string) string {
	return strings.ToLower(textnorm.ASCIIFold(strings.TrimPrefix(strings.TrimSpace(handle), rosterHandleMark)))
}

// nearHandleMin is the shortest handle nearHandle pairs by prefix: shorter
// ones (@a, @ab) are a prefix of too many names to suggest.
const nearHandleMin = 3

// nearHandle is the active person on r whose handle is close to h (one is
// the other plus a tail, or they differ only in '-' and '_'): the
// suggestion a miss names instead of "they run lore actor register" when
// the person is in fact on the roster under a cut handle (I-10: a roster
// written before accents were folded holds @chlo for chloé).
func (a *App) nearHandle(ctx context.Context, r rosterAt, h string) (string, bool) {
	actors, err := a.RosterActors(ctx, r.src)
	if err != nil {
		return "", false
	}
	bare := func(s string) string { return strings.NewReplacer("-", "", "_", "").Replace(s) }
	for _, x := range actors {
		if !x.Active || x.Handle == "" || x.Handle == h {
			continue
		}
		short, long := x.Handle, h
		if len(short) > len(long) {
			short, long = long, short
		}
		if bare(x.Handle) == bare(h) || len(short) >= nearHandleMin && strings.HasPrefix(long, short) {
			return x.Handle, true
		}
	}
	return "", false
}

// nearHandleHint names the close handle and how to rename it to h.
func nearHandleHint(near, h string) string {
	return "did you mean @" + near + "? (`lore member edit --who @" + near + " --handle " + h + "` renames it)"
}

// rosterFind is the active roster actor match picks. A miss on an org
// roster re-reads it once after syncing its store (v0.1.17 refreshOnMiss
// and stores.RosterCheck: a teammate, or the caller on another machine,
// may have just registered, BUG-T6): a hit costs no fetch, a repo roster
// is never synced, and a sync that fails leaves the local copy's miss
// standing. Every roster lookup that refuses on a miss goes through it
// (rosterByHandle, rosterOwner, requireRosterAgent).
func (a *App) rosterFind(ctx context.Context, r rosterAt, match func(RosterActor) bool) (RosterActor, bool, error) {
	for attempt := 0; attempt < rosterLookups; attempt++ {
		if attempt > 0 {
			if r.src == store.SourceRepo {
				break
			}
			if _, serr := a.Sync(fetchOnly(ctx), r.src); serr != nil {
				break
			}
		}
		actors, err := a.RosterActors(ctx, r.src)
		if err != nil {
			return RosterActor{}, false, err
		}
		for _, x := range actors {
			if x.Active && match(x) {
				return x, true, nil
			}
		}
	}
	return RosterActor{}, false, nil
}

// rosterNotOwner is the refusal when the caller has no active row on r:
// an offboarded person (explicit left or archived, INTEG-ORG-1) is told
// their status and that only `lore actor rejoin` brings them back; anyone
// else (never registered, or a v0.1.17 deactivate) is told to register.
func (a *App) rosterNotOwner(ctx context.Context, r rosterAt, callerKey string) error {
	actors, err := a.RosterActors(ctx, r.src)
	if err != nil {
		return err
	}
	for _, x := range actors {
		if x.StableKey == callerKey && x.Kind == schema.ActorKindHuman && rosterGone(x.Status) {
			return r.goneErr(x.Status, rosterRef(x))
		}
	}
	return r.unregisteredErr()
}

// rosterOwner is an agent's owner: @handle, or the caller's own actor.
func (a *App) rosterOwner(ctx context.Context, r rosterAt, handle, callerKey string) (RosterActor, error) {
	var owner RosterActor
	if handle != "" {
		o, err := a.rosterByHandle(ctx, r, handle)
		if err != nil {
			return RosterActor{}, err
		}
		owner = o
	} else {
		o, found, err := a.rosterFind(ctx, r, func(x RosterActor) bool { return x.StableKey == callerKey })
		if err != nil {
			return RosterActor{}, err
		}
		owner = o
		if !found {
			return RosterActor{}, a.rosterNotOwner(ctx, r, callerKey)
		}
	}
	if owner.Kind != schema.ActorKindHuman {
		return RosterActor{}, errs.New(errs.InvalidInput, "an agent's owner must be a human on the roster")
	}
	return owner, nil
}
