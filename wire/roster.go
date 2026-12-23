package wire

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/identity"
	"github.com/thesatellite-ai/lore/adapters/lorehome"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// The org roster on the core (LORE_TEAM_SPEC F18, CFG1): actors and teams
// are rows of the org store's org/ folder, written through the engine like
// every row (scanned, stamped, audited). The caller names the store folder
// (the old binary passes "<org>/<org folder>", which Options.OrgStores
// attached); no client repo is ever a roster target, because the org
// folder is internal (refused below when the engine marks it client).
//
// Ids: an actor's id is the deterministic id of its stable key
// (identity.ActorID), so the same person registering on two machines
// writes one file; a team's id is the engine's natural id of its key
// (project_id, handle) in that store.

// Roster field names (schema.Builtin actors and teams).
const (
	rosterFieldLabel   = "label"
	rosterFieldOwner   = "owner_actor_id"
	rosterFieldActive  = "active"
	rosterFieldLeftAt  = "left_at"
	rosterFieldProject = "project_id"
	rosterFieldName    = "name"
)

// RosterActor is one actor on a roster, as read or to be registered.
type RosterActor struct {
	ID        string
	Kind      string // schema.ActorKinds: human, agent, …
	StableKey string
	Name      string
	Handle    string
	Label     string
	OwnerID   string
	Active    bool
	// Status is the explicit TEAM_PROFILES status column (left, archived,
	// …) as written by offboard, rejoin and `lore actor status`; empty on
	// a v0.1.17 row and on a no-org roster, where only Active says gone.
	// It is not the derived teamprofile.StatusOf: register needs to tell
	// an offboarded person (rejoin) from a v0.1.17 deactivate (register).
	Status string
	// LeftAt is the left_at column (RFC 3339) of a person who left; empty
	// while they are in the org. Refusals name the day (rosterLeftErr).
	LeftAt string
}

// RosterTeam is one team on a roster.
type RosterTeam struct {
	ID      string
	Handle  string
	Name    string
	Members []string // actor ids
	Active  bool
}

// rosterState opens the App for a roster write or read in target and
// refuses a store the engine treats as a client repo (a roster names
// people; F18 keeps emails out of customer repositories).
func (a *App) rosterState(ctx context.Context, target store.Source, write bool) (*state, error) {
	var st *state
	var err error
	if write {
		st, err = a.writeStateFor(ctx, target)
	} else {
		st, err = a.state(ctx)
	}
	if err != nil {
		return nil, err
	}
	if !slices.Contains(st.eng.Stores(), target) && !st.storeOnly {
		// devco N-1: a long-lived App (the setup page, `lore api`) opened
		// its state before this same request wrote the org entry that
		// attaches target (the admin setup's team step): open it again
		// from the files as they are now, once, before refusing. A
		// store-only state (openStoreOnlyOn) is never reopened: it is the
		// one store it was opened on by design, and a full reopen outside
		// a repo fails and sticks (devco D-694: the write guard's own
		// roster lookup asks for the repo store, which it lacks, and left
		// the App answering E_NOT_A_STORE to every later call).
		if st, err = a.reopenForStore(ctx, target, write); err != nil {
			return nil, err
		}
	}
	if !slices.Contains(st.eng.Stores(), target) {
		return nil, errs.New(errs.NotFound, "roster: no store named "+string(target)+" is attached").
			WithHint("the org's store is attached from " + lorehome.Shown() + "/config.yaml in a repo of that org")
	}
	if st.eng.IsClient(target) {
		return nil, errs.New(errs.LeakBlocked, "roster: "+string(target)+" is a client repo; the roster lives in the org's store")
	}
	// D-17: a roster write stamps its writer, and an agent session (`lore
	// agent start` inside a coding tool) had no actor row in the org store,
	// so every member's doctor warned about it for good. Its row goes in
	// first, as any other write's does (ensureActor); a person's own row
	// is the register write itself.
	if write && actorKindOf(st.who.Kind) == schema.ActorKindAgent {
		if err = a.ensureActor(ctx, st, target); err != nil {
			return nil, err
		}
	}
	return st, nil
}

