package period

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/logic/actorsource"
	"github.com/thesatellite-ai/lore/logic/teamprofile"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/op"
	"github.com/thesatellite-ai/lore/ops/internal/upgrade"
	"github.com/thesatellite-ai/lore/ops/profilestore"
	"github.com/thesatellite-ai/lore/schema"
)

// OffboardIn is the input of actor.offboard.
type OffboardIn struct {
	Actor   string `json:"actor" arg:"0" desc:"the person: @handle, act_ id or stable key"`
	On      string `json:"on,omitempty" flag:"on" desc:"their last day, YYYY-MM-DD (default today; not in the future)"`
	Reason  string `json:"reason,omitempty" flag:"reason" desc:"why they left (stored plain on the stint)"`
	Note    string `json:"note,omitempty" flag:"note" desc:"a note on the stint"`
	Archive bool   `json:"archive,omitempty" flag:"archive" desc:"archive them too (out of actor list; --archived shows them)"`
}

// MemberEnd is one membership an offboard ends (TP-16), or one a rejoin
// lists for re-adding. One that has not started yet (StartsOn after
// today, NotStarted) cannot be ended (an ended_on before started_on is
// what member remove refuses), so the offboard moves it to the trash
// instead (reason MemberTrashReasonUnstarted, restorable) and EndsOn is
// empty: no membership outlives the stint.
type MemberEnd struct {
	ID         string   `json:"id"`
	Project    string   `json:"project"`
	Roles      []string `json:"roles"`
	EndsOn     string   `json:"ends_on,omitempty"`
	StartsOn   string   `json:"starts_on,omitempty"`
	NotStarted bool     `json:"not_started,omitempty"`
}

// MemberTrashReasonUnstarted is the trash reason of a membership an
// offboard removed before it started (MemberEnd.NotStarted); `lore trash
// restore <id>` brings it back.
const MemberTrashReasonUnstarted = "offboarded before it started"

// AgentOut is one owned agent an offboard marks inactive (TP-18).
type AgentOut struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// OffboardOut is the offboarding preview, and after the confirm the result.
type OffboardOut struct {
	ID   string `json:"id"`
	Name string `json:"display_name"`
	On   string `json:"on"`
	// Period is the stint that ends; zero (HasPeriod false) when none is
	// open (a run that stopped after ending it).
	Period      PeriodOut   `json:"period,omitzero"`
	HasPeriod   bool        `json:"has_period"`
	Memberships []MemberEnd `json:"memberships"`
	OpenTasks   []OpenTask  `json:"open_tasks"`
	// TasksNote says why open tasks could not be listed ("" when they were).
	TasksNote string `json:"tasks_note,omitempty"`
	// Handover is the one `lore task reassign --from` line that hands
	// over every open task they lead (N-11: the preview printed a task
	// edit per task); set when open tasks are listed.
	Handover string     `json:"handover,omitempty"`
	Agents   []AgentOut `json:"agents"`
	// Teams are the @handles of the teams the person is taken off (B2-12:
	// a removed person no longer shows as a team member).
	Teams []string `json:"teams,omitempty"`
	// Invites are the person's pending invites, revoked with the stint: an
	// invite from before they left does not bring them back, only one an
	// admin makes afterwards does (devco:D-1187).
	Invites []string `json:"invites,omitempty"`
	From    string   `json:"from"`
	To      string   `json:"to"`
	Applied bool     `json:"applied"`
	Where   string   `json:"where"`
	// Warnings are the engine's warnings of the write
	// (profilestore.WarningLine), printed after the success line.
	Warnings []string `json:"warnings,omitempty"`
}

