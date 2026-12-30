package git

// authorityleft.go — when a commit of a store with no org folder was made,
// against when its author's stint ended (devco:D-1188).
//
// The store that holds the roster tells "after they left" by its own
// history: the commit that ended the stint comes before the later one. A
// store with no org folder (a client store) has another history, so the
// two are put on one clock:
//
//	org store     the commit that ends a person's last stint ─▶ its
//	              committer time (rosterState.leftSince), kept until a
//	              later commit brings them back
//	client store  a commit is no older than the latest of: its author and
//	              committer dates, the committer dates of every commit it
//	              is built on, and the stamp of each row version it writes
//
// A commit whose own dates say "before" is therefore judged by what it was
// built on too, never by the dates its author gave it alone. The dates come
// from the log a full replay reads anyway (builtTimes). A replay carried on
// from a saved one has not read the commits before: it runs one more `git
// log`, only when a person who left, or whose role changed since
// (authorityrole.go), wrote one of the commits being decided.

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/schema"
)

// orglessRefusal is refusal for a store with no org folder: the change was
// committed after its author's last stint ended; "" = accepted.
func (s *rosterState) orglessRefusal(c replayCommit, actor string) string {
	if !s.leftBefore(actor, c.made) {
		return ""
	}
	return leftRefusalOf(c)
}

// leftRefusalOf is the reason a change by a person who left is held.
func leftRefusalOf(c replayCommit) string {
	return "written by " + c.author + " after they were marked as left"
}

// leftBefore reports whether actor had left by the unix time at. A person
// marked as left with no known time left before every commit (fail closed,
// as the push hold does with a day it cannot read).
func (s *rosterState) leftBefore(actor string, at int64) bool {
	return actor != "" && s.hasAdmin() && s.left(actor) && at > s.leftSince[actor]
}

// rowAfterLeft reports whether d, a row version actor committed to a store
// with no org folder, carries a stamp from after they left: the commit's
// dates are older than the row in it. A stamp from a clock ahead of now
// says nothing.
func (s *rosterState) rowAfterLeft(actor string, d rosterDoc, now int64) bool {
	if !s.orgless || actor == "" || d.HLC == "" || !s.left(actor) {
		return false
	}
	at := stampTime(d)
	return at <= now && s.leftBefore(actor, at)
}

// stampTime is the wall time of d's stamp in unix seconds, 0 when it has
// none that can be read.
func stampTime(d rosterDoc) int64 {
	h, err := hlc.Parse(d.HLC)
	if err != nil || h.Wall.IsZero() {
		return 0
	}
	return h.Wall.Unix()
}

// noteLeft keeps leftSince in step with the roster after commit c changed
// it: a person c marks as left did so at c's committer time, one it brings
// back is no longer there. A compaction's snapshot says who left, not when:
// the stamp of the row that says so does. ids are the actors c's changes
// are about.
func (s *rosterState) noteLeft(c replayCommit, ids map[string]bool) {
	for id := range ids {
		if !s.left(id) {
			delete(s.leftSince, id)
			continue
		}
		if _, known := s.leftSince[id]; known {
			continue
		}
		at := c.at
		if c.snapshot {
			if t := s.leftStamp(id); t > 0 {
				at = min(at, t)
			}
		}
		if s.leftSince == nil {
			s.leftSince = map[string]int64{}
		}
		s.leftSince[id] = at
	}
}

// leftStamp is the time of the latest write of the rows that say actor
// left (their stints, else their roster entry), 0 when none can be read.
func (s *rosterState) leftStamp(actor string) int64 {
	at := int64(0)
	for _, d := range s.byTable(schema.TableActorPeriods) {
		if d.ActorID == actor {
			at = max(at, stampTime(d))
		}
	}
	if at > 0 {
		return at
	}
	for _, d := range s.actorIdx().byID[actor] {
		at = max(at, stampTime(d))
	}
	return at
}

// leftSubject adds the actor a roster row file at p is about to ids: the
// row before a change (old) and after it (next) may name different ones.
func leftSubject(ids map[string]bool, p string, docs ...rosterDoc) {
	for _, d := range docs {
		id := ""
		switch tableOfPath(p) {
		case schema.TableActors:
			id = d.ID
		case schema.TableActorPeriods:
			id = d.ActorID
		}
		if id != "" {
			ids[id] = true
		}
	}
}