// StoreFormat is the lore-store.yaml version of an attached store (1 =
// v0.1.17, rowfs.MarkerFirstStores and above = 0.1.18); 0 when the backend has no marker
// (the repo store). The old binary keeps a v0.1.17 org store on its own
// roster code until `lore migrate run`, so teammates on v0.1.17 never see
// `_v: 2` rows there.
func (a *App) StoreFormat(ctx context.Context, target store.Source) (int, error) {
	st, err := a.state(ctx)
	if err != nil {
		return 0, err
	}
	mb, ok := concrete(st.byName[target]).(markerBackend)
	if !ok {
		return 0, nil
	}
	return mb.Marker().Version, nil
}

// RosterActors lists the actors of target's roster (tombstones skipped).
func (a *App) RosterActors(ctx context.Context, target store.Source) ([]RosterActor, error) {
	st, err := a.rosterState(ctx, target, false)
	if err != nil {
		return nil, err
	}
	rows, err := st.eng.List(ctx, target, schema.TableActors)
	if err != nil {
		return nil, err
	}
	out := make([]RosterActor, 0, len(rows))
	for _, r := range rows {
		if !r.Deleted {
			out = append(out, actorOfRow(r))
		}
	}
	return out, nil
}

// RosterTeams lists the teams of target's roster (tombstones skipped),
// sorted by handle.
func (a *App) RosterTeams(ctx context.Context, target store.Source) ([]RosterTeam, error) {
	st, err := a.rosterState(ctx, target, false)
	if err != nil {
		return nil, err
	}
	rows, err := st.eng.List(ctx, target, schema.TableTeams)
	if err != nil {
		return nil, err
	}
	out := make([]RosterTeam, 0, len(rows))
	for _, r := range rows {
		if !r.Deleted {
			out = append(out, teamOfRow(r))
		}
	}
	slices.SortFunc(out, func(x, y RosterTeam) int { return strings.Compare(x.Handle, y.Handle) })
	return out, nil
}

// RosterRegister creates or refreshes sp in target (idempotent: the id is
// identity.ActorID(sp.StableKey)); created reports a new row. The caller
// checks handle uniqueness first (RosterActors, RosterTeams).
func (a *App) RosterRegister(ctx context.Context, target store.Source, sp RosterActor) (id string, created bool, err error) {
	st, err := a.rosterState(ctx, target, true)
	if err != nil {
		return "", false, err
	}
	aid, err := identity.ActorID(sp.StableKey)
	if err != nil {
		return "", false, err
	}
	fields, err := textFields(map[string]string{actorFieldKind: sp.Kind, actorFieldDisplay: sp.Name, actorFieldKey: sp.StableKey,
		actorFieldHandle: sp.Handle, rosterFieldLabel: sp.Label})
	if err != nil {
		return "", false, err
	}
	if sp.OwnerID != "" {
		owner, perr := ids.ParseAny(sp.OwnerID)
		if perr != nil {
			return "", false, errs.Wrap(errs.InvalidInput, "roster: the owner id is not valid", perr)
		}
		ref, rerr := value.RefOf(owner)
		if rerr != nil {
			return "", false, rerr
		}
		fields[rosterFieldOwner] = ref
	}
	fields[rosterFieldActive] = value.BoolOf(true)
	if target != store.SourceRepo {
		// The org folder's first roster write also gives the folder its
		// project row (v0.1.17 ensureProjectRow): the row every clone
		// agrees on, named by _meta.json (see rosterProject).
		if _, perr := a.rosterProject(ctx, st, target, rosterFolderName(target)); perr != nil {
			return "", false, perr
		}
	}
	ref := engine.Ref{Store: target, Table: schema.TableActors, ID: aid.Any()}
	_, cur, gerr := st.eng.Get(ctx, ref)
	switch {
	case gerr == nil && !cur.Deleted:
		// INTEG-ORG-1: a person an admin offboarded (status left or
		// archived) comes back only through `lore actor rejoin`, which
		// opens a new company period; a register would flip active back on
		// with the status still left and let them start agents. A v0.1.17
		// `lore actor deactivate` (active false, no status) keeps its
		// register-reactivates rule, the only way back on a no-org roster.
		if was := actorOfRow(cur); was.Kind == schema.ActorKindHuman && rosterGone(was.Status) {
			return "", false, errs.New(errs.StatusChange, rosterShown(was)+" is "+was.Status+" on this roster; registering again does not bring someone back").
				WithHint("ask an admin to run `lore actor rejoin --actor " + rosterRef(was) + " --type …`")
		}
		fields[rosterFieldLeftAt] = value.Null{}
		_, err = st.eng.Update(ctx, ref, fields)
		a.wrote(err)
		return aid.String(), false, err
	case gerr != nil && !errs.Has(gerr, errs.NotFound):
		return "", false, gerr
	}
	_, err = st.eng.CreateWithID(ctx, target, schema.TableActors, aid.Any(), fields)
	a.wrote(err)
	if err != nil {
		return "", false, err
	}
	// a chain inside ensureActor already holds actorMu (D-738): its holder
	// is parked in the call this one runs inside, so the map is set as is
	_, unlock, _ := lockActors(ctx, st)
	if aid == st.actor {
		st.actorDone[target] = true // the caller's own row: ensureActor must not write it again
	}
	unlock()
	return aid.String(), true, nil
}