// Preview is the TEAM_PROFILES 5.1 preview block.
func (o OffboardOut) Preview() string {
	var b strings.Builder
	fmt.Fprintf(&b, "offboard %s (%s) on %s:\n", o.Name, o.ID, o.On)
	if o.HasPeriod {
		fmt.Fprintf(&b, "  period     %s\n", periodLine(o.Period))
	} else {
		b.WriteString("  period     (no open stint)\n")
	}
	lead := "  projects   "
	if len(o.Memberships) == 0 {
		b.WriteString(lead + "(none)\n")
	}
	for _, m := range o.Memberships {
		if m.NotStarted {
			fmt.Fprintf(&b, "%s%s (%s) not started yet (starts %s): ends unstarted\n", lead, m.Project, strings.Join(m.Roles, listSep), m.StartsOn)
		} else {
			fmt.Fprintf(&b, "%s%s (%s) ends %s\n", lead, m.Project, strings.Join(m.Roles, listSep), m.EndsOn)
		}
		lead = "             "
	}
	lead = "  open tasks "
	switch {
	case o.TasksNote != "":
		b.WriteString(lead + o.TasksNote + "\n")
		lead = "             "
	case len(o.OpenTasks) == 0:
		b.WriteString(lead + "(none)\n")
	}
	led := false
	for _, t := range o.OpenTasks {
		if t.How == TaskOnLead && o.Handover != "" {
			// N-11: the tasks they lead go over in one reassign --from
			// (printed once below), not a task edit each.
			fmt.Fprintf(&b, "%s%s  %q  %s  %s\n", lead, t.ID, t.Title, t.Store, t.How)
			led = true
		} else {
			fmt.Fprintf(&b, "%s%s  %q  %s  %s  reassign: lore task edit --id %s --assign %s\n", lead, t.ID, t.Title, t.Store, t.How, t.ID, handoverTo)
		}
		lead = "             "
	}
	if led {
		fmt.Fprintf(&b, "%shand the tasks they lead over (in each repo that holds them): %s\n", lead, o.Handover)
	}
	lead = "  agents     "
	if len(o.Agents) == 0 {
		b.WriteString(lead + "(none)\n")
	}
	for _, a := range o.Agents {
		fmt.Fprintf(&b, "%s%s becomes inactive\n", lead, a.Name)
		lead = "             "
	}
	if len(o.Teams) > 0 {
		fmt.Fprintf(&b, "  teams      @%s: taken off\n", strings.Join(o.Teams, ", @"))
	}
	for _, id := range o.Invites {
		fmt.Fprintf(&b, "  invite     %s: revoked\n", id)
	}
	fmt.Fprintf(&b, "  status     %s%s%s\n", o.From, arrow, o.To)
	return b.String()
}

// Text is the preview and the done line (5.1 step 6).
func (o OffboardOut) Text() string { return o.text() + profilestore.WarningText(o.Warnings) }

// text is Text without the warnings.
func (o OffboardOut) text() string {
	if !o.Applied {
		return o.Preview()
	}
	ended, unstarted := 0, 0
	for _, m := range o.Memberships {
		if m.NotStarted {
			unstarted++
		} else {
			ended++
		}
	}
	trashed := ""
	if unstarted > 0 {
		trashed = fmt.Sprintf(", %d not started moved to the trash", unstarted)
	}
	return o.Preview() + fmt.Sprintf("%s %s %s offboarded on %s (%d memberships ended%s, %d agents inactive, %d open tasks listed above)\n",
		success, o.ID, o.Name, o.On, ended, trashed, len(o.Agents), len(o.OpenTasks))
}

