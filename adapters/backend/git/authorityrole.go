package git

// authorityrole.go — which role a person had when a commit of a store with
// no org folder was made (devco:D-1189).
//
// The store that holds the roster judges each commit by the roster before
// it, so a role change never touches what was committed earlier. A store
// with no org folder (a client store) is judged after the fact, with its
// org's roster, so that roster keeps when each person's role changed:
//
//	org store     a commit that changes a person's open stint (type, org
//	              role) ─▶ a roleSpan from its committer time on
//	client store  a commit's time (commitTime; for a row also its stamp)
//	              ─▶ the last span that began before it
//
// A commit from before the first span is judged by the first one. Ending a
// stint begins no span: what was committed until then keeps its verdict,
// and what came later is held as a leaver's (authorityleft.go) until an
// admin brings them back; it is then judged by the role they came back with.

import (
	"cmp"
	"maps"
	"slices"

	"github.com/thesatellite-ai/lore/schema"
)

// stintRole is what a person's stint lets them do in a store with no org
// folder. The fields are exported for the saved replay (savedAuthority).
type stintRole struct {
	Admin      bool
	Contractor bool
}

// roleSpan is a role a person had for the commits made after At (unix
// seconds), until their next span. A person's first one counts for
// everything before the second, whatever its At.
type roleSpan struct {
	At   int64
	Role stintRole
}

// roleNow is actor's role by the roster as it is.
func (s *rosterState) roleNow(actor string) stintRole {
	x := s.periodIdx()
	return stintRole{Admin: x.admins[actor], Contractor: x.contractors[actor]}
}

// roleAt is actor's role in a commit made at the unix time at, read at now.
// A change dated ahead of now (a wrong clock) does not say when it was made:
// it counts for everything since the change before it, never for nothing.
// now is the reader's: the roster's replay may be another command's.
func (s *rosterState) roleAt(actor string, at, now int64) stintRole {
	spans := s.roles[actor]
	if len(spans) == 0 {
		return s.roleNow(actor)
	}
	role, began := spans[0].Role, int64(0)
	for _, r := range spans[1:] {
		if r.At <= now {
			began = max(began, r.At) // a commit can be dated before the one it follows
		}
		if began >= at {
			break
		}
		role = r.Role
	}
	return role
}

// roleIn is the role commit c's author actor is judged by for the row
// version d of it (the zero rosterDoc: a removal): the one before c in the
// store that holds the roster, else the one they had when d was made.
func (s *rosterState) roleIn(c replayCommit, actor string, d rosterDoc) stintRole {
	if actor == "" {
		return stintRole{}
	}
	if !s.orgless || len(s.roles[actor]) < 2 {
		return s.roleNow(actor) // the only role they had
	}
	at := c.made
	if t := stampTime(d); t <= c.now { // a clock ahead of now says nothing
		at = max(at, t)
	}
	return s.roleAt(actor, at, c.now)
}

// everContractor reports whether any change of actor's can meet the
// contractor wall.
func (s *rosterState) everContractor(actor string) bool {
	if s.orgless && slices.ContainsFunc(s.roles[actor], func(r roleSpan) bool { return r.Role.Contractor }) {
		return true
	}
	return s.contractor(actor)
}

// roleChangedSince reports whether actor's role changed at the unix time at
// or later, so a commit that says it was made then needs a closer look.
func (s *rosterState) roleChangedSince(actor string, at int64) bool {
	spans := s.roles[actor]
	return len(spans) > 1 && slices.ContainsFunc(spans[1:], func(r roleSpan) bool { return r.At >= at })
}

// noteRoles keeps roles in step with the roster after commit c changed it.
// ids are the actors c's changes are about. It runs before noteLeft, which
// forgets when a person c brings back had left.
func (s *rosterState) noteRoles(c replayCommit, ids map[string]bool) {
	for id := range ids {
		if c.snapshot {
			s.rolesOfStints(id, c.at)
		}
		if !s.periodIdx().open[id] {
			continue
		}
		at := c.at
		if since, was := s.leftSince[id]; was {
			at = since
		}
		s.addRole(id, at, s.roleNow(id))
	}
}

// rolesOfStints reads actor's roles from the stints a compaction's snapshot
// holds (committed at at): it says which stints there were, and the stamps
// of their rows when one ended and the next was opened.
func (s *rosterState) rolesOfStints(actor string, at int64) {
	var stints []rosterDoc
	for _, d := range s.byTable(schema.TableActorPeriods) {
		if d.ActorID == actor {
			stints = append(stints, d)
		}
	}
	slices.SortStableFunc(stints, func(a, b rosterDoc) int {
		return cmp.Or(cmp.Compare(a.StartedOn, b.StartedOn), cmp.Compare(a.EndedOn, b.EndedOn))
	})
	for i, d := range stints {
		began := at
		// the earlier of the two: a later edit of either row moves its stamp on
		for _, near := range stints[max(i-1, 0) : i+1] {
			if t := stampTime(near); t > 0 {
				began = min(began, t)
			}
		}
		s.addRole(actor, began, stintRole{Admin: d.OrgRole == orgRoleAdmin, Contractor: d.Type == schema.PeriodTypeContractor})
	}
}

// addRole begins a span of role at at for actor, unless it is the role they
// have already.
func (s *rosterState) addRole(actor string, at int64, role stintRole) {
	spans := s.roles[actor]
	if n := len(spans); n > 0 && spans[n-1].Role == role {
		return
	}
	if s.roles == nil {
		s.roles = map[string][]roleSpan{}
	}
	s.roles[actor] = append(slices.Clip(spans), roleSpan{At: at, Role: role})
}

// cloneRoles is a copy of s's role history that addRole can carry on (it
// never writes into a list it shares).
func (s *rosterState) cloneRoles() map[string][]roleSpan { return maps.Clone(s.roles) }
