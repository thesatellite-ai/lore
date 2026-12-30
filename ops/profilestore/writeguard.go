package profilestore

// writeguard.go — the owner's role rule as the one check of every row
// write (engine.WriteGuard; devco D-694, D-697, owner use pass 5). In an
// org store:
//
//	change of …                                   member   admin
//	a policy of company ground (every key,
//	  branch share/isolate and their undo)         refused  ok
//	a company must rule / critical-high hotfix
//	  (any field, delete, move, archive, pin)      only in the folder of a team they are on
//	a new rule/hotfix/memory/decision, or one
//	  raised to must, in a company folder          only in the folder of a team they are on
//	(the org folder and the store root are no team's folder: an admin's)
//	a team (create, edit, rename, remove, who
//	  is on it)                                    refused  ok
//	any other row, the repo, the personal store    ok       ok
//
// Teams are an admin's change because they are the member's add right:
// a member who could put themselves on @web could then add rules in
// acme/web, and the rule above would be only as strong as the team
// commands (devco D-694 rule gap). The one member change of a team the
// guard lets through is a person taking up their own invite: they add
// only themselves to a team the invite names (WithInviteJoin), as the
// store's authority lets it through at sync.
//
// The command's own check may name the refusal first (what only an admin
// does, the line the admin runs: WithAsk); the guard answers every write
// no command check saw, with the same wording.

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// askKey carries the refusal wording of the running command (WithAsk).
type askKey struct{}

// ask is what only an admin does and the exact line an admin runs.
type ask struct{ does, line string }

// WithAsk is ctx of a command that knows its refusal wording: does is what
// only an admin does ("change a policy of a company folder …"), line the
// exact command an admin runs, with the full --to <org>/<folder> (devco
// D-697). The write guard prints them when it refuses.
func WithAsk(ctx context.Context, does, line string) context.Context {
	return context.WithValue(ctx, askKey{}, ask{does: does, line: line})
}

func askOf(ctx context.Context) (ask, bool) {
	a, ok := ctx.Value(askKey{}).(ask)
	return a, ok
}

// Change kinds the guard tells apart (Classify).
const (
	// ChangeFree is a change every member makes.
	ChangeFree = "free"
	// ChangePolicy writes a policy of the place.
	ChangePolicy = "policy"
	// ChangePinned changes a company pinned row (any field, delete, move):
	// a member does it in the folder of a team they are on (devco D-1039).
	ChangePinned = "pinned"
	// ChangeAdd adds a row (or raises one to pinned): a member does it in
	// a folder of a team they are on.
	ChangeAdd = "add"
	// ChangeTeam writes a team row (any field, a new team, a removal).
	ChangeTeam = "team"
)

// joinKey carries the invite a person is taking up (WithInviteJoin).
type joinKey struct{}

// inviteJoin is the joining actor and the team handles their invite names.
type inviteJoin struct {
	actor string
	teams []string
}

// WithInviteJoin is ctx of an invite being taken up: actor (the joiner's
// act_ id) may add themselves, and nobody else, to the teams the invite
// names (handles without "@"). Only the join writer sets it; an admin
// made the invite, so the join is the admin's change carried out.
func WithInviteJoin(ctx context.Context, actor string, teams []string) context.Context {
	return context.WithValue(ctx, joinKey{}, inviteJoin{actor: actor, teams: teams})
}

// TakesUpInvite reports whether ctx is of actor (an act_ id) taking up an
// invite (WithInviteJoin). Why exported: the refusal of a person marked as
// left (wire/leftgate.go) lets exactly that write through, so an admin's
// new invite brings them back (devco:D-1187).
func TakesUpInvite(ctx context.Context, actor string) bool {
	j, ok := ctx.Value(joinKey{}).(inviteJoin)
	return ok && actor != "" && j.actor == actor
}

// joinsOwnInvite reports whether w only adds the joiner of ctx's invite
// to a team that invite names, every other field unchanged.
func joinsOwnInvite(ctx context.Context, w engine.GuardedWrite) bool {
	j, ok := ctx.Value(joinKey{}).(inviteJoin)
	if !ok || j.actor == "" || w.Before == nil || w.After.Deleted || w.After.Table != schema.TableTeams {
		return false
	}
	if !slices.Contains(j.teams, strings.TrimPrefix(fieldText(*w.Before, "handle"), "@")) {
		return false
	}
	for _, f := range []map[string]value.Value{w.After.Fields, w.Before.Fields} {
		for k := range f {
			if k != schema.FieldTeamMembers && fieldText(w.After, k) != fieldText(*w.Before, k) {
				return false
			}
		}
	}
	before := memberIDs(*w.Before)
	after := memberIDs(w.After)
	for _, m := range before {
		if !slices.Contains(after, m) {
			return false
		}
	}
	for _, m := range after {
		if m != j.actor && !slices.Contains(before, m) {
			return false
		}
	}
	return true
}

// memberIDs are the act_ ids of a team row's members.
func memberIDs(t row.Row) []string {
	v, ok := t.Fields[schema.FieldTeamMembers]
	if !ok || v == nil {
		return nil
	}
	return value.ItemStrings(v)
}

