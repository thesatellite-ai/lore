// Package engine is lore's ONE read and write path (STORE_SERVER_SPEC 3,
// 9.2, layer L4): every surface calls an operation through Run, and every
// operation reads and writes rows through this package's API, which runs, in
// order for each write: validate against the TableDef → reference check
// (DOCS O2) → secret scan with the secrets.on_detect policy → confirm →
// stamp id, HLC, audit fields and _o → store.Backend.Write with Expect →
// on ErrStale re-read, merge field by field and retry once → Cache.Apply →
// audit.
//
// Why one path: the scanner, the policy and the audit log can only be
// trusted if nothing can write around them. Backends decide nothing (spec
// 3); the cache is refreshed from the backend, never written first.
//
// No package-level state: everything is passed to New, so tests, the CLI
// and a later server each build their own Engine.
package engine

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/thesatellite-ai/lore/logic/actorproject"
	"github.com/thesatellite-ai/lore/logic/policy"
	"github.com/thesatellite-ai/lore/logic/scan"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// Attached is one store the engine may read and write.
type Attached struct {
	Name     store.Source
	Backend  store.Backend
	ReadOnly bool // read_only: true in stores.yaml (spec 7.1)
	// WriteRefused, when set, is returned for every write to this store
	// (SOURCE_OF_TRUTH row 7: a second address of a store id; wire sets it).
	WriteRefused error
	// WriteRefusedLifted, when set, lets a write through WriteRefused when
	// it answers true for the write's ctx (RefuseWritesUnless). Why
	// (J-15): a contractor's org folder refuses their writes, but their
	// own roster row (lore actor register) is still theirs to write.
	WriteRefusedLifted func(context.Context) bool
	// Level is the settings level this store's policies, secret_rules and
	// secret_allows rows count at (logic/policy, O1). Empty: the repo
	// store counts at policy.LevelRepo, any other store at
	// policy.LevelStoreRoot (its rows still tighten, never loosen).
	Level policy.Level
	// Client marks a client repo (v0.1.17 routing: internal knowledge must
	// never land in it): Move refuses rows holding secret references into
	// it (BATCH 5), writes no `moves` entry there, projects actor rows (F18)
	// and makes it client-class for F15 (logic/direction). wire sets it for
	// the repo store from Options.RepoIsClient (true when unknown).
	Client bool
	// KeyNamespace is hashed into the natural id of every row created in
	// this store (the store's sto_ id, plus "/<folder>" for a folder
	// target), so the same key in two stores is two rows with two ids.
	// Empty keeps v0.1.17's bytes: the repo store, whose rows must keep
	// converging with v0.1.17 writers of the same repository.
	KeyNamespace string
	// mirror is the cache's row mirror of this store (store.MirrorCache),
	// nil without one; New sets it.
	mirror store.RowMirror
	// Place is the attachment's place id recorded in `_o.moves`
	// (PROVENANCE_DESIGN 5.4, FQ4): "<sto_ id>/<folder prj_ id>" for a
	// store folder, "<sto_ id>" for a store root. Empty: the attached name
	// is recorded (the repo store, test backends).
	Place string
	// ActorAs, when set, maps the writer of a row stored in this store to
	// the actor the row is stamped with: created_by, updated_by, the HLC's
	// actor part and the audit event's actor. Why: in a client repo an
	// agent's work is recorded as its owning person (v0.1.17 D8, Q11: a
	// client never sees an agent id), while every other store keeps the
	// agent's own id. nil stamps the writer as is. It must be idempotent
	// (a mapped id maps to itself) because a row's created_by is mapped
	// again on every later write.
	ActorAs func(ids.ID[ids.Actor]) ids.ID[ids.Actor]
	// AgentsInternal marks a client store (Client) whose org keeps agent
	// details internal (agents.agent_details: internal, the default; D8,
	// AGENT_IDENTITY Q11/F18): no row written into it may hold any agent's
	// actor id. New wraps ActorAs so every actor id of every write, the
	// envelope, the HLC actor, the audit actor and every field at any
	// depth, is projected to the agent's owner (owner_actor_id of its
	// actors row), or to nobody when no owner is known (agentproject.go).
	// Ignored on a store that is not Client. wire sets it.
	AgentsInternal bool
	// Location names where this attachment's rows physically live: the
	// canonical store url with its branch and folder (attach.Open sets it).
	// Two names over one store folder (an org store attached at its linked
	// folder as "northwind" and the same folder reached as
	// "northwind/globex") share one Location, and a lookup by id counts a
	// row found through both once (the first in stores.yaml order), so the
	// same row is never "ambiguous" with itself. Empty: a place of its own
	// (the repo store, a test backend).
	Location string
}

