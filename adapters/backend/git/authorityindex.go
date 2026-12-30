package git

// authorityindex.go — the roster replay's lookups by key (bug hunt
// H-380, devco:D-1116). The checks of every row file of every commit ask
// the roster "is this actor known, whose agent is it, which actors is
// this e-mail, is this actor an admin", and H-378's authorship rule also
// asks "which actor row does this commit add". Each answer listed the
// roster table again, and the commit's own question scanned every change
// of the commit with a path split per change: a commit of n row files
// whose rows name a writer other than the author cost n² path splits.
// A batch of thousands of rows (a member's import, a re-signed agent
// history) made the first replay after an upgrade 50 s on a laptop.
//
// Now each roster state keeps its actors and stints indexed by key, built
// once from the table and dropped only when that table changes, and the
// replay keeps the actor rows a commit adds indexed by id once per
// commit. The verdicts are the same: each index answers exactly what the
// scan it replaces answered, in the same order where order matters (the
// first row in path order, the first change in commit order).

import (
	"slices"
	"strings"
	"sync"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/schema"
)

// actorIndex is the actors and actor_contacts tables of one roster state
// by key. Built by rosterState.actorIdx; never changed after.
type actorIndex struct {
	// byID is each actor id's rows, in path order
	byID map[string][]rosterDoc
	// owned holds agent+"\x00"+owner for every actors row ("" owner too)
	owned map[string]bool
	// byEmail is, per lower-case e-mail, the ids of the actors rows whose
	// key (or an earlier key) is that e-mail, in path order
	byEmail map[string][]string
	// byContact is, per lower-case contact value, the actor ids of the
	// actor_contacts rows with that value, in path order
	byContact map[string][]string
	// merged is, per actor merged into another and marked gone since, the
	// actor that stays (the end of the chain); mergedFrom is the reverse,
	// in path order (devco:D-1183)
	merged     map[string]string
	mergedFrom map[string][]string
	// autoKeys keeps ownAutoKey's answer per detected-agent key hex
	autoKeys map[string]string
}

// periodIndex is the actor_periods table of one roster state by actor.
type periodIndex struct {
	anyAdmin    bool            // an open admin stint exists
	admins      map[string]bool // actors with an open admin stint
	contractors map[string]bool // actors with an open contractor stint (or, in a store with no org folder, whose last one was)
	open        map[string]bool // actors with any stint: whether one is open
}

// actorIdx is the actor index of s's roster, built on first use.
func (s *rosterState) actorIdx() *actorIndex {
	if s.actors != nil {
		return s.actors
	}
	x := &actorIndex{byID: map[string][]rosterDoc{}, owned: map[string]bool{}, byEmail: map[string][]string{},
		byContact: map[string][]string{}, autoKeys: map[string]string{}, merged: map[string]string{}, mergedFrom: map[string][]string{}}
	for _, d := range s.byTable(schema.TableActors) {
		x.byID[d.ID] = append(x.byID[d.ID], d)
		x.owned[d.ID+"\x00"+d.Owner] = true
		for _, e := range d.humanEmails() {
			if !slices.Contains(x.byEmail[e], d.ID) {
				x.byEmail[e] = append(x.byEmail[e], d.ID)
			}
		}
	}
	x.followMerges(s.byTable(schema.TableActors))
	for _, d := range s.byTable(schema.TableActorContacts) {
		if d.ActorID == "" {
			continue
		}
		k := strings.ToLower(d.ValueNorm)
		x.byContact[k] = append(x.byContact[k], d.ActorID)
	}
	s.actors = x
	return x
}

// followMerges fills merged and mergedFrom from the actors rows, and lets
// the actor that stays own the agents of the ones merged into it. A row
// back on the roster after its merge (not marked gone) is itself again,
// and so is one whose target the roster does not hold; a chain that loops
// stops at the first actor seen twice.
func (x *actorIndex) followMerges(actors []rosterDoc) {
	next := map[string]string{}
	for _, d := range actors {
		if d.MergedInto != "" && gone(d.Status) && len(x.byID[d.MergedInto]) > 0 {
			next[d.ID] = d.MergedInto
		}
	}
	if len(next) == 0 {
		return
	}
	for _, d := range actors {
		end, seen := d.ID, map[string]bool{d.ID: true}
		for to, ok := next[end]; ok && !seen[to]; to, ok = next[end] {
			end, seen[to] = to, true
		}
		if end != d.ID && x.merged[d.ID] == "" {
			x.merged[d.ID] = end
			x.mergedFrom[end] = append(x.mergedFrom[end], d.ID)
		}
	}
	for _, d := range actors {
		if end := x.merged[d.Owner]; end != "" {
			x.owned[d.ID+"\x00"+end] = true
		}
	}
}