// Classify is the kind of one change, before the place is judged.
func Classify(w engine.GuardedWrite) string {
	switch {
	case w.After.Table == schema.TablePolicies:
		return ChangePolicy
	case w.After.Table == schema.TableTeams, w.After.Table == schema.TableTeamContacts:
		// A team's contacts are part of the team: only an admin changes
		// them, like its handle and members.
		return ChangeTeam
	case w.Before != nil && CompanyPinned(*w.Before):
		return ChangePinned
	case w.After.Deleted:
		return ChangeFree
	case w.Before == nil:
		return ChangeAdd
	case CompanyPinned(w.After):
		return ChangeAdd // raised to must / critical-high
	}
	return ChangeFree
}

// WriteGuard is the engine.WriteGuard of an Env (wire installs it with
// the App as Env).
type WriteGuard struct{ Env PlaceEnv }

// PlaceLabel names an attached store as the person knows it
// (engine.PlaceLabeler): a linked folder attached under its bare store
// name is "<store>/<folder>", so a refusal's --to is the real place.
func (g WriteGuard) PlaceLabel(src store.Source) string { return labelOf(g.Env, src) }

// GuardWrite refuses a member's change the role rule keeps for admins
// (see the table above); nothing is written when it does. The refusal
// names every row of the write the member may not change and why
// (devco:D-1038): an add in the folder of a team they are on is never one
// of them, even when another row of the same write is refused, and only
// an add outside their teams' folders is told about a team.
func (g WriteGuard) GuardWrite(ctx context.Context, target store.Source, writes []engine.GuardedWrite) error {
	var held []engine.GuardedWrite
	for _, w := range writes {
		k := Classify(w)
		if k == ChangeFree || (k == ChangeTeam && joinsOwnInvite(ctx, w)) {
			continue
		}
		held = append(held, w)
	}
	if len(held) == 0 {
		return nil
	}
	src, lv := placeOf(ctx, g.Env, target)
	if !mayBeGround(src, lv) {
		return nil
	}
	r, done, ok, rerr := openRosterOf(ctx, g.Env, src)
	defer done()
	if rerr != nil && (!ok || orgOf(r.Source()) != orgOf(src)) {
		// fail closed (devco D-694): the org keeps a roster but it could
		// not be read, so this write into its store is not judged by a
		// guess (no roster, or another org's)
		return errs.Wrap(errs.Refused, "the roster of "+orgOf(src)+" could not be read, so this change to "+labelOf(g.Env, src)+" cannot be checked against the role rule; nothing was written", rerr).
			WithHint("run lore sync, then the same command again")
	}
	if !ok || !CompanyGround(lv, src, orgOf(r.Source())) {
		return nil
	}
	a, err := ReadAdmins(ctx, r)
	if err != nil || a.May() {
		return err
	}
	// place is the real <org>/<folder>: a linked repo attaches its folder
	// under the bare org name, which names no folder (devco D-694).
	place := store.Source(labelOf(g.Env, src))
	var refused []engine.GuardedWrite
	owns, ownsRead := false, false
	for _, w := range held {
		if k := Classify(w); k == ChangeAdd || k == ChangePinned {
			// a member of the team whose folder this is adds, edits,
			// archives and lowers its rows, pinned ones included (devco
			// D-1039, teamfolder.go); a policy or a team stays an admin's
			if !ownsRead {
				o, oerr := ownsFolder(ctx, r, place)
				if oerr != nil {
					return oerr
				}
				owns, ownsRead = o, true
			}
			if owns {
				continue
			}
		}
		refused = append(refused, w)
	}
	if len(refused) == 0 {
		return nil
	}
	return refusal(ctx, r, a, place, PlaceTo(ctx, g.Env, src), refused)
}

// refusal is the E_REFUSED of the guard, its cause the refused rows
// (engine.GuardRefused). One row: the command's wording (WithAsk) when it
// gave one, else what the write does. to is the full place an admin's
// line names (PlaceTo). A policy change no command named (a batch undo or
// an import of a policy row) gets the exact `lore policy set|unset …
// --to <org>/<folder> --yes` that makes it, and a member's add outside
// their team's folder the admin's exact add with that --to plus the
// roster command putting them on the folder's team (devco D-694); any
// other change asks for the same command, which an admin runs as written.
// Several rows: each is listed with why, and the admin is asked for the
// same command.
func refusal(ctx context.Context, r Roster, a Admins, src store.Source, to string, refused []engine.GuardedWrite) error {
	cause := &engine.GuardRefused{Ask: a.Who()}
	for _, w := range refused {
		cause.Rows = append(cause.Rows, engine.RefusedRow{ID: w.After.ID.String(), Why: guardWhy(src, Classify(w), w)})
	}
	var e *errs.Error
	if len(refused) == 1 {
		e = refuseOne(ctx, r, a, src, to, Classify(refused[0]), refused[0])
	} else {
		var b strings.Builder
		for _, row := range cause.Rows {
			b.WriteString("\n  - " + row.Why)
		}
		line := "the same command"
		if k, ok := askOf(ctx); ok {
			line = k.line
		}
		e = errs.New(errs.Refused, "only an admin of the org can make "+strconv.Itoa(len(refused))+" of these changes to "+string(src)+
			", and you are not one on the roster of "+r.Where()+"; nothing was written:"+b.String()).
			WithHint("ask " + a.Who() + " to run: " + line)
	}
	e.Cause = cause
	return e
}