// stampAs applies st.ActorAs to the audit fields and the HLC actor of r
// (see Attached.ActorAs); a store without ActorAs returns r unchanged.
func stampAs(st Attached, r row.Row) row.Row {
	if st.ActorAs == nil {
		return r
	}
	if !r.CreatedBy.IsZero() {
		r.CreatedBy = st.ActorAs(r.CreatedBy)
	}
	if !r.UpdatedBy.IsZero() {
		r.UpdatedBy = st.ActorAs(r.UpdatedBy)
	}
	if !r.HLC.Actor.IsZero() {
		r.HLC.Actor = st.ActorAs(r.HLC.Actor)
	}
	r.Fields = actorFieldsAs(st.ActorAs, r.Fields)
	return r
}

// actorFieldsAs maps every actor id the fields hold through as, at any
// depth (logic/actorproject): a ref or text field (tasks.done_by,
// approved_by, assigned_to_actor_id), every list item (assignees,
// watchers) and every string inside a JSON value (history[].by,
// time_entries[].actor_id/created_by/updated_by, checklist[].done_by,
// claim_log[].actor_id). Why: the envelope is not the only place a
// writer's id lands, and in a client repo every one of them must name the
// agent's owner, never the agent (D8, Q11, P2B-OLD-2). An id as maps to
// the zero id names nobody: the field or item is removed (see
// actorproject.Mapper). The map is copied before the first change, so the
// caller's row is never mutated.
func actorFieldsAs(as func(ids.ID[ids.Actor]) ids.ID[ids.Actor], fields map[string]value.Value) map[string]value.Value {
	return actorproject.Fields(as, fields)
}

// IDSource issues permanent row ids. The default makes UUIDv7 ids (the
// model/ids form); tests inject a fixed sequence.
type IDSource interface {
	NewID(p ids.Prefix) (ids.AnyID, error)
}

