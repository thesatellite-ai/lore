// Package coord defines the team coordination operations (layer L5,
// TASK_SYSTEM_DESIGN 3.3, CLI_REFERENCE 2.11 and RES 3.17): the claim verbs
// of `lore task` (claim, heartbeat, merged, next, note, reassign, release,
// revoke), `lore hold claim|release`, `lore gate request|approve`, `lore
// inbox` and `lore mission status`.
//
//	surface (CLI, lore api) ─► registry ─► engine.Run ─► run ─► Env.Coordinator ─► Host (signals ref, roster, store links)
//
// PASS3 ONE-PATH: each verb is an operation here, so the CLI, REST and the
// generated docs come from one definition. The signals machinery is still
// the host's (P3-COORD-1); without a host Coordinator the operations answer
// E_UNSUPPORTED instead of guessing.
package coord

import (
	"context"
	"slices"
	"strings"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/ops/internal/lookup"
	"github.com/thesatellite-ai/lore/ops/internal/work"
)

// Nouns of the operations defined only here (task and mission belong to
// ops/task and ops/mission; their names are repeated so this package does
// not import those).
const (
	NounTask    = "task"
	NounMission = "mission"
	NounHold    = "hold"
	NounGate    = "gate"
	NounInbox   = "inbox"
)

// Operation names.
const (
	OpTaskClaim     = "task.claim"
	OpTaskHeartbeat = "task.heartbeat"
	OpTaskMerged    = "task.merged"
	OpTaskNext      = "task.next"
	OpTaskNote      = "task.note"
	OpTaskReassign  = "task.reassign"
	OpTaskRelease   = "task.release"
	OpTaskRevoke    = "task.revoke"
	OpHoldClaim     = "hold.claim"
	OpHoldRelease   = "hold.release"
	OpGateRequest   = "gate.request"
	OpGateApprove   = "gate.approve"
	// OpInbox is `lore inbox show`; hosts mount the bare `lore inbox` as its
	// shortcut (CLI_REFERENCE 2.11 spells it without a verb).
	OpInbox         = "inbox.show"
	OpMissionStatus = "mission.status"
	// InboxVerb is OpInbox's verb, for the host's bare-noun shortcut.
	InboxVerb = "show"
)

// SignalsOnly reports whether an operation writes only the signals ref
// (claims, leases, holds), never a row the machine profile should follow:
// the host skips the after-write profile refresh for these.
func SignalsOnly(name string) bool {
	switch name {
	case OpTaskClaim, OpTaskHeartbeat, OpTaskRelease, OpTaskRevoke, OpHoldClaim, OpHoldRelease, OpInbox, OpMissionStatus:
		return true
	}
	return false
}

// Env is what the coordination operations need; *wire.App implements it.
type Env interface {
	// Coordinator returns the host's coordination machinery; ok is false
	// on a host without one (the standalone binary until the signals
	// packages are ported, P3-COORD-1).
	Coordinator(ctx context.Context) (h Host, ok bool)
}