// RosterDeactivate marks actor id in target gone (active false, left_at
// now); actors are never deleted, so old rows still resolve.
func (a *App) RosterDeactivate(ctx context.Context, target store.Source, id string) error {
	st, err := a.rosterState(ctx, target, true)
	if err != nil {
		return err
	}
	aid, err := ids.ParseAny(id)
	if err != nil {
		return errs.Wrap(errs.InvalidInput, "roster: the actor id is not valid", err)
	}
	_, err = st.eng.Update(ctx, engine.Ref{Store: target, Table: schema.TableActors, ID: aid},
		map[string]value.Value{rosterFieldActive: value.BoolOf(false), rosterFieldLeftAt: value.DateTimeFrom(a.opts.Wall())})
	a.wrote(err)
	return err
}

// RosterTeamPut creates or updates the team handle in target with members
// (actor ids) and, when name is not empty, its display name; created
// reports a new row. A team belongs to the folder's project row (teams
// project_id is required): the folder's first live projects row, created
// (named after folder) when it has none.
func (a *App) RosterTeamPut(ctx context.Context, target store.Source, folder, handle, name string, members []string) (id string, created bool, err error) {
	st, err := a.rosterState(ctx, target, true)
	if err != nil {
		return "", false, err
	}
	list := make([]value.Value, 0, len(members))
	for _, m := range members {
		mid, perr := ids.ParseAny(m)
		if perr != nil {
			return "", false, errs.Wrap(errs.InvalidInput, "roster: a member id is not valid", perr)
		}
		ref, rerr := value.RefOf(mid)
		if rerr != nil {
			return "", false, rerr
		}
		list = append(list, ref)
	}
	memberList, err := value.ListOf(value.KindRef, list...)
	if err != nil {
		return "", false, err
	}
	fields := map[string]value.Value{schema.FieldTeamMembers: memberList, rosterFieldActive: value.BoolOf(true)}
	if name != "" {
		t, terr := value.TextOf(name)
		if terr != nil {
			return "", false, errs.Wrap(errs.InvalidInput, "roster: the team name is not valid text", terr)
		}
		fields[actorFieldDisplay] = t
	}
	rows, err := st.eng.List(ctx, target, schema.TableTeams)
	if err != nil {
		return "", false, err
	}
	for _, r := range rows {
		if !r.Deleted && fieldText(r, actorFieldHandle) == handle {
			fields[rosterFieldLeftAt] = value.Null{}
			_, err = st.eng.Update(ctx, engine.Ref{Store: target, Table: schema.TableTeams, ID: r.ID}, fields)
			a.wrote(err)
			return r.ID.String(), false, err
		}
	}
	project, err := a.rosterProject(ctx, st, target, folder)
	if err != nil {
		return "", false, err
	}
	h, err := value.TextOf(handle)
	if err != nil {
		return "", false, errs.Wrap(errs.InvalidInput, "roster: the team handle is not valid text", err)
	}
	fields[actorFieldHandle] = h
	fields[rosterFieldProject] = project
	w, err := st.eng.Create(ctx, target, schema.TableTeams, fields)
	a.wrote(err)
	if err != nil {
		return "", false, err
	}
	return w.Row.ID.String(), true, nil
}