// offboard is actor.offboard (TEAM_PROFILES 5.1, TP-16..TP-18, TP-20).
func (o ops) offboard(ctx context.Context, in OffboardIn) (OffboardOut, error) {
	r, done, err := o.env.Roster(ctx, true)
	defer done()
	if err != nil {
		return OffboardOut{}, err
	}
	if err = requireAdmin(ctx, r, actOffboard); err != nil {
		return OffboardOut{}, err
	}
	a, err := r.ResolveActor(ctx, in.Actor)
	if err != nil {
		return OffboardOut{}, err
	}
	// Step 1: people only, and only someone still here.
	if !isHuman(a) {
		return OffboardOut{}, errs.New(errs.InvalidInput, "offboard is for people; agents follow their owner").
			WithHint("lore actor status --actor " + a.ID.String() + " --to left")
	}
	from := teamprofile.StatusOf(a.Fields)
	if !teamprofile.Pickable(from) {
		msg := nameOf(a) + " is already " + from
		if s := text(a, schema.FieldActorLeftAt); s != "" {
			if t, perr := time.Parse(time.RFC3339Nano, s); perr == nil {
				msg = nameOf(a) + " already left on " + dayText(t)
			}
		}
		return OffboardOut{}, errs.New(errs.StatusChange, msg).WithHint("lore actor rejoin --actor " + in.Actor + " --type employee|contractor|intern|client_contact")
	}
	// Step 2: the day.
	today := r.Today()
	on, err := day("on", in.On, today)
	if err != nil {
		return OffboardOut{}, err
	}
	if on.After(today) {
		return OffboardOut{}, errs.New(errs.InvalidInput, "--on "+dayText(on)+" is in the future; offboarding is not scheduled").
			WithHint("run it on their last day, or with a past --on")
	}
	plan, err := o.offboardPlan(ctx, r, a, on, in)
	if err != nil {
		return OffboardOut{}, err
	}
	// Step 4: nothing is written before the confirm.
	if !op.Confirmed(ctx) {
		q := plan.out.Preview()
		return OffboardOut{}, errs.New(errs.NeedsConfirm, strings.TrimRight(q, "\n")).WithQuestion(q + "offboard " + nameOf(a) + "?").WithHint(confirmHint)
	}
	if err = inOneCommit(ctx, "offboard "+nameOf(a), func(ctx context.Context) error { return plan.apply(ctx, r) }); err != nil {
		return OffboardOut{}, err
	}
	r.Push(ctx)
	plan.out.Applied = true
	plan.out.Warnings = r.Warnings()
	return plan.out, nil
}

// startHint is the next step when offboard --on is before the open
// stint's start (devco:T-14): move the start back with actor period
// edit (the period's apd_ id, or the person while it has no row yet),
// then offboard again; or pick a later day.
func startHint(open teamprofile.Period, actor, on string) string {
	target := actor
	if !open.Synthesised() {
		target = open.ID.String()
	}
	return "if they started earlier, run lore actor period edit --period " + target + " --started-on " + on +
		" then offboard again; else pick an --on date on or after the start (lore actor period list --actor " + actor + " shows the stints)"
}

// offboardPlan is the preview (step 3) and what the confirm writes.
type offboardPlan struct {
	out     OffboardOut
	actor   row.Row
	on      time.Time
	today   time.Time // the roster's day: a membership starting after it is trashed, not ended
	period  *teamprofile.Period
	members []membership
	agents  []row.Row
	teams   []row.Row   // live teams listing the person, each written without them
	invites []ids.AnyID // the person's pending invites, revoked
	reason  string
	note    string
	to      string
}