// Engine runs operations and their reads and writes. Safe for concurrent
// use: it holds no mutable state of its own beyond the clock, which locks.
type Engine struct {
	// readers, when positive, is how many sources RefreshAll reads at once
	// (a test's setting; refreshReaders picks it from the cores otherwise)
	readers int
	// procs, when set, is the cores refreshReaders counts with (a test's
	// setting; runtime.GOMAXPROCS otherwise)
	procs func() int
	// guard is the role check every write passes (writeguard.go).
	guard WriteGuard
	// agentOf resolves the writing agent when the caller does not say
	// (SetAgentSource, agentnowrite.go; devco D-869).
	agentOf AgentSource
	// repoFormatOld is set when the repo is still on the lore 0.1.17
	// format (WithRepoFormatOld): it is read, never written, so an
	// E_AMBIGUOUS_ID hint there names lore migrate run (devco:D-749).
	repoFormatOld bool
	// writesRefused, when set, is what every write of this engine answers
	// (WithWritesRefused: a git hook's read-only open, devco:D-1173)
	writesRefused error
	// open is every stage (Staging) this engine writes into and that is
	// not committed or discarded yet, so a lookup that has no context
	// (ActorAs: agentOwner) still sees an actor row the running write
	// staged (G-ENGINE-6).
	openMu sync.Mutex
	open   map[*stage]bool
	// settingsMemo holds the settings rows (policies, secret rules) read
	// while a stage is open (settings.go settingsRowsMemo): every staged
	// edit of a bulk write checks the policy, and reading every row of
	// every store for each one made a 1,000-row merge quadratic. Guarded
	// by openMu; dropped when no stage is open and on every direct write.
	settingsMemo map[row.Table][]policy.Leveled[row.Row]

	stores map[store.Source]Attached
	order  []store.Source // stores.yaml order: precedence for lookups
	target store.Source   // default write target
	// repoAlias answers for the repo store when none is attached
	// (WithRepoAlias): a command run inside a store's folder.
	repoAlias store.Source
	// aliases are other names of attached stores (WithStoreAlias): an org
	// store's short name from lore-org.yaml answers for the name it is
	// attached under here (devco T-5).
	aliases map[store.Source]store.Source
	cache   store.Cache
	// unbuilt are the caches a refresh under WithoutCacheBuild left
	// unbuilt (refresh_nobuild.go)
	unbuilt   unbuiltCaches
	reg       *schema.Registry
	scanner   scan.Scanner
	settings  Settings
	clock     *hlc.Clock
	wall      func() time.Time
	ids       IDSource
	actor     ids.ID[ids.Actor]
	audit     AuditSink
	confirmer Confirmer
	prov      Provenance // nil: _o is {cmd, store}, no _w (WithProvenance)
	redact    RedactHook // nil: no write-time unstored task (WithRedactHook, D21)
	// machinePolicy are this machine's stricter local policy values
	// (WithMachinePolicy, FQ11); storeSettings resolves them with the rows.
	machinePolicy []policy.Entry
	// notice prints a one-line note for the person (WithNotice); nil
	// prints nothing. unknownSaid keeps each ignored policy key to one
	// note per process (devco:V-16).
	notice      func(string)
	unknownMu   sync.Mutex
	unknownSaid map[policy.Key]bool
	// machine: the machine store (store.SourceMachine) is attached in
	// stores but kept out of order (WithMachineStore, P3-LOCAL-1).
	machine bool
	// written is set by the first write (refuseNeverClient); RebindActor
	// refuses after it (TEAM_PROFILES 6.3).
	written writeMark
	// readMask is the read-side secret masking state (readmask.go,
	// devco:R-14), made on first use.
	readMaskOnce sync.Once
	readMask     *readMasks
	readScanner  scan.Scanner // nil: reads are not masked (WithReadScanner)
	// identity answers for a ref whose target's identity is held outside
	// the rows (SetIdentityHolder, D-736); nil: none.
	identity IdentityHolder
}

// Option configures New.
type Option func(*Engine) error

// WithStore attaches a store. Names must be snake_case and unique; the
// repo's own store is store.SourceRepo.
func WithStore(a Attached) Option {
	return func(e *Engine) error {
		if !validStoreName(string(a.Name)) || a.Backend == nil {
			return errs.New(errs.ConfigInvalid, "a store needs a snake_case name (or <name>/<folder>) and a backend")
		}
		if _, dup := e.stores[a.Name]; dup {
			return errs.New(errs.ConfigInvalid, "store "+string(a.Name)+" attached twice")
		}
		e.stores[a.Name] = a
		e.order = append(e.order, a.Name)
		return nil
	}
}

// storeRootFolder is the folder name of a store's root (rowfs.FolderRoot):
// `<store>/.` is the root of a store attached elsewhere at a folder.
const storeRootFolder = "."

// validStoreName accepts an attached store name `<snake>`, `<snake>/.`
// (the store root) or `<snake>/<folder>` (STORE TARGETS: `--to agency/org` is the company
// folder of store agency). A folder target is attached under exactly the
// name the person types, so --to needs no second parser. Folder segments
// must be non-empty, never "." or "..", and use only lower-case letters,
// digits, '_' and '-' (no backslash, no path tricks).
func validStoreName(n string) bool {
	base, rest, hasFolder := strings.Cut(n, "/")
	if !row.ValidName(base) && !validOrgName(base) {
		return false
	}
	if !hasFolder || rest == storeRootFolder {
		return true
	}
	for seg := range strings.SplitSeq(rest, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
		for _, c := range seg {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' && c != '-' {
				return false
			}
		}
	}
	return true
}

// maxOrgNameLen is the longest org entry name (lorecfg's maxNameLen).
const maxOrgNameLen = 64