// commitTime is the earliest unix time commit c by actor can have been made
// at (see the file comment). The commits c is built on are read from git
// only for a person who left, or whose role changed, whose commit is not
// already later than that by its own committer date.
func (b *Backend) commitTime(ctx context.Context, a *authority, c replayCommit, actor string) (int64, error) {
	st := a.state
	if actor == "" || (!(st.left(actor) && !st.leftBefore(actor, c.at)) && !st.roleChangedSince(actor, c.at)) {
		return c.at, nil
	}
	if c.earliest > 0 {
		if by := st.actorOf(c.author); !st.left(by) && len(st.roles[by]) <= 1 {
			return c.at, nil
		}
		return max(c.at, c.earliest), nil
	}
	if a.times == nil {
		times, err := b.leftCommitTimes(ctx, st, a.goal)
		if err != nil {
			return 0, err
		}
		a.times = times
	}
	return max(c.at, a.times[c.id]), nil
}

// builtTimes works out replayCommit.earliest while a whole history goes by,
// oldest first: the rules of leftCommitTimes without its git log (#102).
type builtTimes struct {
	now int64
	on  map[string]int64 // commit ─▶ the latest committer date of it and what it is built on
}

// note sets earliest of the next commits; a nil t leaves them as they are.
func (t *builtTimes) note(commits []replayCommit) {
	if t == nil {
		return
	}
	for i := range commits {
		c := &commits[i]
		on := int64(0)
		for _, p := range c.parents {
			on = max(on, t.on[p])
		}
		c.earliest = max(c.authored, c.at, on)
		if c.at <= t.now {
			on = max(on, c.at)
		}
		t.on[c.id] = on
	}
}

// leftCommitTimes is commitTime's answer for every commit up to tip by a
// person who left or had more than one role: the latest of its author and committer dates and the
// committer dates of all commits it is built on. A date ahead of this
// machine's clock is a wrong clock, so it says nothing about the commits
// built on it.
func (b *Backend) leftCommitTimes(ctx context.Context, st *rosterState, tip string) (map[string]int64, error) {
	now := b.clockNow().Unix()
	built := map[string]int64{} // commit ─▶ the latest committer date of it and what it is built on
	timed := map[string]bool{}  // author email ─▶ left, or had more than one role
	out := map[string]int64{}
	args := []string{"log", "--reverse", "--topo-order", "--format=%H %at %ct %ae%x00%P", tip, "--"}
	err := b.git.stream(ctx, call{dir: b.work, args: args}, '\n', func(rec []byte) error {
		head, parents, ok := strings.Cut(string(rec), "\x00")
		f := strings.SplitN(head, " ", 4)
		if !ok || len(f) < 4 {
			return nil
		}
		authored, aerr := strconv.ParseInt(f[1], 10, 64)
		committed, cerr := strconv.ParseInt(f[2], 10, 64)
		if aerr != nil || cerr != nil {
			return errs.New(errs.Internal, "git: commit "+f[0]+" has no readable date")
		}
		on := int64(0)
		for _, p := range strings.Fields(parents) {
			on = max(on, built[p])
		}
		email := strings.ToLower(f[3])
		asked, seen := timed[email]
		if !seen {
			actor := st.actorOf(email)
			asked = st.left(actor) || len(st.roles[actor]) > 1
			timed[email] = asked
		}
		if asked {
			out[f[0]] = max(authored, committed, on)
		}
		if committed <= now {
			on = max(on, committed)
		}
		built[f[0]] = on
		return nil
	})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: read when the store's commits were made", err)
	}
	return out, nil
}

// clockNow is the clock lore dates commits with, else the machine's.
func (b *Backend) clockNow() time.Time {
	if b.cfg.now != nil {
		return b.cfg.now()
	}
	return time.Now()
}

// lastStintContractors adds to contractors the people with no open stint
// whose last one was a contractor's. Why: a store with no org folder is
// checked with the roster as it is now, and what they committed there has
// the verdict it had while they were in the org.
func lastStintContractors(periods []rosterDoc, contractors map[string]bool) {
	last := map[string]rosterDoc{}
	open := map[string]bool{}
	for _, d := range periods {
		if d.EndedOn == "" {
			open[d.ActorID] = true
			continue
		}
		was, ok := last[d.ActorID]
		if !ok || slices.Compare([]string{was.EndedOn, was.StartedOn}, []string{d.EndedOn, d.StartedOn}) <= 0 {
			last[d.ActorID] = d
		}
	}
	for id, d := range last {
		if !open[id] && d.Type == schema.PeriodTypeContractor {
			contractors[id] = true
		}
	}
}