// rosterProject is the ref to target's project row (see RosterTeamPut),
// creating it when the folder has none.
//
// The row's id is the folder's _meta.json project_id (rowfs
// Folder.ProjectID: the shared copy's, else the natural id of store and
// folder, recorded by the folder's first write). So two clones that create
// the same folder seconds apart, neither seeing the other's push, write the
// same project row file, which merges, instead of two rows under random ids
// (one per racing creator) that made every later @handle command
// E_AMBIGUOUS_PROJECT. A folder an older lore left with extra project rows
// resolves to the one _meta.json names. A backend with no folder identity
// (the store root, a test backend) keeps the first live row, else a new
// one under the engine's id.
func (a *App) rosterProject(ctx context.Context, st *state, target store.Source, folder string) (value.Ref, error) {
	pid, err := folderProjectIDOf(ctx, st, target)
	if err != nil {
		return value.Ref{}, err
	}
	// staged reads (devco:D-1182): a place with no natural project id got one
	// more nameless project row for every line of a batch, each line not
	// seeing the row the line before it staged
	rows, err := st.eng.List(engine.WithStagedReads(ctx), target, schema.TableProjects)
	if err != nil {
		return value.Ref{}, err
	}
	var live []row.Row
	for _, r := range rows {
		if r.Deleted {
			continue
		}
		if !pid.IsZero() && r.ID == pid.Any() {
			return value.RefOf(r.ID)
		}
		live = append(live, r)
	}
	if pid.IsZero() && len(live) > 0 {
		slices.SortFunc(live, func(x, y row.Row) int { return strings.Compare(x.ID.String(), y.ID.String()) })
		return value.RefOf(live[0].ID)
	}
	// devco:T-11: a read (search, list, show, context) never creates a row.
	// lore search in a repo with no lore data reached here for the personal
	// store's root (no folder id) and committed a nameless project row there,
	// which the next lore sync pushed.
	// devco D-505: the refusal carries engine.ErrNoPlaceProject, so a read
	// that filters by "this project" (content lists, link, tag, repo list)
	// reads every project's rows instead, as memory list does here.
	if access, known := engine.AccessOf(ctx); known && access == op.AccessRead {
		return value.Ref{}, errs.Wrap(errs.NotFound, "store "+string(target)+" has no project row yet, and a read never makes one", engine.ErrNoPlaceProject).
			WithHint(noPlaceProjectHint(target))
	}
	// devco D-738: the audit's session lookup (chainAudit.Session ->
	// CurrentSession -> Project) runs inside the write it records, often
	// while ensureActor holds actorMu, so it must never write the folder's
	// project row itself: that write took actorMu again and an agent's
	// first write after lore org link waited on itself forever. The row is
	// the folder's natural id, which the write in progress (or the next)
	// creates, so the session links to that id; with no natural id there
	// is no project to link yet.
	if findingSessionOf(ctx) {
		if !pid.IsZero() {
			return value.RefOf(pid.Any())
		}
		return value.Ref{}, errs.Wrap(errs.NotFound, "store "+string(target)+" has no project row yet, and the session lookup never makes one", engine.ErrNoPlaceProject)
	}
	n, err := value.TextOf(folder)
	if err != nil {
		return value.Ref{}, errs.Wrap(errs.InvalidInput, "roster: the folder name is not valid text", err)
	}
	fields := map[string]value.Value{rosterFieldName: n}
	if pid.IsZero() {
		w, err := a.withAgentRow(ctx, st, target, func(ctx context.Context) (engine.Written, error) {
			return st.eng.Create(ctx, target, schema.TableProjects, fields)
		})
		a.wrote(err)
		if err != nil {
			return value.Ref{}, err
		}
		return value.RefOf(w.Row.ID)
	}
	return a.createFolderProject(ctx, st, target, pid, fields)
}