// offboardPlan builds the preview without writing.
func (o ops) offboardPlan(ctx context.Context, r profilestore.Roster, a row.Row, on time.Time, in OffboardIn) (offboardPlan, error) {
	to := schema.ActorStatusLeft
	if in.Archive {
		to = schema.ActorStatusArchived
	}
	today := r.Today()
	p := offboardPlan{actor: a, on: on, today: today, reason: in.Reason, note: in.Note, to: to,
		out: OffboardOut{ID: a.ID.String(), Name: nameOf(a), On: dayText(on), From: teamprofile.StatusOf(a.Fields), To: to,
			Memberships: []MemberEnd{}, OpenTasks: []OpenTask{}, Agents: []AgentOut{}, Where: r.Where()}}
	ps, err := periodsOf(ctx, r, a)
	if err != nil {
		return offboardPlan{}, err
	}
	if open, ok := openPeriod(ps); ok {
		if on.Before(open.StartedOn) {
			return offboardPlan{}, errs.New(errs.PeriodOverlap, "--on "+dayText(on)+" is before their stint started on "+dayText(open.StartedOn)).
				WithHint(startHint(open, in.Actor, dayText(on)))
		}
		open.EndedOn, open.EndReason = on, in.Reason
		if in.Note != "" {
			open.Note = in.Note
		}
		p.period, p.out.Period, p.out.HasPeriod = &open, periodOut(open), true
	}
	if p.members, err = openMemberships(ctx, o.env, r, a.ID); err != nil {
		return offboardPlan{}, err
	}
	for _, m := range p.members {
		if m.started.After(today) {
			// Not started yet: trashed by apply, never ended before it began.
			p.out.Memberships = append(p.out.Memberships, MemberEnd{ID: m.row.ID.String(), Project: m.project, Roles: m.roles,
				StartsOn: dayText(m.started), NotStarted: true})
			continue
		}
		if on.Before(m.started) {
			return offboardPlan{}, errs.New(errs.PeriodOverlap, "--on "+dayText(on)+" is before their membership of "+m.project+" started on "+dayText(m.started)).
				WithHint("lore project member list --project " + m.project + " --history; pick a date on or after it")
		}
		p.out.Memberships = append(p.out.Memberships, MemberEnd{ID: m.row.ID.String(), Project: m.project, Roles: m.roles, EndsOn: dayText(on)})
	}
	if tr, ok := upgrade.As[TaskReader](o.env); ok {
		ts, terr := tr.OpenTasks(ctx, a.ID)
		var partial *ClaimsUnreadError
		switch {
		case errors.As(terr, &partial):
			p.out.OpenTasks = append(p.out.OpenTasks, partial.Tasks...)
			p.out.TasksNote = "claim holders could not be read here (" + partial.Reason + "); run `lore task list --claimed` in each repo"
		case terr != nil:
			// TP-17 lists, it never changes: a store that cannot be read
			// here does not block leaving, but the preview says so.
			p.out.TasksNote = "could not be read here (" + terr.Error() + "); run `lore task list --assignee " + in.Actor + "` in each repo"
		case ts != nil:
			p.out.OpenTasks = ts
		}
	} else {
		p.out.TasksNote = "not listed by this surface; run `lore task list --assignee " + in.Actor + "` in each repo"
	}
	if len(p.out.OpenTasks) > 0 {
		p.out.Handover = handoverLine(a, in.Actor)
	}
	if p.agents, err = ownedAgents(ctx, r, a.ID, true); err != nil {
		return offboardPlan{}, err
	}
	for _, g := range p.agents {
		p.out.Agents = append(p.out.Agents, AgentOut{ID: g.ID.String(), Name: agentName(g)})
	}
	if p.teams, err = teamsListing(ctx, r, a.ID.String()); err != nil {
		return offboardPlan{}, err
	}
	for _, t := range p.teams {
		p.out.Teams = append(p.out.Teams, text(t, fieldTeamHandle))
	}
	if p.invites, err = pendingInvites(ctx, r, a); err != nil {
		return offboardPlan{}, err
	}
	for _, id := range p.invites {
		p.out.Invites = append(p.out.Invites, id.String())
	}
	return p, nil
}

