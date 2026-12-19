package git

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/schema"
)

// The scans the roster index replaced (devco:D-1116), kept here as the
// reference the property test holds the index to: the same answer for
// every question on random rosters, commits and roster changes.

// refTable lists the live rows of table in s.docs, in path order, built
// from nothing.
func refTable(s *rosterState, table string) []rosterDoc {
	var out []rosterDoc
	for _, p := range slices.Sorted(maps.Keys(s.docs)) {
		if d := s.docs[p]; !d.deleted() && tableOfPath(p) == table {
			out = append(out, d)
		}
	}
	return out
}

func refName(s *rosterState, actor string) string {
	for _, d := range refTable(s, schema.TableActors) {
		if d.ID == actor && d.DisplayName != "" {
			return d.DisplayName
		}
	}
	return actor
}

func refKnown(s *rosterState, actor string) bool {
	return slices.ContainsFunc(refTable(s, schema.TableActors), func(d rosterDoc) bool { return d.ID == actor })
}

func refPeriod(s *rosterState, ok func(rosterDoc) bool) bool {
	return slices.ContainsFunc(refTable(s, schema.TableActorPeriods), ok)
}

// refActorOf is every actor the email names (keys in path order, then
// contacts in path order), then the live admin among them, else one not
// left, else the first (devco:D-1165).
func refActorOf(s *rosterState, email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return ""
	}
	var cands []string
	for _, d := range refTable(s, schema.TableActors) {
		if slices.Contains(d.humanEmails(), email) && !slices.Contains(cands, d.ID) {
			cands = append(cands, d.ID)
		}
	}
	for _, d := range refTable(s, schema.TableActorContacts) {
		if strings.EqualFold(d.ValueNorm, email) && d.ActorID != "" && !slices.Contains(cands, d.ActorID) {
			cands = append(cands, d.ActorID)
		}
	}
	left := func(a string) bool {
		if slices.ContainsFunc(refTable(s, schema.TableActors), func(d rosterDoc) bool { return d.ID == a && d.Status == schema.ActorStatusLeft }) {
			return true
		}
		return refPeriod(s, func(d rosterDoc) bool { return d.ActorID == a }) && !refPeriod(s, func(d rosterDoc) bool { return d.ActorID == a && d.EndedOn == "" })
	}
	admin := func(a string) bool {
		return refPeriod(s, func(d rosterDoc) bool { return d.ActorID == a && d.EndedOn == "" && d.OrgRole == orgRoleAdmin })
	}
	for _, a := range cands {
		if admin(a) && !left(a) {
			return a
		}
	}
	for _, a := range cands {
		if !left(a) {
			return a
		}
	}
	if len(cands) > 0 {
		return cands[0]
	}
	return ""
}

func refOwns(s *rosterState, actor, agent string) bool {
	return slices.ContainsFunc(refTable(s, schema.TableActors), func(d rosterDoc) bool { return d.ID == agent && d.Owner == actor })
}

func refOwnsIn(s *rosterState, c replayCommit, actor, agent string, docOf func(string) (rosterDoc, bool)) bool {
	if refOwns(s, actor, agent) {
		return true
	}
	if refKnown(s, agent) {
		return false
	}
	for _, f := range c.changes {
		if tableOfPath(f.path) != schema.TableActors || zeroBlob(f.newBlob) || !zeroBlob(f.oldBlob) {
			continue
		}
		if d, ok := docOf(f.newBlob); ok && d.ID == agent && d.Owner == actor && d.ID != actor {
			return true
		}
	}
	return false
}

func refAuthorIDs(s *rosterState, c replayCommit, actor string) []string {
	if actor == "" {
		return nil
	}
	out := []string{actor}
	email := strings.ToLower(strings.TrimSpace(c.author))
	if email == "" {
		return out
	}
	for _, d := range refTable(s, schema.TableActors) {
		if !slices.Contains(out, d.ID) && slices.Contains(d.humanEmails(), email) {
			out = append(out, d.ID)
		}
	}
	for _, d := range refTable(s, schema.TableActorContacts) {
		if d.ActorID != "" && !slices.Contains(out, d.ActorID) && strings.EqualFold(d.ValueNorm, email) {
			out = append(out, d.ActorID)
		}
	}
	return out
}

func refActorRowIn(s *rosterState, c replayCommit, id string, docOf func(string) (rosterDoc, bool)) (rosterDoc, bool) {
	for _, d := range refTable(s, schema.TableActors) {
		if d.ID == id {
			return d, true
		}
	}
	for _, f := range c.changes {
		if tableOfPath(f.path) != schema.TableActors || zeroBlob(f.newBlob) || !zeroBlob(f.oldBlob) {
			continue
		}
		if d, ok := docOf(f.newBlob); ok && d.ID == id {
			return d, true
		}
	}
	return rosterDoc{}, false
}