// Ops returns every coordination operation bound to env.
func Ops(env Env) []op.Entry {
	o := ops{env: env}
	claimErrs := []errs.Code{errs.InvalidInput, errs.InvalidID, errs.NotFound, errs.Unsupported, errs.Offline, errs.Contended,
		errs.LostClaim, errs.Cancelled, errs.Reassigned, errs.AmbiguousID, errs.StoreUnreachable, errs.Internal}
	// A write can also be refused by a fixed rule or the data's state
	// (E_REFUSED, B-ERRS-4): an agent doing a human override, the WIP
	// limit, a poisoned task, a task that is not open, a second hold by
	// the same actor.
	write := op.Spec{Permission: op.PermWrite, Access: op.AccessWrite, Errors: append(append([]errs.Code(nil), claimErrs...), errs.Refused)}
	read := op.Spec{Permission: op.PermRead, Access: op.AccessRead, Errors: claimErrs}
	return []op.Entry{
		op.Define(with(write, OpTaskClaim, "Claim a task (or coordinate a mission) on the signals ref, with a lease",
			op.Example{Title: "claim with owned paths", CLI: "lore task claim --id tsk_<id> --owns src/routes/invite/", Want: "claimed"}), o.claim),
		op.Define(with(write, OpTaskHeartbeat, "Renew your claim's lease (alive, not progress); no --push: it renews only what your pushed claim published, on the same remote",
			op.Example{Title: "renew one claim", CLI: "lore task heartbeat --id tsk_<id>", Want: "renewed"}), o.heartbeat),
		op.Define(with(write, OpTaskMerged, "Record that a done task's work reached the default branch",
			op.Example{Title: "mark merged", CLI: "lore task merged --id tsk_<id>", Want: "merged"}), o.merged),
		op.Define(with(write, OpTaskNext, "Show the next ready task and why it is next (resume-first, leaves only, dependencies, gates, urgency); --claim takes it",
			op.Example{Title: "see what is next (writes nothing)", CLI: "lore task next --mission msn_<id> --why", Want: "nothing written"}), o.next),
		// mayAsk (devco:S-7): the note text is scanned for secrets, and the
		// refusal names --secret-ref / --secret-unstored / --not-a-secret,
		// so task note takes them as memory add does.
		op.Define(mayAsk(withErrs(with(write, OpTaskNote, "Record a progress note on a task (a live row; your next `lore sync` or `git push` sends it)",
			op.Example{Title: "a checkpoint note", CLI: `lore task note --id tsk_<id> --text "route + loader done, form next"`, Want: "note"}), errs.NeedsConfirm, errs.SecretDetected)), o.note),
		op.Define(mayAsk(withErrs(with(write, OpTaskReassign, "Assign a task to someone else, dropping any claim (human override); --from reassigns every open task of a person as one batch",
			op.Example{Title: "offboarding", CLI: "lore task reassign --from @bob --assign @alice --yes", Want: "batch"}), errs.NeedsConfirm)), o.reassign),
		op.Define(with(write, OpTaskRelease, "Give back a claim you hold; no --push: it pushes only to clear what your pushed claim published (a claim never pushed is on no remote, and nothing is pushed)",
			op.Example{Title: "release", CLI: "lore task release --id tsk_<id>", Want: "released"}), o.release),
		op.Define(with(write, OpTaskRevoke, "Drop the current claim on a task (human override; the holder is fenced out)",
			op.Example{Title: "revoke", CLI: "lore task revoke --id tsk_<id>", Want: "revoked"}), o.revoke),
		op.Define(withErrs(with(write, OpHoldClaim, "Hold a resource exclusively (same lease, token and renew as a task claim)",
			op.Example{Title: "hold a test suite", CLI: "lore hold claim --name full-suite --ttl 30m", Want: "holding"}), errs.NotImplemented), o.holdClaim),
		op.Define(with(write, OpHoldRelease, "Release a resource you hold; no --push: it pushes only to clear what your pushed hold published (a hold never pushed is on no remote, and nothing is pushed)",
			op.Example{Title: "release a hold", CLI: "lore hold release --name full-suite", Want: "released"}), o.holdRelease),
		op.Define(with(write, OpGateRequest, "Put a gate on a task (agents stop at it until a person approves)",
			op.Example{Title: "request a gate", CLI: "lore gate request --id tsk_<id>", Want: "gate requested"}), o.gateRequest),
		op.Define(with(write, OpGateApprove, "Approve a gate (a person on the roster, from the identity file, never an agent)",
			op.Example{Title: "approve", CLI: "lore gate approve --id tsk_<id>", Want: "approved"}), o.gateApprove),
		op.Define(with(read, OpInbox, "What needs you: assignments, handoffs, gates, expired claims, blocked tasks, findings",
			op.Example{Title: "recent items", CLI: "lore inbox --since 2h", Want: ""}), o.inbox).Gathers(gatherInbox),
		op.Define(with(read, OpMissionStatus, "The whole mission at a glance: ready / waiting / gated / claimed / expired / blocked / done",
			op.Example{Title: "as JSON", CLI: "lore mission status --id msn_<id> --json", Want: `"counts"`}), o.missionStatus),
	}
}