// pendingInvites is every invite still pending for an address of a (the
// key, an earlier one, an email contact).
func pendingInvites(ctx context.Context, r profilestore.Roster, a row.Row) ([]ids.AnyID, error) {
	invites, err := r.List(ctx, schema.TableInvites)
	if err != nil || len(invites) == 0 {
		return nil, err
	}
	contacts, err := r.List(ctx, schema.TableActorContacts)
	if err != nil {
		return nil, err
	}
	theirs := map[string]bool{}
	for _, k := range append([]string{text(a, actorsource.FieldStableKey)}, actorsource.SplitAliases(text(a, actorsource.FieldKeyAliases))...) {
		if e, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(k)), humanKeyPrefix); ok {
			theirs[e] = true
		}
	}
	for _, c := range contacts {
		if !c.Deleted && text(c, schema.FieldContactActor) == a.ID.String() && text(c, schema.FieldContactType) == schema.ContactKindEmail {
			theirs[strings.ToLower(text(c, schema.FieldContactValueNorm))] = true
		}
	}
	var out []ids.AnyID
	for _, x := range invites {
		e := strings.ToLower(text(x, schema.FieldInviteEmail))
		if !x.Deleted && e != "" && theirs[e] && text(x, schema.FieldInviteStatus) == schema.InviteStatusPending {
			out = append(out, x.ID)
		}
	}
	return out, nil
}

// humanKeyPrefix starts the stable key of a person known by their email.
const humanKeyPrefix = "human:"

// fieldTeamHandle is the teams row's @handle field.
const fieldTeamHandle = "handle"

// teamsListing is every teams row whose member list holds actor (B2-12:
// offboard takes the person off them, so member show, team show and the
// task team filters stop counting someone who left).
func teamsListing(ctx context.Context, r profilestore.Roster, actor string) ([]row.Row, error) {
	ts, err := r.List(ctx, schema.TableTeams)
	if err != nil {
		return nil, err
	}
	var out []row.Row
	for _, t := range ts {
		if slices.Contains(value.ItemStrings(t.Fields[schema.FieldTeamMembers]), actor) {
			out = append(out, t)
		}
	}
	return out, nil
}

// withoutMember is t's member list without actor, as the ref list the
// teams table stores.
func withoutMember(t row.Row, actor string) (value.Value, error) {
	var refs []value.Value
	for _, s := range value.ItemStrings(t.Fields[schema.FieldTeamMembers]) {
		if s == actor {
			continue
		}
		id, err := ids.ParseAny(s)
		if err != nil {
			return nil, errs.Wrap(errs.Internal, "team member id "+s+" is not valid", err)
		}
		ref, err := value.RefOf(id)
		if err != nil {
			return nil, errs.Wrap(errs.Internal, "team member id "+s+" is not a valid ref", err)
		}
		refs = append(refs, ref)
	}
	l, err := value.ListOf(value.KindRef, refs...)
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "the team member list", err)
	}
	return l, nil
}

// apply writes the offboard in the 5.1 step 5 order: memberships, agents,
// the period (materialised first), and last the actor.
func (p offboardPlan) apply(ctx context.Context, r profilestore.Roster) error {
	endOn, err := dateValue("--on", p.on)
	if err != nil {
		return err
	}
	offboarded, err := textValue(schema.FieldMemberEndReason, schema.MemberEndReasonOffboarded)
	if err != nil {
		return err
	}
	for _, m := range p.members { // TP-16: the same date
		if m.started.After(p.today) {
			if err = r.Delete(ctx, schema.TableProjectMembers, m.row.ID, MemberTrashReasonUnstarted); err != nil {
				return err
			}
			continue
		}
		if _, err = r.Update(ctx, schema.TableProjectMembers, m.row.ID, map[string]value.Value{
			schema.FieldMemberEndedOn: endOn, schema.FieldMemberEndReason: offboarded}); err != nil {
			return err
		}
	}
	for _, t := range p.teams { // B2-12: off every team
		ml, terr := withoutMember(t, p.actor.ID.String())
		if terr != nil {
			return terr
		}
		if _, err = r.Update(ctx, schema.TableTeams, t.ID, map[string]value.Value{schema.FieldTeamMembers: ml}); err != nil {
			return err
		}
	}
	for _, id := range p.invites {
		revoked, rerr := textValue(schema.FieldInviteStatus, schema.InviteStatusRevoked)
		if rerr != nil {
			return rerr
		}
		if _, err = r.Update(ctx, schema.TableInvites, id, map[string]value.Value{schema.FieldInviteStatus: revoked}); err != nil {
			return err
		}
	}
	for _, g := range p.agents { // TP-18
		patch, perr := statusPatch(g, schema.ActorStatusLeft, p.on, time.Time{}, time.Time{})
		if perr != nil {
			return perr
		}
		if _, err = r.Update(ctx, schema.TableActors, g.ID, patch); err != nil {
			return err
		}
	}
	if p.period != nil {
		patch := map[string]value.Value{schema.FieldPeriodEndedOn: endOn}
		for field, s := range map[string]string{schema.FieldPeriodEndReason: p.reason, schema.FieldPeriodNote: p.note} {
			if s == "" {
				continue
			}
			if patch[field], err = textValue(field, s); err != nil {
				return err
			}
		}
		if err = endPeriod(ctx, r, *p.period, patch); err != nil {
			return err
		}
	}
	patch, err := statusPatch(p.actor, p.to, p.on, time.Time{}, time.Time{})
	if err != nil {
		return err
	}
	_, err = r.Update(ctx, schema.TableActors, p.actor.ID, patch)
	return err
}