func refOwnAutoKey(s *rosterState, key string, actors []string) bool {
	rest, ok := strings.CutPrefix(key, agentAutoKeyPrefix)
	if !ok {
		return false
	}
	hex := rest[strings.LastIndexByte(rest, '/')+1:]
	if len(hex) < minAutoKeyHex || strings.Trim(hex, "0123456789abcdef") != "" {
		return false
	}
	named := ""
	for _, d := range refTable(s, schema.TableActors) {
		if _, idHex, found := strings.Cut(d.ID, "_"); found && strings.HasPrefix(idHex, hex) {
			if named != "" && named != d.ID {
				return false
			}
			named = d.ID
		}
	}
	return named != "" && slices.Contains(actors, named)
}

func refAuthorsOwn(s *rosterState, c replayCommit, authors []string, w string, docOf func(string) (rosterDoc, bool)) bool {
	if slices.Contains(authors, w) {
		return true
	}
	for _, a := range authors {
		if refOwnsIn(s, c, a, w, docOf) {
			return true
		}
	}
	d, ok := refActorRowIn(s, c, w, docOf)
	return ok && d.Owner == "" && refOwnAutoKey(s, d.StableKey, authors)
}

// indexWorld makes random rosters and commits for the property test: a
// few actor ids sharing hex prefixes (so detected-agent keys can name one
// actor or two), a few e-mails, owners, contacts and stints.
type indexWorld struct {
	r      *rand.Rand
	ids    []string
	emails []string
	blobs  map[string]rosterDoc
	n      int
}

func (w *indexWorld) pick(l []string) string { return l[w.r.IntN(len(l))] }

func (w *indexWorld) maybe(l []string) string {
	if w.r.IntN(4) == 0 {
		return ""
	}
	return w.pick(l)
}

// doc is a random row of table.
func (w *indexWorld) doc(table string) rosterDoc {
	d := rosterDoc{ID: w.pick(w.ids)}
	switch table {
	case schema.TableActors:
		switch w.r.IntN(3) {
		case 0:
			d.StableKey = "human:" + strings.ToUpper(w.pick(w.emails)[:1]) + w.pick(w.emails)[1:]
		case 1:
			d.StableKey = fmt.Sprintf("%s%s/%s", agentAutoKeyPrefix, w.pick([]string{"codex", "tool"}), strings.TrimPrefix(w.pick(w.ids), "act_")[:6+w.r.IntN(3)])
		}
		if w.r.IntN(3) == 0 {
			d.KeyAliases = aliasList{"human:" + w.pick(w.emails)}
		}
		d.Owner = w.maybe(w.ids)
		d.DisplayName = w.maybe([]string{"Ann", "Bo", "Cy via codex"})
	case schema.TableActorContacts:
		d.ID = fmt.Sprintf("acn_%d", w.r.IntN(12))
		d.ActorID = w.maybe(w.ids)
		d.ValueNorm = w.pick(w.emails)
		if w.r.IntN(5) == 0 {
			d.ValueNorm = strings.ToUpper(d.ValueNorm)
		}
	case schema.TableActorPeriods:
		d.ID = fmt.Sprintf("apd_%d", w.r.IntN(12))
		d.ActorID = w.maybe(w.ids)
		d.OrgRole = w.pick([]string{orgRoleAdmin, "member", ""})
		d.Type = w.pick([]string{schema.PeriodTypeContractor, "employee", ""})
		d.EndedOn = w.pick([]string{"", "", "2026-01-02"})
	}
	if w.r.IntN(10) == 0 {
		d.Deleted = json.RawMessage("true")
	}
	return d
}

// path is a random row file path of table for d.
func (w *indexWorld) path(table string, d rosterDoc) string {
	return w.pick([]string{"org", "web", "a/b"}) + "/" + table + "/" + d.ID + ".json"
}

// commit is a random commit: new and changed actor rows, notes, removals.
func (w *indexWorld) commit() replayCommit {
	c := replayCommit{author: w.pick(w.emails)}
	for range 1 + w.r.IntN(8) {
		table := w.pick([]string{schema.TableActors, schema.TableActors, schema.TableMemories, schema.TableActorContacts})
		d := w.doc(table)
		w.n++
		blob := fmt.Sprintf("%040x", w.n)
		w.blobs[blob] = d
		f := fileChange{path: w.path(table, d), oldBlob: strings.Repeat("0", 40), newBlob: blob}
		switch w.r.IntN(5) {
		case 0:
			f.oldBlob = fmt.Sprintf("%040x", w.n+1<<20) // a change of an existing file
		case 1:
			f.newBlob = strings.Repeat("0", 40) // a removal
		}
		c.changes = append(c.changes, f)
	}
	return c
}