// validOrgName accepts an org entry name of ~/.lore/config.yaml: lower-case
// letters, digits, '.' and '-', starting with a letter or digit (the
// grammar lorecfg validates the entry with). The stores of an org entry
// are attached under the entry's own name (`--to agency-stag`), so the
// engine must accept that grammar beside snake_case store names; forcing
// it through the store-name rule refused every open of an org named with
// a dash (BUG-T2). Store names are never SQL identifiers or file paths
// (the cache lens uses s_<n> schema names), so the wider grammar is safe;
// stores.yaml entries stay snake_case (engine/attach).
func validOrgName(n string) bool {
	if n == "" || len(n) > maxOrgNameLen {
		return false
	}
	for i, c := range n {
		alnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !alnum && (i == 0 || (c != '.' && c != '-')) {
			return false
		}
	}
	return true
}

// WithDefaultTarget names the store a write goes to when the operation names
// none (CONFIG_GUIDE default target rules are applied by the caller). The
// default is store.SourceRepo when attached, else the first store.
func WithDefaultTarget(name store.Source) Option {
	return func(e *Engine) error { e.target = name; return nil }
}

// WithRepoAlias makes an operation that names the repo store work on
// name instead, for an engine with no repo store: a command run inside a
// lore store's checkout (wire storehere.go), where the store folder it
// runs in takes the repo's place (its default list, its project, its
// default write target).
func WithRepoAlias(name store.Source) Option {
	return func(e *Engine) error { e.repoAlias = name; return nil }
}

// WithStoreAlias makes alias name the attached store name wherever an
// operation names a store (--to, --from). Why (devco T-5): an org store is
// attached under its org's name ("agency", "agency/org") in a linked repo,
// so the name its admin gave it (`lore store init --name clientco`,
// lore-org.yaml `name:`) answered E_NOT_FOUND there. An alias never hides
// a store attached under that very name.
func WithStoreAlias(alias, name store.Source) Option {
	return func(e *Engine) error {
		if e.aliases == nil {
			e.aliases = map[store.Source]store.Source{}
		}
		e.aliases[alias] = name
		return nil
	}
}

// StoreName is name, or the attached store an alias names (WithStoreAlias)
// when no store is attached under name itself.
func (e *Engine) StoreName(name store.Source) store.Source {
	if _, ok := e.stores[name]; ok {
		return name
	}
	if to, has := e.aliases[name]; has {
		return to
	}
	return name
}

// WithRepoFormatOld marks the repo as still on the lore 0.1.17 format
// (wire D13): its rows are read, writes are refused, so the commands an
// E_AMBIGUOUS_ID hint names elsewhere (row move, lore fix) cannot run
// there and the hint names lore migrate run instead (devco:D-749).
func WithRepoFormatOld() Option { return func(e *Engine) error { e.repoFormatOld = true; return nil } }

// WithCache sets the cache port (required).
func WithCache(c store.Cache) Option { return func(e *Engine) error { e.cache = c; return nil } }

// WithRegistry sets the table definitions (required).
func WithRegistry(r *schema.Registry) Option { return func(e *Engine) error { e.reg = r; return nil } }

// WithScanner sets the secret scanner (required). A scanner that also
// implements scan.Reporter has its degraded scans turned into warnings.
func WithScanner(s scan.Scanner) Option { return func(e *Engine) error { e.scanner = s; return nil } }

// WithSettings sets where policy rows, secret rule states and allow entries
// come from. Without it they are the policies, secret_rules and
// secret_allows rows of every attached store, each at its store's level
// (storeSettings); with no such rows the built-in defaults apply
// (secrets.on_detect: ask).
func WithSettings(s Settings) Option { return func(e *Engine) error { e.settings = s; return nil } }

// WithMachinePolicy adds this machine's local policy values (CONFIG_GUIDE
// 5.4, FQ11: ~/.lore/config.yaml `policies:`) to every resolution of the
// default storeSettings, at policy.LevelMachine. Stricter wins (OQ24) and
// a machine value never replaces a default with a looser one
// (policy.Resolve), so it can only tighten.
func WithMachinePolicy(entries []policy.Entry) Option {
	return func(e *Engine) error { e.machinePolicy = entries; return nil }
}