// endPeriod writes the end (patch) of the open period stored. A period
// read from active/left_at has no row yet: it is created already ended, in
// one write, because offboard stages its writes (inOneCommit) and a staged
// row cannot be read back to update it (engine.Staging: staged rows are
// not visible to reads), so create-then-update answered E_NOT_FOUND.
func endPeriod(ctx context.Context, r profilestore.Roster, stored teamprofile.Period, patch map[string]value.Value) error {
	stored.EndedOn, stored.EndReason = time.Time{}, ""
	if !stored.Synthesised() {
		_, err := r.Update(ctx, schema.TableActorPeriods, stored.ID, patch)
		return err
	}
	f, err := stored.Fields()
	if err != nil {
		return err
	}
	for k, v := range patch {
		f[k] = v
	}
	if _, err = r.Create(ctx, schema.TableActorPeriods, f); err != nil {
		return errs.Prefix("period: writing the period read from the roster (active/left_at)", err)
	}
	return nil
}

// Placeholder of the person an offboarded person's tasks go to.
const handoverTo = "@<someone>"

// handoverLine is the reassign that hands every open task of a over, by
// @handle (it resolves after they left), else as --actor named them.
func handoverLine(a row.Row, ref string) string {
	who := strings.TrimSpace(ref)
	if h := text(a, fieldHandle); h != "" {
		who = handleMark + h
	}
	return "lore task reassign --from " + who + " --assign " + handoverTo + " --yes"
}

// orgRoleAdmin is the org_role of an admin's stint (ops/team OrgRoleAdmin).
const orgRoleAdmin = "admin"

// requireAdmin refuses a caller who is not an admin of the org (devco
// R-6): offboarding ends a teammate's stint, and every teammate's lore
// holds back a stint change whose author is not an admin
// (adapters/backend/git authority.go), so a member's offboard would only
// be refused later, on everyone's machine. A roster with no admin stint
// at all (an org from before org roles) refuses nobody; `lore doctor
// --fix` gives its first admin one.
func requireAdmin(ctx context.Context, r profilestore.Roster, what adminAct) error {
	return profilestore.RequireAdmin(ctx, r, what.does, what.line)
}

// adminAct is a roster change only an admin makes: what it does, and the
// line the admin runs.
type adminAct struct{ does, line string }

// The admin-only roster changes of this package.
var (
	actOffboard = adminAct{"offboard a teammate or remove a member", "lore member remove --who <email|@handle> --yes (or lore actor offboard --actor <@handle> --yes)"}
	actRejoin   = adminAct{"bring back a person who left", "lore actor rejoin --actor <@handle> --type employee --yes"}
	actStatus   = adminAct{"change another person's status, or mark anyone left or archived", "lore actor status --actor <@handle> --to <status>"}
)