// periodIdx is the stint index of s's roster, built on first use.
func (s *rosterState) periodIdx() *periodIndex {
	if s.periods != nil {
		return s.periods
	}
	x := &periodIndex{admins: map[string]bool{}, contractors: map[string]bool{}, open: map[string]bool{}}
	periods := s.byTable(schema.TableActorPeriods)
	for _, d := range periods {
		x.open[d.ActorID] = x.open[d.ActorID] || d.EndedOn == ""
		if d.EndedOn != "" {
			continue
		}
		if d.OrgRole == orgRoleAdmin {
			x.anyAdmin = true
			x.admins[d.ActorID] = true
		}
		if d.Type == schema.PeriodTypeContractor {
			x.contractors[d.ActorID] = true
		}
	}
	if s.orgless {
		lastStintContractors(periods, x.contractors)
	}
	s.periods = x
	return x
}

// tableChanged keeps s's table lists and indexes in step with the row at
// p, now d (live false: removed or a tombstone). The lists change in place
// of a rebuild (copy on write: a list byTable handed out stays as it was),
// and only the indexes built from p's table are dropped. Why (devco:
// D-1116): a commit of many roster rows rebuilt every table list once per
// file when the next file's checks asked for one.
func (s *rosterState) tableChanged(p string, d rosterDoc, live bool) {
	t := tableOfPath(p)
	switch t {
	case schema.TableActors, schema.TableActorContacts:
		s.actors = nil
	case schema.TableActorPeriods:
		s.periods = nil
	}
	if s.tables == nil {
		return
	}
	paths, docs := s.tablePaths[t], s.tables[t]
	i, found := slices.BinarySearch(paths, p)
	switch {
	case found && live:
		docs = slices.Clone(docs)
		docs[i] = d
	case found:
		paths = slices.Delete(slices.Clone(paths), i, i+1)
		docs = slices.Delete(slices.Clone(docs), i, i+1)
	case live:
		paths = slices.Insert(slices.Clip(paths), i, p)
		docs = slices.Insert(slices.Clip(docs), i, d)
	default:
		return
	}
	s.tablePaths[t], s.tables[t] = paths, docs
}

// commitActors is the actors rows one commit adds (a new file, not a
// change of an existing one), by id in the order of its changes.
type commitActors struct {
	first *fileChange // the commit's first change: which commit this is
	n     int
	added map[string][]rosterDoc
}

// addedActors is the actors rows commit c adds, by id: read from its
// changes once per commit (kept for the commit the replay is deciding),
// never once per file. Why (devco:D-1116): ownsIn and actorRowIn scanned
// every change of the commit for each file and each writer it names.
func (s *rosterState) addedActors(c replayCommit, docOf func(string) (rosterDoc, bool)) map[string][]rosterDoc {
	if len(c.changes) == 0 {
		return nil
	}
	if s.commit.first == &c.changes[0] && s.commit.n == len(c.changes) {
		return s.commit.added
	}
	added := map[string][]rosterDoc{}
	for _, f := range c.changes {
		if zeroBlob(f.newBlob) || !zeroBlob(f.oldBlob) || tableOfPath(f.path) != schema.TableActors {
			continue
		}
		if d, ok := docOf(f.newBlob); ok {
			added[d.ID] = append(added[d.ID], d)
		}
	}
	s.commit = commitActors{first: &c.changes[0], n: len(c.changes), added: added}
	return added
}

// heldFiles is the held and credited row files of one folder of a
// replay: path ─▶ the folder-relative path (rowfs Folder.FileRel).
type heldFiles struct {
	held, credited map[string]string
}

// heldIndex is a replay's held and credited files by folder, for one
// layout (heldIn).
type heldIndex struct {
	layout rowfs.Layout
	by     map[string]*heldFiles
}

// heldIndexMu guards every replay's heldIdx: the folders of one clone
// read the replay they share at once (engine RefreshAll).
var heldIndexMu sync.Mutex

// heldIn is a's held and credited row files of folder f, split once per
// replay. Why (devco:D-1116): each folder's read split every held and
// credited path of the whole store to find its own (heldRecheck, a full
// read), so a store of 22 folders whose big commits left thousands of
// credited rows split each path 22 times or more on every cold read. A
// replay is not changed once it is read (replayOverHeld carries a copy
// on), and replayOver drops the index of the one it carries on.
func (a *authority) heldIn(f *rowfs.Folder) *heldFiles {
	heldIndexMu.Lock()
	defer heldIndexMu.Unlock()
	x := a.heldIdx
	if x == nil || x.layout != f.Layout() {
		x = &heldIndex{layout: f.Layout(), by: map[string]*heldFiles{}}
		of := func(folder string) *heldFiles {
			h := x.by[folder]
			if h == nil {
				h = &heldFiles{held: map[string]string{}, credited: map[string]string{}}
				x.by[folder] = h
			}
			return h
		}
		for p := range a.held {
			if folder, rel, ok := x.layout.SplitRowPath(p); ok {
				of(folder).held[p] = rel
			}
		}
		for p := range a.credited {
			if folder, rel, ok := x.layout.SplitRowPath(p); ok {
				of(folder).credited[p] = rel
			}
		}
		a.heldIdx = x
	}
	if h := x.by[f.Name()]; h != nil {
		return h
	}
	return &heldFiles{}
}

// dropHeldIndex forgets a's heldIn index: replayOver is changing a.
func (a *authority) dropHeldIndex() {
	heldIndexMu.Lock()
	a.heldIdx = nil
	heldIndexMu.Unlock()
}
