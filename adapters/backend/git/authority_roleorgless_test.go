package git

import (
	"context"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/schema"
)

// oldStamp is a row stamp from before every commit of these tests.
const oldStamp = "2026-01-02T00:00:00.000Z"

// stint is a stint row of p: typ and role from started on, ended "" while it
// runs, stamped at.
func (p person) stint(id ids.AnyID, at, typ, role, started, ended string) string {
	f := map[string]string{"actor_id": `"` + p.actor.String() + `"`, "type": `"` + typ + `"`, "started_on": `"` + started + `"`, "org_role": `"` + role + `"`}
	if ended != "" {
		f["ended_on"] = `"` + ended + `"`
	}
	return rowJSONAt("actor_periods", id, at, f)
}

// wallHeld reports whether id is held by the contractor wall; any other hold
// fails the test.
func wallHeld(t *testing.T, b *Backend, id ids.AnyID) bool {
	t.Helper()
	why := heldReason(t, b, id)
	if why != "" && !strings.Contains(why, "a contractor in this org") {
		t.Errorf("hold = %q, want the contractor wall or none", why)
	}
	return why != ""
}

// TestClientStoreRoleAtCommitTime (devco:D-1189): in a store with no org
// folder a commit is judged by the role its author had when it was made,
// however the roster records the change: rows added, edited and removed
// while an employee stay read once they are a contractor, and what a
// contractor changed outside their projects stays held once they are an
// employee.
func TestClientStoreRoleAtCommitTime(t *testing.T) {
	t.Parallel()
	const employee, contractor = schema.PeriodTypeEmployee, schema.PeriodTypeContractor
	for _, from := range []string{employee, contractor} {
		to := map[string]string{employee: contractor, contractor: employee}[from]
		for _, how := range []string{"stint edited", "new stint"} {
			t.Run(from+" to "+to+", "+how, func(t *testing.T) {
				t.Parallel()
				c := newClientTeam(t, false, map[string]string{"shop/readme.txt": "x"})
				max := c.max
				c.h.commitDated(c.boss.email, beforeLeft, beforeLeft, map[string]string{
					orgPath("actor_periods", max.period): max.stint(max.period, beforeLeft, from, "member", "2026-01-01", "")})
				if from == contractor { // the roster said employee until then: a clean history for this case
					c.h.commitDated(c.boss.email, beforeLeft, beforeLeft, map[string]string{"org/readme.txt": "x"})
				}
				change := map[string]string{orgPath("actor_periods", max.period): max.stint(max.period, "2026-02-02T12:00:00.000Z", to, "member", "2026-01-01", "")}
				if how == "new stint" {
					next := mustID[ids.ActorPeriod](t)
					change = map[string]string{
						orgPath("actor_periods", max.period): max.stint(max.period, "2026-02-02T12:00:00.000Z", from, "member", "2026-01-01", "2026-02-02"),
						orgPath("actor_periods", next):       max.stint(next, "2026-02-02T12:00:00.000Z", to, "member", "2026-02-02", "")}
				}
				c.h.commitDated(c.boss.email, leftDay, leftDay, change)

				type rows struct{ added, edited, removed ids.AnyID }
				work := func(at string) rows {
					r := rows{mustID[ids.Memory](t), mustID[ids.Memory](t), mustID[ids.Memory](t)}
					c.client.commitDated(c.boss.email, at, at, map[string]string{
						clientPath("memories", r.edited):  stampedRow(r.edited, c.boss.actor, oldStamp, "as it was"),
						clientPath("memories", r.removed): stampedRow(r.removed, c.boss.actor, oldStamp, "as it was")})
					c.client.commitDated(max.email, at, at, map[string]string{
						clientPath("memories", r.added):   stampedRow(r.added, max.actor, oldStamp, "added"),
						clientPath("memories", r.edited):  stampedRow(r.edited, max.actor, oldStamp, "edited"),
						clientPath("memories", r.removed): ""})
					return r
				}
				first, second := work(sameDay), work(afterLeft)
				b := c.open(t)
				for _, x := range []struct {
					when, role string
					rows
				}{{"before the change", from, first}, {"after the change", to, second}} {
					want := x.role == contractor
					for id, what := range map[ids.AnyID]string{x.added: "added", x.edited: "edited", x.removed: "removed"} {
						if got := wallHeld(t, b, id); got != want {
							t.Errorf("%s, as %s: the row %s is held: %v, want %v", x.when, x.role, what, got, want)
						}
					}
				}
				// the same from the saved replay and from a new one
				carried := authorityNow(t, b)
				whole, err := b.fullReplay(context.Background(), carried.head)
				if err != nil {
					t.Fatal(err)
				}
				sameAuthority(t, whole, carried)
				newProcess(b)
				if got := wallHeld(t, b, first.added); got != (from == contractor) {
					t.Errorf("a later process: held %v", got)
				}
			})
		}
	}
}