// WithNotice sets where the engine's one-line notes for the person go
// (stderr in the CLI). Today: a policy row whose key this build does not
// know, ignored (devco:V-16). nil (the default) prints nothing.
func WithNotice(f func(string)) Option { return func(e *Engine) error { e.notice = f; return nil } }

// WithActor sets the actor every write is stamped with (required).
func WithActor(a ids.ID[ids.Actor]) Option { return func(e *Engine) error { e.actor = a; return nil } }

// WithWall sets the wall clock (default time.Now); the HLC clock reads it.
func WithWall(wall func() time.Time) Option {
	return func(e *Engine) error { e.wall = wall; return nil }
}

// WithIDs sets the id source (default: fresh UUIDv7 ids).
func WithIDs(s IDSource) Option { return func(e *Engine) error { e.ids = s; return nil } }

// WithAudit sets the audit sink (required): every write is recorded.
func WithAudit(s AuditSink) Option { return func(e *Engine) error { e.audit = s; return nil } }

// WithConfirmer lets an interactive caller answer questions (a terminal
// prompt). Without it every question is E_NEEDS_CONFIRM unless the caller
// passed yes.
func WithConfirmer(c Confirmer) Option { return func(e *Engine) error { e.confirmer = c; return nil } }

// New builds an Engine. Cache, registry, scanner, actor, audit sink and at
// least one store are required; a missing one is E_CONFIG_INVALID listing
// them all, so a wiring mistake fails at startup.
func New(opts ...Option) (*Engine, error) {
	e := &Engine{stores: map[store.Source]Attached{}, wall: time.Now, ids: uuidIDs{}}
	for _, o := range opts {
		if err := o(e); err != nil {
			return nil, err
		}
	}
	var missing []string
	for _, m := range []struct {
		name string
		ok   bool
	}{
		{"cache", e.cache != nil}, {"registry", e.reg != nil}, {"scanner", e.scanner != nil},
		{"actor", !e.actor.IsZero()}, {"audit sink", e.audit != nil}, {"a store", len(e.stores) > 0},
		{"wall clock", e.wall != nil}, {"id source", e.ids != nil},
	} {
		if !m.ok {
			missing = append(missing, m.name)
		}
	}
	if len(missing) > 0 {
		return nil, errs.New(errs.ConfigInvalid, "missing "+strings.Join(missing, ", "))
	}
	if mc, ok := e.cache.(store.MirrorCache); ok {
		for name, a := range e.stores {
			a.mirror = mc.Mirror(name) // perf3: warm reads take unchanged rows from it
			e.stores[name] = a
		}
	}
	if e.target == "" {
		e.target = e.order[0]
		if slices.Contains(e.order, store.SourceRepo) {
			e.target = store.SourceRepo
		}
	}
	if _, ok := e.stores[e.target]; !ok {
		return nil, errs.New(errs.ConfigInvalid, "default target "+string(e.target)+" is not attached")
	}
	if e.settings == nil {
		e.settings = storeSettings{e: e}
	}
	e.projectClientAgents()                 // P2B-OLD-2: agent ids never reach a client store
	e.audit = redactSink(e.audit, e.redact) // D21: the hook runs after the audit record
	e.clock = hlc.NewClock(e.actor, e.wall)
	return e, nil
}

// Stores lists the attached store names in precedence order.
func (e *Engine) Stores() []store.Source { return slices.Clone(e.order) }

// LocationOf is where the attached store name's rows physically live
// (Attached.Location); "" for an unknown name or a place of its own. The
// by-id folder search (wire, devco:D-923) skips the folder of the store
// whose tombstone it is looking past: that folder was read already.
func (e *Engine) LocationOf(name store.Source) string {
	at, err := e.attached(name)
	if err != nil {
		return ""
	}
	return at.Location
}