// createFolderProject creates target's folder project row under the
// folder's natural id pid. devco D-437: parallel first writes into a new
// folder each create this row; one that lost the race (another lore
// process made the row after this one listed the folder) got E_STALE and
// failed its write. The row it finds is the row it wanted: it re-reads the
// folder and uses it.
func (a *App) createFolderProject(ctx context.Context, st *state, target store.Source, pid ids.ID[ids.Project], fields map[string]value.Value) (value.Ref, error) {
	// devco:D-665: the row is made on the side of the command that wrote
	// to the folder first (a rule add, a team invite), so its own commit is
	// named for it, "lore: project add prj_…: <folder>", never "lore: rule
	// add prj_…" (a rule that is not in that commit).
	ctx = store.WithCommitOp(ctx, folderProjectOp)
	_, err := a.withAgentRow(ctx, st, target, func(ctx context.Context) (engine.Written, error) {
		return st.eng.CreateWithID(ctx, target, schema.TableProjects, pid.Any(), fields)
	})
	if errors.Is(err, store.ErrStale) {
		if _, rerr := st.eng.Refresh(ctx, target); rerr != nil {
			return value.Ref{}, rerr
		}
		return value.RefOf(pid.Any())
	}
	a.wrote(err)
	if err != nil {
		return value.Ref{}, err
	}
	return value.RefOf(pid.Any())
}

// withAgentRow runs create, lore's own write of a folder's project row,
// after an agent caller's actor row is in place (ensureActor, in one batch
// with the row when it lands in target itself). devco:D-694: the project
// row is made when a command first resolves the folder's project
// (memory add --to <org>/<team folder>, before its own write batch), so
// it was committed stating the agent as its writer before the agent's row
// existed anywhere; every reader's authority replay then held that gated
// row back ("claims to be written by …") and the note that pointed at it
// failed E_NOT_FOUND. A person's own row is not written here: their
// register write or the roster already holds it.
func (a *App) withAgentRow(ctx context.Context, st *state, target store.Source, create func(context.Context) (engine.Written, error)) (engine.Written, error) {
	if actorKindOf(st.who.Kind) != schema.ActorKindAgent {
		return create(ctx)
	}
	return a.withActorRows(ctx, st, func(ctx context.Context) (engine.Written, error) {
		if err := a.ensureActor(ctx, st, target); err != nil {
			return engine.Written{}, err
		}
		return create(ctx)
	})
}

// folderProjectOp names the commit of a folder's project row
// (createFolderProject).
const folderProjectOp = "project.add"

// folderProjectIDOf is target's folder project id (_meta.json project_id,
// or the id its first write records); zero when the backend has no folder
// identity.
func folderProjectIDOf(ctx context.Context, st *state, target store.Source) (ids.ID[ids.Project], error) {
	fb, ok := concrete(st.byName[target]).(folderIDOf)
	if !ok {
		return ids.ID[ids.Project]{}, nil
	}
	pid, err := fb.FolderProjectID(ctx)
	if err != nil {
		return ids.ID[ids.Project]{}, err
	}
	return pid, nil
}

// rosterFolderName is the folder part of a "<store>/<folder>" target, the
// name the folder's project row carries.
func rosterFolderName(target store.Source) string {
	if _, f, ok := strings.Cut(string(target), targetSep); ok {
		return f
	}
	return string(target)
}

// textFields turns the non-empty strings of vals into Text values.
func textFields(vals map[string]string) (map[string]value.Value, error) {
	out := map[string]value.Value{}
	for k, v := range vals {
		if v == "" {
			continue
		}
		t, err := value.TextOf(v)
		if err != nil {
			return nil, errs.Wrap(errs.InvalidInput, "roster: "+k+" is not valid text", err)
		}
		out[k] = t
	}
	return out, nil
}

// fieldText is a field as text ("" when absent or null).
func fieldText(r row.Row, name string) string {
	v, ok := r.Fields[name]
	if !ok || v == nil || v.Kind() == value.KindNull {
		return ""
	}
	return v.String()
}

// fieldActive reads active: absent counts as active (v0.1.17 rows that
// never set it), only an explicit false is gone.
func fieldActive(r row.Row) bool { return fieldText(r, rosterFieldActive) != "false" }

// actorOfRow reads one actors row.
func actorOfRow(r row.Row) RosterActor {
	return RosterActor{ID: r.ID.String(), Kind: fieldText(r, actorFieldKind), StableKey: fieldText(r, actorFieldKey),
		Name: fieldText(r, actorFieldDisplay), Handle: fieldText(r, actorFieldHandle), Label: fieldText(r, rosterFieldLabel),
		OwnerID: fieldText(r, rosterFieldOwner), Active: fieldActive(r), Status: fieldText(r, schema.FieldActorStatus),
		LeftAt: fieldText(r, schema.FieldActorLeftAt)}
}