// TestClientStoreRoleClock (devco:D-1189): the role is the one at the latest
// of a commit's dates, those of the commits it is built on and its rows'
// stamps, so an older date does not bring an earlier role back.
func TestClientStoreRoleClock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, authored, committed, onTopOf, stamp string
		held                                      bool
	}{
		{"both dates before", beforeLeft, beforeLeft, "", oldStamp, false},
		{"only the author date before", beforeLeft, afterLeft, "", oldStamp, true},
		{"only the committer date before", afterLeft, beforeLeft, "", oldStamp, true},
		{"built on a later commit", beforeLeft, beforeLeft, afterLeft, oldStamp, true},
		{"a later stamp", beforeLeft, beforeLeft, "", "2026-02-03T00:00:00.000Z", true},
		{"a stamp from a clock years ahead", beforeLeft, beforeLeft, "", "2090-01-01T00:00:00.000Z", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newClientTeam(t, false, map[string]string{"shop/readme.txt": "x"})
			c.h.commitDated(c.boss.email, leftDay, leftDay, map[string]string{
				orgPath("actor_periods", c.max.period): c.max.stint(c.max.period, leftDay, schema.PeriodTypeContractor, "member", "2026-01-01", "")})
			if tc.onTopOf != "" {
				c.client.commitDated(c.boss.email, tc.onTopOf, tc.onTopOf, map[string]string{"shop/readme.txt": "y"})
			}
			id := mustID[ids.Memory](t)
			c.client.commitDated(c.max.email, tc.authored, tc.committed, map[string]string{clientPath("memories", id): stampedRow(id, c.max.actor, tc.stamp, "a note")})
			if got := wallHeld(t, c.open(t), id); got != tc.held {
				t.Errorf("held: %v, want %v", got, tc.held)
			}
		})
	}
}

// TestRoleHistory (devco:D-1189): the roles the roster's replay keeps for a
// person, through changes, a time away, a clock ahead of now and a
// compaction's snapshot.
func TestRoleHistory(t *testing.T) {
	t.Parallel()
	member, contractor, admin := stintRole{}, stintRole{Contractor: true}, stintRole{Admin: true}
	const now = 1_900_000_000
	p := newPerson(t, "max@example.test")
	actor, about := p.actor.String(), map[string]bool{p.actor.String(): true}
	stint := func(id ids.AnyID, typ, role, started, ended, stamp string) rosterDoc {
		return rosterDoc{ID: id.String(), ActorID: actor, Type: typ, OrgRole: role, StartedOn: started, EndedOn: ended, HLC: stamp + "/0000/" + actor}
	}
	expect := func(t *testing.T, s *rosterState, want map[int64]stintRole) {
		t.Helper()
		for at, role := range want {
			if got := s.roleAt(actor, at, now); got != role {
				t.Errorf("role at %d = %+v, want %+v (spans %+v)", at, got, role, s.roles[actor])
			}
		}
	}

	t.Run("changes", func(t *testing.T) {
		s := newRosterState()
		path := orgPath("actor_periods", p.period)
		step := func(at int64, typ, role, ended string) {
			s.setDoc(path, stint(p.period, typ, role, "2026-01-01", ended, oldStamp))
			c := replayCommit{at: at}
			s.noteRoles(c, about)
			s.noteLeft(c, about)
		}
		step(100, "employee", "member", "")
		step(200, "employee", "admin", "")
		step(300, "contractor", "member", "")
		step(400, "contractor", "member", "2026-02-02") // left
		expect(t, s, map[int64]stintRole{50: member, 200: member, 201: admin, 300: admin, 301: contractor, 500: contractor})
		step(600, "employee", "member", "") // back: the time away counts as the role they came back with
		expect(t, s, map[int64]stintRole{400: contractor, 500: member, 700: member})
		step(now+100, "contractor", "member", "") // a clock ahead of now: since the last change, never "not yet"
		expect(t, s, map[int64]stintRole{301: contractor, 700: contractor, now: contractor})
		step(800, "employee", "member", "") // and the next change, by a right clock, has its own time
		expect(t, s, map[int64]stintRole{700: contractor, 800: contractor, 801: member})
	})

	t.Run("snapshot", func(t *testing.T) {
		s := newRosterState()
		next := mustID[ids.ActorPeriod](t)
		s.setDoc(orgPath("actor_periods", p.period), stint(p.period, "contractor", "member", "2026-01-01", "2026-02-02", "2026-02-02T12:00:00.000Z"))
		// the second stint's row was edited long after it was opened
		s.setDoc(orgPath("actor_periods", next), stint(next, "employee", "member", "2026-02-02", "", "2026-05-01T00:00:00.000Z"))
		s.noteRoles(replayCommit{at: now - 5, snapshot: true}, about)
		changed := stampTime(rosterDoc{HLC: "2026-02-02T12:00:00.000Z/0000/" + actor})
		if changed == 0 {
			t.Fatal("the stamp does not parse")
		}
		expect(t, s, map[int64]stintRole{0: contractor, changed: contractor, changed + 1: member, now: member})
	})
}