// AnswersRepo reports whether a store answers for the repo store (one
// attached as repo, or the alias a store-only open names for it). A
// store-only open run under a setup from a plain folder has neither
// (devco D-631): there is no "this repo's project" to ask for.
func (e *Engine) AnswersRepo() bool {
	_, err := e.attached(store.SourceRepo)
	return err == nil
}

// IsClient reports whether the attached store name is a client repo
// (Attached.Client); false for an unknown name.
func (e *Engine) IsClient(name store.Source) bool { return e.stores[name].Client }

// Registry returns the table definitions the engine validates against.
func (e *Engine) Registry() *schema.Registry { return e.reg }

// Settings is where the engine reads the settings rows that govern a write
// to one store, resolved over every level the repo sees (logic/policy).
// Each read takes the command's ctx: reading the rows reads the stores.
type Settings interface {
	// Policy returns the effective policy and secret rule states for a
	// write to target.
	Policy(ctx context.Context, target store.Source) (policy.Set, policy.Rules, error)
	// Allows returns the "not a secret" entries that apply to target.
	Allows(ctx context.Context, target store.Source) ([]scan.Allow, error)
}

// uuidIDs is the default IDSource.
type uuidIDs struct{}

// idSep joins the prefix and the 32 hex digits of an id.
const idSep = "_"

// NewID implements IDSource.
func (uuidIDs) NewID(p ids.Prefix) (ids.AnyID, error) {
	u, err := uuid.NewV7()
	if err != nil {
		return ids.AnyID{}, errs.Wrap(errs.Internal, "no random source for a new id", err)
	}
	return ids.ParseAny(string(p) + idSep + strings.ReplaceAll(u.String(), "-", ""))
}

// attached returns the named store.
func (e *Engine) attached(name store.Source) (Attached, error) {
	a, ok := e.stores[name]
	if !ok && name == store.SourceRepo && e.repoAlias != "" {
		a, ok = e.stores[e.repoAlias]
	}

	if !ok {
		return Attached{}, errs.New(errs.NotFound, "no store named "+string(name)+" is attached").
			WithHint("run `lore store list` to see the stores this repo attaches")
	}
	return a, nil
}

// CheckWritable is nil when a write to the store named name may go
// through here, else the refusal the write would get (unknown, read-only,
// or refused like an own repo linked to a store folder). An operation that
// asks before it writes checks it first, so it never asks a question and
// prints a --yes command for a write that is then refused (devco D-603).
func (e *Engine) CheckWritable(ctx context.Context, name store.Source) error {
	_, err := e.writable(ctx, e.StoreName(name))
	return err
}

// writable returns the named store when a write may go to it (spec 9.2
// permission, 0.1.18: attached and not read_only).
func (e *Engine) writable(ctx context.Context, name store.Source) (Attached, error) {
	if err := e.refuseAllWrites(ctx); err != nil {
		return Attached{}, err // a read-only open (WithWritesRefused)
	}
	a, err := e.attached(name)
	if err != nil {
		return Attached{}, err
	}
	if a.ReadOnly {
		return Attached{}, errs.Wrap(errs.StoreReadOnly, "store "+string(name)+" is attached read-only", store.ErrReadOnly).
			WithHint("write to another store with --to")
	}
	if a.WriteRefused != nil && (a.WriteRefusedLifted == nil || !a.WriteRefusedLifted(ctx)) {
		return Attached{}, a.WriteRefused
	}
	return a, nil
}

// tableDef returns the definition of a table rows may be written to.
func (e *Engine) tableDef(t row.Table) (schema.TableDef, error) {
	def, ok := e.reg.Table(t)
	if !ok {
		return schema.TableDef{}, errs.New(errs.NotFound, "no table "+string(t))
	}
	if !def.Synced {
		return schema.TableDef{}, errs.New(errs.InvalidInput, ""+string(t)+" is a cache projection, not stored rows")
	}
	if !def.Kind.IsZero() {
		// Kind rows live in `resources` with their fields in one json field;
		// the resource noun (phase 2) maps them. Refused loudly until then.
		return schema.TableDef{}, errs.New(errs.NotImplemented, "write resources of kind "+string(t)+" through the resources table")
	}
	return def, nil
}