// refuseOne is the refusal of one row (refusal).
func refuseOne(ctx context.Context, r Roster, a Admins, src store.Source, to, kind string, w engine.GuardedWrite) *errs.Error {
	does, line := guardDoes(src, kind, w), "the same command"
	switch kind {
	case ChangePolicy:
		if c, ok := policyRowCommand(w, to); ok {
			line = c
		}
	case ChangeAdd:
		if c, ok := addRowCommand(w, to); ok {
			line = c
		}
		if c, ok := teamLine(ctx, r, folderOf(src)); ok {
			line += ", or " + c
		}
	}
	if k, ok := askOf(ctx); ok {
		does, line = k.does, k.line
	}
	if kind == ChangeAdd {
		does += " (a member adds rules and notes only in the folder of a team they are on, or in their personal store)"
	}
	return refuseMember(r, a, does, line)
}

// guardWhy is one refused row as a refusal lists it: the row, what it is
// or what the write does to it, and that only an admin of the org may.
func guardWhy(src store.Source, kind string, w engine.GuardedWrite) string {
	id := w.After.ID.String()
	const admin = "; only an admin of the org "
	switch kind {
	case ChangePolicy:
		return id + " is a policy of the company folder " + string(src) + admin + "changes it"
	case ChangePinned:
		if f := folderOf(src); teamOwnsFolder(f) {
			// devco D-1039: the folder's own team changes it too
			return id + " is " + pinnedName(*w.Before) + " of the company folder " + string(src) + "; only an admin of the org or a member of @" + f + " changes it"
		}
		return id + " is " + pinnedName(*w.Before) + " of the company folder " + string(src) + admin + "changes it"
	case ChangeTeam:
		return id + ": " + TeamDoes(fieldText(w.After, "handle"))
	}
	does := id + " would be added to the company folder " + string(src)
	if w.Before != nil {
		does = id + " would become " + pinnedName(w.After) + " of the company folder " + string(src)
	}
	if f := folderOf(src); f != "" && f != orgFolderName {
		return does + ", and you are on no team whose folder it is (@" + f + ")"
	}
	return does + admin + "adds or raises rows there"
}

// pinnedName names a company pinned row's kind ("a must rule").
func pinnedName(r row.Row) string {
	if r.Table == schema.TableHotfixes {
		return "a " + fieldText(r, fieldSeverity) + " hotfix"
	}
	return "a must rule"
}

// guardDoes says what a write did when no command named it.
func guardDoes(src store.Source, kind string, w engine.GuardedWrite) string {
	id := w.After.ID.String()
	switch kind {
	case ChangePolicy:
		return policyDoes + " " + string(src)
	case ChangePinned:
		return "change " + id + " (a must rule or a critical/high hotfix of the company folder " + string(src) + ", which every repo reading it is told)" + teamFolderNote
	case ChangeTeam:
		return TeamDoes(fieldText(w.After, "handle"))
	}
	return "add " + id + " to the company folder " + string(src)
}

// TeamDoes is what only an admin does to a team (the guard's wording and
// the team commands' WithAsk): who is on a team decides where they add
// rules and notes.
func TeamDoes(handle string) string {
	h := "@" + strings.TrimPrefix(handle, "@")
	return "change the team " + h + " (who is on a team decides in which company folder they add rules and notes)"
}

// policyDoes is the guard's policy wording (ops/settings policyAdminDoes).
const policyDoes = "change a policy of the company folder"

// callerTeams are the handles of the active teams the caller is on: a
// team's folder is the company folder named like its handle (@web ->
// acme/web).
func callerTeams(ctx context.Context, r Roster) ([]string, error) {
	teams, err := r.List(ctx, schema.TableTeams)
	if err != nil {
		return nil, err
	}
	me := r.Caller().String()
	var out []string
	for _, t := range teams {
		if !onTeam(t, me) {
			continue
		}
		out = append(out, strings.TrimPrefix(fieldText(t, "handle"), "@"))
	}
	return out, nil
}

// onTeam reports whether actor id is a member of an active team row t.
func onTeam(t row.Row, id string) bool {
	if fieldText(t, "left_at") != "" {
		return false
	}
	if v, ok := t.Fields["active"]; ok && v != nil && v.String() == "false" {
		return false
	}
	v, ok := t.Fields[schema.FieldTeamMembers]
	if !ok || v == nil {
		return false
	}
	return strings.Contains(v.String(), id)
}

// folderOf is the folder name of a placed store source ("web" of
// "acme/web"; labelOf gives that name for a linked folder attached as
// "acme"), "" for a store root.
func folderOf(src store.Source) string {
	_, f, _ := strings.Cut(string(src), "/")
	return f
}