// with is base named name, with its summary and one example.
func with(base op.Spec, name, summary string, ex op.Example) op.Spec {
	base.Name, base.Summary, base.Examples = name, summary, []op.Example{ex}
	base.Errors = append([]errs.Code(nil), base.Errors...)
	return base
}

// withErrs adds codes to s's error list (s.Errors is already a copy).
func withErrs(s op.Spec, codes ...errs.Code) op.Spec {
	s.Errors = append(s.Errors, codes...)
	return s
}

// mayAsk lets the operation answer E_NEEDS_CONFIRM itself after counting
// its rows (XQ2: reassign --from previews above batch.preview_rows), so the
// CLI prompts a terminal and re-runs with yes.
func mayAsk(s op.Spec) op.Spec {
	s.Confirm = op.ConfirmRule{MayAsk: true}
	return s
}

// Values of hold claim --on (CLI_REFERENCE 3.3, XQ6).
const (
	holdOnProject = "project"
	holdOnMachine = "machine"
)

// ops binds the run functions to one Env.
type ops struct{ env Env }

// host returns the Coordinator, or E_UNSUPPORTED naming the command.
func (o ops) host(ctx context.Context, name string) (Host, error) {
	h, ok := o.env.Coordinator(ctx)
	if !ok || h == nil {
		return nil, Unsupported(name)
	}
	return h, nil
}

// Unsupported is the refusal of operation name on a host without the
// coordination machinery it needs (the standalone binary's host answers
// it for every verb it cannot run from the core alone, P3-COORD-3).
func Unsupported(name string) *errs.Error {
	return errs.New(errs.Unsupported, "lore "+spaced(name)+" needs the team coordination machinery (the signals ref), which this binary does not have yet").
		WithHint("run it with the release binary")
}

// spaced turns an operation name into its CLI words.
func spaced(name string) string {
	out := []byte(name)
	for i, c := range out {
		if c == '.' || c == '_' {
			out[i] = ' '
		}
	}
	return string(out)
}

func (o ops) claim(ctx context.Context, in ClaimIn) (Report, error) {
	if err := checkID(in.ID, ids.PrefixTask, ids.PrefixMission); err != nil {
		return Report{}, err
	}
	h, err := o.host(ctx, OpTaskClaim)
	if err != nil {
		return Report{}, err
	}
	return h.TaskClaim(ctx, in)
}

func (o ops) heartbeat(ctx context.Context, in HeartbeatIn) (Report, error) {
	if in.ID != "" {
		if err := checkID(in.ID, ids.PrefixTask); err != nil {
			return Report{}, err
		}
	}
	h, err := o.host(ctx, OpTaskHeartbeat)
	if err != nil {
		return Report{}, err
	}
	return h.TaskHeartbeat(ctx, in)
}

func (o ops) merged(ctx context.Context, in MergedIn) (Report, error) {
	if err := checkID(in.ID, ids.PrefixTask); err != nil {
		return Report{}, err
	}
	h, err := o.host(ctx, OpTaskMerged)
	if err != nil {
		return Report{}, err
	}
	return h.TaskMerged(ctx, in)
}

func (o ops) next(ctx context.Context, in NextIn) (NextOut, error) {
	h, err := o.host(ctx, OpTaskNext)
	if err != nil {
		return NextOut{}, err
	}
	out, err := h.TaskNext(ctx, in)
	// ready and waiting are arrays in the published shape (openapi.json):
	// a claim that ranked nothing prints [], never null, whatever the host.
	if out.Ready == nil {
		out.Ready = []Ranked{}
	}
	if out.Waiting == nil {
		out.Waiting = []Waiting{}
	}
	return out, err
}

func (o ops) note(ctx context.Context, in NoteIn) (Report, error) {
	h, err := o.host(ctx, OpTaskNote)
	if err != nil {
		return Report{}, err
	}
	return h.TaskNote(ctx, in)
}

func (o ops) release(ctx context.Context, in ReleaseIn) (Report, error) {
	if err := checkID(in.ID, ids.PrefixTask); err != nil {
		return Report{}, err
	}
	h, err := o.host(ctx, OpTaskRelease)
	if err != nil {
		return Report{}, err
	}
	return h.TaskRelease(ctx, in)
}