// TestRosterIndexAnswersAsTheScansD1116 (bug hunt H-380): the roster
// index and the per-commit actor index give the very answers the scans
// they replaced gave, on random rosters changed row by row (the table
// lists kept in place of a rebuild) and random commits asked in turns.
func TestRosterIndexAnswersAsTheScansD1116(t *testing.T) {
	t.Parallel()
	for seed := range uint64(200) {
		w := &indexWorld{r: rand.New(rand.NewPCG(seed, 1116)), blobs: map[string]rosterDoc{}}
		w.ids = []string{"act_0a1b2c3d4e", "act_0a1b2c9999", "act_77aa88bb99", "act_ff00ff00ff", "act_ff00aa0000", "act_123456789a"}
		w.emails = []string{"ann@acme.example", "bo@acme.example", "cy@acme.example", "dee@acme.example"}
		docOf := func(sha string) (rosterDoc, bool) { d, ok := w.blobs[sha]; return d, ok }
		s := newRosterState()
		var paths []string
		commits := []replayCommit{w.commit(), w.commit(), w.commit()}
		for step := range 40 {
			// change the roster: a row set or dropped (the replay's own way)
			table := w.pick([]string{schema.TableActors, schema.TableActorContacts, schema.TableActorPeriods, schema.TableMemories})
			if len(paths) > 0 && w.r.IntN(4) == 0 {
				s.dropDoc(w.pick(paths))
			} else {
				d := w.doc(table)
				p := w.path(table, d)
				paths = append(paths, p)
				s.setDoc(p, d)
			}
			if w.r.IntN(3) != 0 {
				continue // several changes between questions, as in a commit
			}
			for _, table := range []string{schema.TableActors, schema.TableActorContacts, schema.TableActorPeriods, schema.TableMemories} {
				if got, want := s.byTable(table), refTable(s, table); !slices.EqualFunc(got, want, func(a, b rosterDoc) bool {
					return a.ID == b.ID && a.Owner == b.Owner && a.StableKey == b.StableKey && a.ActorID == b.ActorID && a.EndedOn == b.EndedOn
				}) {
					t.Fatalf("seed %d step %d: byTable(%s) = %d rows, a rebuild gives %d", seed, step, table, len(got), len(want))
				}
			}
			at := fmt.Sprintf("seed %d step %d", seed, step)
			if got, want := s.hasAdmin(), refPeriod(s, func(d rosterDoc) bool { return d.EndedOn == "" && d.OrgRole == orgRoleAdmin }); got != want {
				t.Fatalf("%s: hasAdmin = %v, want %v", at, got, want)
			}
			for _, e := range append(slices.Clone(w.emails), "", " ANN@acme.example ", "nobody@acme.example") {
				if got, want := s.actorOf(e), refActorOf(s, e); got != want {
					t.Fatalf("%s: actorOf(%q) = %q, want %q", at, e, got, want)
				}
			}
			for _, a := range append(slices.Clone(w.ids), "", "act_nobody") {
				if got, want := s.name(a), refName(s, a); got != want {
					t.Fatalf("%s: name(%s) = %q, want %q", at, a, got, want)
				}
				if got, want := s.known(a), refKnown(s, a); got != want {
					t.Fatalf("%s: known(%s) = %v, want %v", at, a, got, want)
				}
				if got, want := s.isAdmin(a), refPeriod(s, func(d rosterDoc) bool { return d.ActorID == a && d.EndedOn == "" && d.OrgRole == orgRoleAdmin }); got != want {
					t.Fatalf("%s: isAdmin(%s) = %v, want %v", at, a, got, want)
				}
				if got, want := s.contractor(a), refPeriod(s, func(d rosterDoc) bool {
					return d.ActorID == a && d.EndedOn == "" && d.Type == schema.PeriodTypeContractor
				}); got != want {
					t.Fatalf("%s: contractor(%s) = %v, want %v", at, a, got, want)
				}
				for _, b := range append(slices.Clone(w.ids), "") {
					if got, want := s.owns(a, b), refOwns(s, a, b); got != want {
						t.Fatalf("%s: owns(%s, %s) = %v, want %v", at, a, b, got, want)
					}
				}
			}
			// the commits are asked in turns: the per-commit index never
			// answers for another commit
			for range 3 {
				c := commits[w.r.IntN(len(commits))]
				actor := s.actorOf(c.author)
				if got, want := s.authorIDs(c, actor), refAuthorIDs(s, c, actor); !slices.Equal(got, want) {
					t.Fatalf("%s: authorIDs(%s) = %v, want %v", at, c.author, got, want)
				}
				authors := refAuthorIDs(s, c, actor)
				for _, wr := range append(slices.Clone(w.ids), "act_nobody") {
					for _, a := range append(slices.Clone(w.ids), "") {
						if got, want := s.ownsIn(c, a, wr, docOf), refOwnsIn(s, c, a, wr, docOf); got != want {
							t.Fatalf("%s: ownsIn(%s, %s) = %v, want %v", at, a, wr, got, want)
						}
					}
					gd, gok := s.actorRowIn(c, wr, docOf)
					wd, wok := refActorRowIn(s, c, wr, docOf)
					if gok != wok || gd.ID != wd.ID || gd.Owner != wd.Owner || gd.StableKey != wd.StableKey {
						t.Fatalf("%s: actorRowIn(%s) = %v %+v, want %v %+v", at, wr, gok, gd, wok, wd)
					}
					if got, want := s.authorsOwn(c, authors, wr, docOf), refAuthorsOwn(s, c, authors, wr, docOf); got != want {
						t.Fatalf("%s: authorsOwn(%v, %s) = %v, want %v", at, authors, wr, got, want)
					}
				}
			}
		}
	}
}