// rosterGone reports whether an explicit status puts a person off the
// roster until `lore actor rejoin` (TEAM_PROFILES 5.3: left and archived
// move back to active only through rejoin).
func rosterGone(status string) bool {
	return status == schema.ActorStatusLeft || status == schema.ActorStatusArchived
}

// rosterShown names x in a message: "Mira Patel (@mira)", or the id when
// the row has neither name nor handle.
func rosterShown(x RosterActor) string {
	switch {
	case x.Name != "" && x.Handle != "":
		return x.Name + " (@" + x.Handle + ")"
	case x.Handle != "":
		return "@" + x.Handle
	case x.Name != "":
		return x.Name
	}
	return x.ID
}

// rosterRef is the argument that names x on a command line: @handle, else
// the actor id.
func rosterRef(x RosterActor) string {
	if x.Handle != "" {
		return "@" + x.Handle
	}
	return x.ID
}

// teamOfRow reads one teams row.
func teamOfRow(r row.Row) RosterTeam {
	t := RosterTeam{ID: r.ID.String(), Handle: fieldText(r, actorFieldHandle), Name: fieldText(r, actorFieldDisplay), Active: fieldActive(r)}
	// any form: a List, or a JSON array as a row file may decode
	t.Members = value.ItemStrings(r.Fields[schema.FieldTeamMembers])
	return t
}

// StoreOnlyRoster returns an App for a roster command run outside any repo
// (BUG-T3, FA-AGENT-9): when opts.RepoDir is not inside a git work tree,
// the App opens only the org store folder target (storeOnlyApp) and has
// no repo state, so every repo-only path (store operations, SeedRepoMeta,
// anything on configState) fails with E_NOT_A_STORE. Inside a work tree it
// returns nil, false: the caller keeps its normal App, whose full open
// attaches the org store beside the repo. Only the roster commands call
// this; every other command keeps requiring a repo (fail closed).
//
// A read in a git repo with no lore project (no .lore/, not linked by a
// store through its remote) is served the same way: the full open would
// refuse it (a read creates nothing there, doctor_nocreate.go), yet the
// roster lives in the org store, not in the repo. A person who joined an
// org from a fresh clone could not `lore team show` there.
func StoreOnlyRoster(ctx context.Context, opts Options, target store.Source) (*App, bool, error) {
	if insideWorkTree(ctx, opts.RepoDir) && !readWithoutProject(ctx, opts) {
		return nil, false, nil
	}
	one, err := orgStoreNamed(ctx, opts, target)
	if err != nil {
		return nil, false, err
	}
	a, err := storeOnlyApp(ctx, opts, one)
	if err != nil {
		return nil, false, err
	}
	return a, true, nil
}

// storeOnlyApp is an App opened on store one alone (openStoreOnlyOn),
// for the roster commands run outside any repo (StoreOnlyRoster) and the
// roster a command reads beside its own App (rosterApp: the write guard,
// devco D-694). It is opened without the command's audit sink
// (detachedOpts): New would rebind that sink to this App, and once it is
// closed the command's own audit record fails with "the app is closed"
// (W_AUDIT_DEFERRED on every write to another store). A store-only open
// records into its store's machine-local trail and never uses opts.Audit.
func storeOnlyApp(ctx context.Context, opts Options, one attach.Store) (*App, error) {
	a, err := New(detachedOpts(opts))
	if err != nil {
		return nil, err
	}
	if err := a.openStoreOnlyOn(ctx, one, ""); err != nil {
		return nil, err
	}
	return a, nil
}