func (o ops) revoke(ctx context.Context, in RevokeIn) (Report, error) {
	if err := checkID(in.ID, ids.PrefixTask); err != nil {
		return Report{}, err
	}
	h, err := o.host(ctx, OpTaskRevoke)
	if err != nil {
		return Report{}, err
	}
	return h.TaskRevoke(ctx, in)
}

func (o ops) holdClaim(ctx context.Context, in HoldClaimIn) (Report, error) {
	// CLI_REFERENCE 3.3: --on machine is not built in 0.1.18 (it needs the
	// machine-local store attached in wire, phase C; PASS3-A, P3-RES-3), on
	// every binary, before the host is asked; any other value is a typo.
	switch in.On {
	case "", holdOnProject:
	case holdOnMachine:
		return Report{}, errs.New(errs.NotImplemented, "lore hold claim --on machine is not built yet").
			WithHint("run the command under your machine's own lock tool (for example flock) instead")
	default:
		return Report{}, errs.New(errs.InvalidInput, "lore hold claim --on "+in.On+": use project or machine")
	}
	h, err := o.host(ctx, OpHoldClaim)
	if err != nil {
		return Report{}, err
	}
	return h.HoldClaim(ctx, in)
}

func (o ops) holdRelease(ctx context.Context, in HoldReleaseIn) (Report, error) {
	h, err := o.host(ctx, OpHoldRelease)
	if err != nil {
		return Report{}, err
	}
	return h.HoldRelease(ctx, in)
}

func (o ops) gateRequest(ctx context.Context, in GateIn) (Report, error) {
	if err := checkID(in.ID, ids.PrefixTask); err != nil {
		return Report{}, err
	}
	h, err := o.host(ctx, OpGateRequest)
	if err != nil {
		return Report{}, err
	}
	return h.GateRequest(ctx, in)
}

func (o ops) gateApprove(ctx context.Context, in GateIn) (Report, error) {
	if err := checkID(in.ID, ids.PrefixTask); err != nil {
		return Report{}, err
	}
	h, err := o.host(ctx, OpGateApprove)
	if err != nil {
		return Report{}, err
	}
	return h.GateApprove(ctx, in)
}

func (o ops) inbox(ctx context.Context, in InboxIn) (InboxOut, error) {
	h, err := o.host(ctx, OpInbox)
	if err != nil {
		return InboxOut{}, err
	}
	return h.Inbox(ctx, in)
}

func (o ops) missionStatus(ctx context.Context, in MissionStatusIn) (MissionStatusOut, error) {
	h, err := o.host(ctx, OpMissionStatus)
	if err != nil {
		return MissionStatusOut{}, err
	}
	return h.MissionStatus(ctx, in)
}

// checkID refuses, before the host is asked (and so before any network
// round trip), a value that cannot be an id of one of the kinds the
// operation takes: a typo is E_INVALID_ID offline as online, never
// E_OFFLINE or a not-found from the signals ref (ops/internal/lookup).
func checkID(raw string, kinds ...ids.Prefix) error {
	id, err := ids.ParseAny(strings.TrimSpace(raw))
	if err == nil && slices.Contains(kinds, id.Prefix()) {
		return nil
	}
	want := make([]string, len(kinds))
	for i, k := range kinds {
		want[i] = string(k) + "_…"
	}
	return lookup.BadID("coordination: "+work.Quote(raw)+" is not a "+strings.Join(want, " or ")+" id", err)
}

// gatherInbox merges the per-place answers of `lore inbox --everywhere`
// (devco:D-1070): every place's items in place order, each naming its
// place.
func gatherInbox(parts []op.Placed[InboxOut]) InboxOut {
	out := InboxOut{Data: []InboxItem{}}
	for _, p := range parts {
		if out.Kind == "" {
			out.SchemaVersion, out.Kind = p.Out.SchemaVersion, p.Out.Kind
		}
		for _, it := range p.Out.Data {
			if it.Place == "" {
				it.Place = p.Place
			}
			out.Data = append(out.Data, it)
		}
	}
	out.Count = len(out.Data)
	return out
}