// TestBigCommitIsCheckedInLinearTimeD1116 (bug hunt H-380): a member's
// commit of n new rows whose writer is not on the roster (and n actor rows
// of agents it registers) reads each changed file's row a bounded number
// of times while every file is checked. Before, ownsIn and actorRowIn
// scanned every change of the commit again for each file and each writer
// it named: n² reads (here over 300,000), 50 s of a laptop's first replay.
func TestBigCommitIsCheckedInLinearTimeD1116(t *testing.T) {
	t.Parallel()
	const n = 400
	blobs := map[string]rosterDoc{}
	reads := 0
	docOf := func(sha string) (rosterDoc, bool) {
		reads++
		d, ok := blobs[sha]
		return d, ok
	}
	s := newRosterState()
	s.setDoc("org/actors/act_00000000000a.json", rosterDoc{ID: "act_00000000000a", StableKey: "human:ada@acme.example"})
	s.setDoc("org/actors/act_00000000000b.json", rosterDoc{ID: "act_00000000000b", StableKey: "human:bob@acme.example"})
	s.setDoc("org/actor_periods/apd_a.json", rosterDoc{ID: "apd_a", ActorID: "act_00000000000a", OrgRole: orgRoleAdmin})
	s.setDoc("org/actor_periods/apd_b.json", rosterDoc{ID: "apd_b", ActorID: "act_00000000000b", OrgRole: "member"})
	zero := strings.Repeat("0", 40)
	c := replayCommit{id: "c1", author: "bob@acme.example"}
	for i := range n {
		agent := fmt.Sprintf("act_a9e%09x", i)
		ab, nb := fmt.Sprintf("%040x", 2*i+1), fmt.Sprintf("%040x", 2*i+2)
		blobs[ab] = rosterDoc{ID: agent, Owner: "act_00000000000b", StableKey: "agent:auto/codex/00000000000b"}
		blobs[nb] = rosterDoc{ID: fmt.Sprintf("mem_%09x", i), UpdatedBy: "act_5eedf00d0000", CreatedBy: "act_5eedf00d0000", HLC: fmt.Sprintf("h%d", i)}
		c.changes = append(c.changes, fileChange{path: "web/actors/" + agent + ".json", oldBlob: zero, newBlob: ab},
			fileChange{path: fmt.Sprintf("web/memories/mem_%09x.json", i), oldBlob: zero, newBlob: nb})
	}
	actor := s.authorActor(c, docOf)
	if actor != "act_00000000000b" {
		t.Fatalf("authorActor = %q, want Bob", actor)
	}
	reads = 0
	credited := 0
	for _, f := range c.changes {
		reason, credit := s.fileRefusal(c, actor, f, docOf)
		if reason != "" {
			t.Fatalf("%s held back: %s", f.path, reason)
		}
		if credit {
			credited++
		}
	}
	if credited != n {
		t.Errorf("%d notes read with the author credited, want %d (their writer is not on the roster)", credited, n)
	}
	if limit := 4 * len(c.changes); reads > limit {
		t.Errorf("checking a commit of %d files read %d row versions, want at most %d (one index of the commit, not a scan per file)", len(c.changes), reads, limit)
	}
}