// openStoreOnlyOn opens a on store one alone (openDetachedHere: no repo
// store, one is the default target; a non-empty here makes one answer for
// the repo store, as a store checkout does). It serves a command that
// writes only there outside any repo: the roster commands and a write
// naming its store with --to (targetoutside.go). An App opened before is
// closed first. Its repo-only state refuses with E_NOT_A_STORE.
// also are attached beside one for reads (the org's company folder above
// a project folder, so its kinds resolve); writes still go to one.
func (a *App) openStoreOnlyOn(ctx context.Context, one attach.Store, here store.Source, also ...attach.Store) error {
	want := &storeOpen{one: one, here: here, also: also, personOnly: a.opts.PersonOnly}
	st := a.stagedOpen(ctx, want) // setaside.go: the lines of a batch share one open per place
	key := ""
	if st == nil && stateReuseOn() { // statepool.go: the read server keeps a store-only open (devco:D-890)
		key = stateKey(a.opts, one, here, also)
	}
	if key != "" {
		st = takeState(key, a.opts.Home, a.opts.RepoDir)
	}
	if st == nil {
		var err error
		st, err = openDetachedHere(ctx, a.opts, &one, here, also...) // a.opts: New filled the defaults (Wall)
		if err != nil {
			return err
		}
		st.poolKey, st.openedAt = key, time.Now()
	}
	st.asked = want
	st.here = here      // "" for the roster: its rows name no project folder
	st.storeOnly = true // its folders are the read's whole scope (lensFolders)
	a.armEngine(st)     // D21 and D-694, as App.state does
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.st != st {
		_ = a.letGoLocked(a.st) // setaside.go: a batch's earlier line, or the batch itself, may hold it
	}
	a.opened, a.st, a.err = true, st, nil
	a.cfgOpened = true
	a.cfgErr = errs.New(errs.NotAStore, "wire: this command needs a repo; outside one only the commands that name their store (--to, --store) or read the setup's org store run").
		WithHint("run it inside a git repository")
	return nil
}

// readWithoutProject reports whether ctx is a run whose full open refuses
// a git repo with no lore project for its folder and no store linking it
// by its remote (open.go: such a repo opens read-only instead): a read
// (WithNoCreate) or a write that may not set a repo up (WithNoSetUp, S-2).
// Either is served by the org store alone: the roster lives there, so
// `lore team invite --setup <admin>` from a fresh clone writes the invite
// and leaves the clone untouched (R-12).
//
// The project is looked for where the open finds it (projectRootOf: the
// nearest .lore/ from the folder up to the work tree top), not at the top
// only. devco:D-1150 (public #53): a project in a subfolder of its repo
// (mono/notes/.lore) was written to, yet with a personal store set up
// every read there counted the repo as having no project and was served
// by the personal store alone ("searched: me", "(no matches)").
func readWithoutProject(ctx context.Context, opts Options) bool {
	if !NoCreate(ctx) {
		return false
	}
	root := projectRootOf(ctx, opts)
	if root == "" || loreFolderAt(root) {
		return false
	}
	return opts.RepoLinkedByRemote == nil || opts.RepoLinkedByRemote(ctx) == ""
}

// projectRootOf is the folder whose .lore/ holds the lore project of a
// command run in opts.RepoDir, found as the repo store's open finds it
// (git.RepoRoot: the nearest folder from RepoDir up to the work tree top
// holding .lore/, else the top; the lore home never counts), "" outside a
// git work tree. Why one rule: a read that looks for the project anywhere
// else than the write that made it misses the project's rows (D-1150).
func projectRootOf(ctx context.Context, opts Options) string {
	if gitTopLevel(ctx, opts.RepoDir) == "" { // the read run's memory: no second git outside a repo
		return ""
	}
	root, err := git.RepoRoot(ctx, opts.RepoDir, opts.Home)
	if err != nil {
		return ""
	}
	return root
}

// insideWorkTree reports whether dir is inside a git work tree. A git that
// cannot run answers false: the store-only open then fails on its own git
// store, so nothing opens on a guess.
func insideWorkTree(ctx context.Context, dir string) bool {
	out, err := gitRun{dir: dir, args: []string{"rev-parse", "--is-inside-work-tree"}}.output(ctx)
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// noPlaceProjectHint is the hint of rosterProject's read refusal at target
// (a store with no project row). devco D-505: a not-here refusal names the
// two ways out a person has from anywhere, --store (read the store's rows
// by name) and --setup (the setup whose stores and folders a place is in).
func noPlaceProjectHint(target store.Source) string {
	return "a write there makes it (lore memory add --to " + string(target) + " --body \"…\"); lore search and lore <kind> list --store " + string(target) + " read its rows without one; lore setup check --setup <name> shows the folders of a setup and the store each one reads"
}
