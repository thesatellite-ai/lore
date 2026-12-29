package git

// authority.go — every reader checks who may change the roster (devco
// R-5, R-6, R-18; coordinator decision C30). A store clone is plain git:
// anyone with push access can commit any file, with or without lore. The
// writer's own lore refuses a member's roster change and a leaver's
// write, but a hand-made commit skipped that check and every teammate's
// lore believed it (a member made himself admin; a member offboarded a
// teammate; a person already offboarded kept adding company notes).
//
//	read of a clone ─▶ authorityOf(HEAD): replay the store's commits
//	  oldest first (a merge: only what it changes itself),
//	  keeping the roster as the accepted commits left it
//	  ┌ commit author (git author email ─▶ actor via stable_key/contacts)
//	  │   left at that point (offboarded, no open stint) ─▶ every row the
//	  │     commit changes is held back
//	  │   not an admin, and the commit changes a stint (actor_periods),
//	  │     another person's actor or contact row, or an invite not
//	  │     theirs ─▶ held back
//	  │   not an admin nor a lead of the project, and the commit changes
//	  │     who is on a project or team (project_members, teams; their
//	  │     own row too) beyond what their pending invite names ─▶ held
//	  │     back (devco D-328)
//	  └ otherwise accepted: its files become the trusted version
//	─▶ readCommits / Get serve a held file as its last accepted version
//	   (or not at all when no commit of it was accepted): not in lists,
//	   not rendered, not in the agent's context
//	─▶ Held() names each one (file, commit, author, why) for sync and
//	   doctor; an accepted commit that touches the file later (an admin
//	   making the change themselves, or reverting it) ends the hold
//
// The same replay checks every row file a commit changes (devco R-4,
// R-15, round-6 follow-up; coordinator decision C35):
//
//	  ┌ the writer a row states (updated_by; created_by and
//	  │   created_by_actor_id on a new file) is not the commit's author,
//	  │   not an agent the author runs, and the row is not a version the
//	  │   stated writer committed before, same stamp (_hlc) and same
//	  │   content (a conflict settled with `lore sync resolve`, a partial
//	  │   push or a revert carries another person's edit with its stamp;
//	  │   devco D-329):
//	  │     a roster, membership or project row (authority-gated), or an
//	  │       author not on the roster ─▶ that file is held back
//	  │     any other row (a memory, a rule, a task…) by a member ─▶ read,
//	  │       with the commit's author credited as its writer (updated_by,
//	  │       and created_by on a new file, rewritten on read): a
//	  │       teammate's plain-git hand edit keeps working, and the
//	  │       borrowed name is never shown as the writer
//	  └ the author's open stint is a contractor's and the file is neither
//	      one of their own roster rows nor in a folder that holds one of
//	      their projects ─▶ that file is held back
//
// A merge commit is checked like any other for what it changes itself
// (authoritymerge.go, devco:D-1184): a file whose version neither parent
// had, unless it is lore's own row merge of the two, and a file where it
// dropped a parent's change.
// A store with no org folder (a client store) is checked against the
// roster of its org's store (SetRosterSource): the contractor wall and
// the stated writer, with that roster as it is now and the role the author
// had when they committed (authorityrole.go), and what a person committed
// after their last stint ended (authorityleft.go).
//
// Cost: one `git log` of the whole history and one `git cat-file
// --batch` of every row version, once per clone; the result is kept in
// memory for the process and on disk in the clone's git folder
// (authoritydisk.go), keyed by HEAD, the org roster's HEAD and the lore
// binary. A later process at the same HEAD reads it back; a HEAD whose
// first-parent line holds the saved HEAD (a write, a fast-forward pull,
// the merge a sync makes) replays only the new commits, in the order a
// full replay would (replayRangeAfter); a rewrite, a HEAD that reaches the
// saved one only through a merge's other side, or a new org roster
// replays it all (devco:D-797: a 5,000-row folder paid 0.3 s on every
// command; devco:D-999: every sync merge paid a full replay). The replay
// also records each change to the org file (lore-org.yaml), so the org
// file check reads them from here (OrgFileChanges), never with a walk of
// its own.
//
// While the roster has no admin yet (a personal store, or an org's first
// commits) every change is accepted. Git authorship can be forged by
// anyone who can push: this raises the bar, it is not proof (signed
// changes are a separate feature).

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/actorsource"
	"github.com/thesatellite-ai/lore/logic/teamprofile"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// HeldChange is one row file a reader holds back because the commit that
// last changed it had no authority to (Backend.Held).
type HeldChange struct {
	Path   string // root-relative file path
	Table  string // the row's table (folder name)
	ID     string // the row id (file name without .json)
	Commit string // the refused commit (full id)
	Author string // its git author email
	Reason string // why, in plain words
}

// Short is the refused commit's abbreviated id.
func (h HeldChange) Short() string {
	if len(h.Commit) > shortCommitLen {
		return h.Commit[:shortCommitLen]
	}
	return h.Commit
}

// shortCommitLen is how many hex digits a printed commit id keeps.
const shortCommitLen = 7

// orgRoleAdmin is the org_role value of an admin stint (ops/team
// OrgRoleAdmin; an L3 adapter cannot import ops).
const orgRoleAdmin = "admin"

// humanKeyPrefix starts a person's actors.stable_key ("human:<email>").
const humanKeyPrefix = "human:"

// zeroBlob is git's all-zero object id: the file is absent on that side.
func zeroBlob(sha string) bool { return strings.Trim(sha, "0") == "" }

// rosterDoc is the part of a roster row file the check reads.
type rosterDoc struct {
	ID      string          `json:"id"`
	Deleted json.RawMessage `json:"_deleted,omitempty"`
	// DeletedAt is set while the row is in the trash (lore delete, a stint
	// `lore actor merge` folded): it counts no more than a tombstone
	// (devco:D-1183), until a restore clears it.
	DeletedAt string `json:"deleted_at"`
	ActorID   string `json:"actor_id"`
	Type      string `json:"type"`
	OrgRole   string `json:"org_role"`
	StartedOn string `json:"started_on"`
	EndedOn   string `json:"ended_on"`
	Status    string `json:"status"`
	StableKey string `json:"stable_key"`
	// KeyAliases is an actor's earlier keys after an email change: a
	// person still known on a machine by an earlier email is the same
	// admin or team member (devco:D-1087).
	KeyAliases aliasList `json:"key_aliases"`
	// MergedInto is the actor an admin merged this one into (`lore actor
	// merge`): who its email is from then on (devco:D-1183). A replay
	// saved before the field existed is of other rules (authorityRules);
	// only a git hook still reads one, with the verdicts it had.
	MergedInto string `json:"merged_into"`
	Owner      string `json:"owner_actor_id"`
	ValueNorm  string `json:"value_norm"`
	Email      string `json:"email"`
	// the row-author check (R-4) and the contractor wall (R-15)
	DisplayName string `json:"display_name"`
	UpdatedBy   string `json:"updated_by"`
	CreatedBy   string `json:"created_by"`
	CreatedByID string `json:"created_by_actor_id"`
	HLC         string `json:"_hlc"`
	ProjectID   string `json:"project_id"`
	// Severity is a rule's or a hotfix's severity: the role rule (devco
	// D-851) keeps a company must rule or critical/high hotfix an admin's
	Severity string `json:"severity"`
	// project and team membership (devco D-328): a membership's roles and
	// stint, a team's handle and actors, an invite's projects and teams
	Roles    strList         `json:"roles"`
	Members  strList         `json:"member_actor_ids"`
	Projects strList         `json:"projects"`
	Teams    strList         `json:"teams"`
	Handle   string          `json:"handle"`
	Active   json.RawMessage `json:"active,omitempty"`
	LeftAt   string          `json:"left_at"`
	// CreatedAt tells an invite made before its person left from one made
	// since (devco:D-1187)
	CreatedAt string `json:"created_at"`
	// content is the row's content key (contentKey), not a file field:
	// the stamp carry is accepted only for content the stated writer
	// committed (devco D-329)
	content contentSum
}

// strList is a list of text in a row file: a JSON array, or (v0.1.17
// rows) a string holding one.
type strList []string

// UnmarshalJSON reads either shape; anything else is an empty list.
func (l *strList) UnmarshalJSON(b []byte) error {
	var list []string
	if json.Unmarshal(b, &list) == nil {
		*l = list
		return nil
	}
	var inner string
	if json.Unmarshal(b, &inner) == nil && json.Unmarshal([]byte(inner), &list) == nil {
		*l = list
		return nil
	}
	*l = nil
	return nil
}

// aliasList is a key_aliases value: lore writes comma separated text
// (actorsource.AliasesJSON reads it and a JSON list alike).
type aliasList []string

// UnmarshalJSON reads either shape; anything else is no alias.
func (l *aliasList) UnmarshalJSON(b []byte) error {
	*l = actorsource.AliasesJSON(b)
	return nil
}

// humanEmails is every email the actor row d is known by: its stable key
// and its key aliases ("human:<email>" each), lowercased.
func (d rosterDoc) humanEmails() []string {
	var out []string
	for _, k := range append([]string{d.StableKey}, d.KeyAliases...) {
		if e, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(k)), humanKeyPrefix); ok && e != "" {
			out = append(out, e)
		}
	}
	return out
}

// has reports whether v is in l.
func (l strList) has(v string) bool { return v != "" && slices.Contains(l, v) }

// contentFormatKey is the row file key a format migration rewrites
// without changing the row ("_v"): content keys leave it out.
const contentFormatKey = "_v"

// contentSum is a content key: the first contentSumLen bytes of the
// digest (the zero sum: none). Why (bug hunt H-279, devco:D-1017): the
// replay keeps one per accepted row version, and as 64 hex characters it
// was a quarter of a 1M-commit replay's memory; 128 bits still tell any
// two contents apart, by chance or by design.
type contentSum [contentSumLen]byte

// contentSumLen is how many bytes of the digest a contentSum keeps.
const contentSumLen = 16

// contentKey is a digest of a row file's content: its keys sorted, each
// value compacted, the format version left out. Two files with the same
// row content (a revert, a partial push, a conflict settled with the
// other side's version, re-encoded by another lore) have the same key.
//
// It reads the file in place: it validates it, splits its top-level
// members and hashes them sorted, with no map and no copy of a value
// (the digest of decoding the file into a map of its members, unchanged:
// TestContentKeyMatchesMapDecode, FuzzContentKey). Why (bug hunt H-285,
// devco:D-1023): the replay keys every version of every row file, and
// the map decode was 36 s CPU and ~4 GB allocated on a 1.26M-row store.
// Not JSON, or JSON that is not an object (null: no members), has the
// zero sum, as before.
func contentKey(raw []byte) contentSum {
	raw = bytes.TrimSpace(raw)
	if !json.Valid(raw) {
		return contentSum{}
	}
	var ms []member
	switch raw[0] {
	case 'n': // null decodes to no members
	case '{':
		ms = members(raw)
	default:
		return contentSum{}
	}
	// sorted by key; of a key given twice the last one counts
	slices.SortStableFunc(ms, func(a, b member) int { return strings.Compare(a.key, b.key) })
	h := sha256.New()
	var buf []byte
	for i, m := range ms {
		if m.key == contentFormatKey || (i+1 < len(ms) && ms[i+1].key == m.key) {
			continue
		}
		buf = strconv.AppendQuote(buf[:0], m.key)
		buf = append(buf, 0)
		buf = appendCompact(buf, m.val)
		buf = append(buf, 0)
		h.Write(buf)
	}
	var sum contentSum
	copy(sum[:], h.Sum(nil))
	return sum
}

// member is one top-level member of a row file: its key decoded, its
// value as written.
type member struct {
	key string
	val []byte
}

// members splits a valid JSON object into its members, in file order.
func members(obj []byte) []member {
	var out []member
	i := skipSpace(obj, 1)
	for i < len(obj) && obj[i] == '"' {
		kEnd := skipString(obj, i)
		key := decodeKey(obj[i:kEnd])
		i = skipSpace(obj, kEnd)
		i = skipSpace(obj, i+1) // the colon
		vEnd := skipValue(obj, i)
		out = append(out, member{key: key, val: obj[i:vEnd]})
		i = skipSpace(obj, vEnd)
		if i < len(obj) && obj[i] == ',' {
			i = skipSpace(obj, i+1)
		}
	}
	return out
}

// decodeKey decodes a JSON string token as encoding/json does: as written
// when it has no escape and is valid UTF-8, else through the decoder
// (escapes, and U+FFFD for each byte that is not UTF-8).
func decodeKey(tok []byte) string {
	in := tok[1 : len(tok)-1]
	if bytes.IndexByte(in, '\\') < 0 && utf8.Valid(in) {
		return string(in)
	}
	var k string
	if json.Unmarshal(tok, &k) != nil {
		return string(in) // unreachable: tok is a valid JSON string
	}
	return k
}

// skipSpace returns the index of the first byte at or after i that is not
// JSON whitespace.
func skipSpace(b []byte, i int) int {
	for i < len(b) && (b[i] == ' ' || b[i] == '\t' || b[i] == '\n' || b[i] == '\r') {
		i++
	}
	return i
}

// skipString returns the index just past the JSON string starting at i.
func skipString(b []byte, i int) int {
	for i++; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(b)
}

// skipValue returns the index just past the valid JSON value starting at
// i.
func skipValue(b []byte, i int) int {
	switch b[i] {
	case '"':
		return skipString(b, i)
	case '{', '[':
		depth := 0
		for ; i < len(b); i++ {
			switch b[i] {
			case '"':
				i = skipString(b, i) - 1
			case '{', '[':
				depth++
			case '}', ']':
				if depth--; depth == 0 {
					return i + 1
				}
			}
		}
		return len(b)
	}
	for i < len(b) && !strings.ContainsRune(",}] \t\n\r", rune(b[i])) {
		i++
	}
	return i
}

// appendCompact appends v (valid JSON) with its insignificant whitespace
// left out, as json.Compact writes it.
func appendCompact(dst, v []byte) []byte {
	if !bytes.ContainsAny(v, " \t\n\r") {
		return append(dst, v...)
	}
	buf := bytes.NewBuffer(dst)
	if json.Compact(buf, v) != nil {
		buf.Write(v) // unreachable: v is valid JSON
	}
	return buf.Bytes()
}

// deleted reports a tombstone or a row in the trash.
func (d rosterDoc) deleted() bool {
	if d.DeletedAt != "" {
		return true
	}
	s := strings.TrimSpace(string(d.Deleted))
	return s != "" && s != "null" && s != "false"
}

// stintFields are a stint's fields only an admin may change.
func (d rosterDoc) stintFields() [6]string {
	return [6]string{d.ActorID, d.Type, d.OrgRole, d.StartedOn, d.EndedOn, strconv.FormatBool(d.deleted())}
}

// rosterTables are the tables whose rows the replay keeps.
var rosterTables = map[string]bool{
	schema.TableActorPeriods: true, schema.TableActors: true,
	schema.TableActorContacts: true, schema.TableInvites: true,
}

// wallTables are the further tables the replay keeps for the contractor
// wall: who is a member of which project, and which folder holds which
// project.
var wallTables = map[string]bool{schema.TableProjectMembers: true, schema.TableProjects: true, schema.TableTeams: true}

// membershipTables are the tables that say who is on a project or a
// team: only an admin, or a lead of that project, changes them, whoever's
// row it is (devco D-328). The one exception is a person taking up what
// a pending invite of theirs names (lore team join).
var membershipTables = map[string]bool{schema.TableProjectMembers: true, schema.TableTeams: true}

// teamInfoTables are rows about a team that say nothing about who is on
// it (its chat channel, …, team contact add): still an admin's change, as
// the local write guard keeps it (profilestore.Classify), so a member's
// hand-made commit cannot point the team's channel elsewhere either.
var teamInfoTables = map[string]bool{schema.TableTeamContacts: true}

// gated reports whether table's rows are authority-gated (C35): a
// stated writer that is not the commit's author holds such a row back,
// where any other row is read with the author credited.
func gated(table string) bool { return rosterTables[table] || wallTables[table] }

// kept reports whether the replay keeps table's rows in its state.
func kept(table string) bool { return rosterTables[table] || wallTables[table] }

// rosterState is the roster as the accepted commits left it.
type rosterState struct {
	docs map[string]rosterDoc // path ─▶ row (kept tables only)
	// stamps maps each row file to its accepted versions, oldest first:
	// each one's _hlc stamp, the actor whose commit wrote it and its
	// content (a list, not a map by stamp: a file has few versions, and a
	// map per file was most of a long history's replay, H-279)
	stamps map[string][]stampRec
	// orgless is set for a store with no org folder checked against its
	// org's roster (SetRosterSource): no admin-only roster rules apply
	orgless bool
	// leftSince is, per person whose stints all ended, the unix time of
	// the commit that ended the last one (noteLeft, authorityleft.go)
	leftSince map[string]int64
	// roles is, per person, the roles their stints gave them, oldest first
	// (noteRoles, authorityrole.go)
	roles map[string][]roleSpan
	// tables is docs' live rows by table, in path order (byTable); nil
	// when docs changed since (setDoc, dropDoc). Why (bug hunt H-279,
	// devco:D-1017): the checks of every commit ask byTable several
	// times, and each listed every kept row anew
	tables map[string][]rosterDoc
	// tablePaths is the paths of each list in tables, in the same order
	tablePaths map[string][]string
	// actors and periods index the roster by key (authorityindex.go,
	// devco:D-1116); nil until asked, dropped when their table changes
	actors  *actorIndex
	periods *periodIndex
	// commit is the actor rows the commit being decided adds (addedActors)
	commit commitActors
}

// setDoc keeps d as the row at p.
func (s *rosterState) setDoc(p string, d rosterDoc) {
	s.docs[p] = d
	s.tableChanged(p, d, !d.deleted())
}

// dropDoc forgets the row at p.
func (s *rosterState) dropDoc(p string) {
	if _, ok := s.docs[p]; ok {
		delete(s.docs, p)
		s.tableChanged(p, rosterDoc{}, false)
	}
}

// newRosterState is an empty state.
func newRosterState() *rosterState {
	return &rosterState{docs: map[string]rosterDoc{}, stamps: map[string][]stampRec{}}
}

// stampRec is one accepted version of a row file: its stamp, who
// committed it and its content key. The fields are exported for the
// saved replay, which holds the lists as they are (savedAuthority).
type stampRec struct {
	HLC     contentSum // the digest of the _hlc stamp (stampSum)
	Actor   string
	Content contentSum
}

// stampSum is the digest a stampRec keeps of an _hlc stamp: the stamp
// itself is ~60 bytes, one per accepted row version (bug hunt H-279,
// devco:D-1017), and the replay only ever compares it.
func stampSum(hlc string) contentSum {
	h := sha256.Sum256([]byte(hlc))
	var sum contentSum
	copy(sum[:], h[:])
	return sum
}

// stamp records that actor's accepted commit wrote p with stamp hlc and
// content key content.
func (s *rosterState) stamp(p, hlc, actor string, content contentSum) {
	if hlc == "" {
		return
	}
	s.stamps[p] = append(s.stamps[p], stampRec{HLC: stampSum(hlc), Actor: actor, Content: content})
}

// stampBy reports whether an accepted version of p with stamp hlc and
// the same content was committed by claimed, or by the person who runs
// the agent claimed. The content must match, not only the stamp: an old
// stamp of the stated writer on changed content is a forgery (devco
// D-329).
func (s *rosterState) stampBy(p, hlc, claimed string, content contentSum) bool {
	sum := stampSum(hlc)
	for _, r := range s.stamps[p] {
		if r.HLC == sum && r.Actor != "" && content != (contentSum{}) && r.Content == content && (r.Actor == claimed || s.mergedEnd(r.Actor) == s.mergedEnd(claimed) || s.owns(r.Actor, claimed)) {
			return true
		}
	}
	return false
}

// leads reports whether actor has an open membership of project with the
// lead role.
func (s *rosterState) leads(actor, project string) bool {
	if actor == "" || project == "" {
		return false
	}
	for _, d := range s.byTable(schema.TableProjectMembers) {
		if d.ActorID == actor && d.ProjectID == project && d.EndedOn == "" && d.Roles.has(teamprofile.RoleLead) {
			return true
		}
	}
	return false
}

// pendingInvite is the newest pending invite for email, if any (ids sort
// by time): an older one never hides the invite an admin made since.
func (s *rosterState) pendingInvite(email string) (rosterDoc, bool) {
	for _, d := range slices.Backward(s.byTable(schema.TableInvites)) {
		if email != "" && strings.EqualFold(d.Email, email) && d.Status == schema.InviteStatusPending {
			return d, true
		}
	}
	return rosterDoc{}, false
}

// name is actor's display name, else the id.
func (s *rosterState) name(actor string) string {
	for _, d := range s.actorIdx().byID[actor] {
		if d.DisplayName != "" {
			return d.DisplayName
		}
	}
	return actor
}

// known reports whether actor is on the roster.
func (s *rosterState) known(actor string) bool {
	return len(s.actorIdx().byID[actor]) > 0
}

// contractor reports whether actor's open stint is a contractor's.
func (s *rosterState) contractor(actor string) bool {
	return s.periodIdx().contractors[actor]
}

// folderHoldsProjectOf reports whether folder holds a projects row of a
// project actor is a member of.
func (s *rosterState) folderHoldsProjectOf(folder, actor string) bool {
	member := map[string]bool{}
	for _, d := range s.byTable(schema.TableProjectMembers) {
		if d.ActorID == actor && d.ProjectID != "" {
			member[d.ProjectID] = true
		}
	}
	for p, d := range s.docs {
		if tableOfPath(p) == schema.TableProjects && !d.deleted() && member[d.ID] {
			if f, _, ok := rowPlace(p); ok && f == folder {
				return true
			}
		}
	}
	return false
}

// byTable lists the live rows of table, in path order. The list is
// shared: a caller reads it, never changes it.
func (s *rosterState) byTable(table string) []rosterDoc {
	if s.tables == nil {
		s.tables, s.tablePaths = map[string][]rosterDoc{}, map[string][]string{}
		for _, p := range slices.Sorted(maps.Keys(s.docs)) {
			if d := s.docs[p]; !d.deleted() {
				t := tableOfPath(p)
				s.tables[t] = append(s.tables[t], d)
				s.tablePaths[t] = append(s.tablePaths[t], p)
			}
		}
	}
	return slices.Clip(s.tables[table])
}

// hasAdmin reports whether any open stint is an admin's.
func (s *rosterState) hasAdmin() bool {
	return s.periodIdx().anyAdmin
}

// actorOf is the actor id whose stable key, earlier key or email contact
// is email. When several actors name the email (one person's duplicate
// rows, devco:D-1165), it is the one with an open admin stint, else one
// not marked as left, else the first: by key before by contact, then in
// path order. Why (bug hunt H-426): the first row in path order won, so
// an admin whose duplicate (marked left, still naming their email) sorted
// first was judged as that duplicate: `lore actor merge` of the duplicate
// into the admin, and every later roster change the admin made, was held
// as "written … after they were marked as left" and the store could not
// be pushed from their machine. Preferring the live admin grants no one
// more: each candidate's claim to the email was accepted by the roster,
// and a left actor has no open stint, so it is never an admin here.
//
// An actor merged into another is that other one (mergedInto,
// devco:D-1183): a machine of the admin that still signs with the merged
// duplicate's email was judged as the left duplicate, and every member
// held what it wrote.
func (s *rosterState) actorOf(email string) string {
	email = strings.ToLower(strings.TrimSpace(email))
	if email == "" {
		return ""
	}
	x := s.actorIdx()
	var cands []string // stable key or an earlier one (devco:D-1087), then contacts
	for _, ids := range [][]string{x.byEmail[email], x.byContact[email]} {
		for _, id := range ids {
			if id = s.mergedInto(id); !slices.Contains(cands, id) {
				cands = append(cands, id)
			}
		}
	}
	if len(cands) < 2 { // one actor (its key and its own contact): nothing to choose, no table read (D-1116)
		if len(cands) == 1 {
			return cands[0]
		}
		return ""
	}
	live := ""
	for _, id := range cands {
		if s.isAdmin(id) && !s.left(id) {
			return id
		}
		if live == "" && !s.left(id) {
			live = id
		}
	}
	if live != "" {
		return live
	}
	return cands[0]
}

// mergedEnd is the actor that stays of actor's merges (`lore actor
// merge`; the end of the merged_into chain), actor itself when it was not
// merged. Only an admin's merge is on the trusted roster (mergeRefusal).
func (s *rosterState) mergedEnd(actor string) string {
	if to, ok := s.actorIdx().merged[actor]; ok {
		return to
	}
	return actor
}

// mergedInto is mergedEnd, except that an actor whose open admin stint the
// merge left behind stays itself (a contact's merge rewrites no row): a
// merge never takes from its person what the roster still gives them.
func (s *rosterState) mergedInto(actor string) string {
	to := s.mergedEnd(actor)
	if to != actor && s.isAdmin(actor) && !s.isAdmin(to) {
		return actor
	}
	return to
}

// isAdmin reports whether actor has an open admin stint.
func (s *rosterState) isAdmin(actor string) bool {
	return s.periodIdx().admins[actor]
}

// left reports whether actor is marked left: status left, or stints on
// the roster and none of them open.
func (s *rosterState) left(actor string) bool {
	for _, d := range s.actorIdx().byID[actor] {
		if d.Status == schema.ActorStatusLeft {
			return true
		}
	}
	open, stints := s.periodIdx().open[actor]
	return stints && !open
}

// leftDay is the day actor, who is marked left, left: left_at, else the
// end of their last stint; "" when the roster does not say.
func (s *rosterState) leftDay(actor string) string {
	for _, d := range s.byTable(schema.TableActors) {
		if d.ID == actor && d.LeftAt != "" {
			return dayOf(d.LeftAt)
		}
	}
	last := ""
	for _, d := range s.byTable(schema.TableActorPeriods) {
		if d.ActorID == actor {
			last = max(last, dayOf(d.EndedOn))
		}
	}
	return last
}

// dayOf is the calendar day of a stored day or time (YYYY-MM-DD…, UTC).
func dayOf(at string) string {
	return at[:min(len(at), len(time.DateOnly))]
}

// rejoinStamp is the _hlc of the stint commit c opens for actor, who is
// marked as left and takes up an invite with it; zero for any other
// commit. Why (devco:D-1187): a push folds one author's waiting commits,
// so what they wrote while they were left can arrive in the commit that
// brings them back; a row stamped before the stint is such a write.
func (s *rosterState) rejoinStamp(c replayCommit, actor string, docOf func(string) (rosterDoc, bool)) hlc.HLC {
	if s.orgless || actor == "" {
		return hlc.HLC{}
	}
	for _, f := range c.changes {
		if !isRowFile(f.path) || tableOfPath(f.path) != schema.TableActorPeriods || zeroBlob(f.newBlob) {
			continue
		}
		if d, ok := docOf(f.newBlob); ok && d.ActorID == actor && d.EndedOn == "" && !d.deleted() {
			// the roster is read only for a commit that opens a stint
			if at, err := hlc.Parse(d.HLC); err == nil && s.hasAdmin() && !s.isAdmin(actor) && s.left(actor) {
				return at
			}
		}
	}
	return hlc.HLC{}
}

// writtenBefore reports whether file f of commit c is an ordinary row its
// author wrote before at (rejoinStamp). A version accepted before keeps
// its stamp and is not such a write.
func (s *rosterState) writtenBefore(f fileChange, at hlc.HLC, docOf func(string) (rosterDoc, bool)) bool {
	if at.IsZero() || zeroBlob(f.newBlob) || crossFile(tableOfPath(f.path)) {
		return false
	}
	d, ok := docOf(f.newBlob)
	if !ok || s.stampBy(f.path, d.HLC, d.UpdatedBy, d.content) {
		return false
	}
	h, err := hlc.Parse(d.HLC)
	return err == nil && (h.Wall.Before(at.Wall) || (h.Wall.Equal(at.Wall) && h.Counter < at.Counter))
}

// stints counts actor's stints.
func (s *rosterState) stints(actor string) int {
	n := 0
	for _, d := range s.byTable(schema.TableActorPeriods) {
		if d.ActorID == actor {
			n++
		}
	}
	return n
}

// takesUpInvite reports whether commit c, by actor who is marked as left
// and whom a pending invite names, is them taking that invite up: it opens
// a stint of their own (rows written since the join may be folded into the
// same commit), or it changes only roster and membership rows, which
// refusal judges one by one (an older lore joined in several commits).
// Any other commit is one made after they left.
func (s *rosterState) takesUpInvite(c replayCommit, actor string, docOf func(string) (rosterDoc, bool)) bool {
	only := true
	for _, f := range c.changes {
		if !isRowFile(f.path) {
			continue
		}
		t := tableOfPath(f.path)
		if t == schema.TableActorPeriods && !zeroBlob(f.newBlob) {
			if d, ok := docOf(f.newBlob); ok && d.ActorID == actor && d.EndedOn == "" && !d.deleted() {
				return true
			}
		}
		only = only && crossFile(t)
	}
	return only
}

// tableOfPath is the table folder of a row file path ("org/actors/act_x.json" ─▶ "actors").
func tableOfPath(p string) string { return path.Base(path.Dir(p)) }

// isRowFile reports whether p looks like a row file (<…>/<table>/<id>.json).
func isRowFile(p string) bool {
	return strings.HasSuffix(p, ".json") && strings.Contains(p, "/") && !strings.HasPrefix(path.Base(p), "_")
}

// fileChange is one file a commit changed.
type fileChange struct {
	path    string
	oldBlob string
	newBlob string
}

// replayCommit is one commit of the replay.
type replayCommit struct {
	id      string
	parents []string // its parents' commit ids (replayRangeAfter)
	author  string
	at      int64 // its committer time (unix seconds)
	// authored is its author time, and earliest the latest of both and
	// the committer times of all commits it is built on (builtTimes; 0 =
	// not worked out: leftCommitTimes is asked)
	authored, earliest int64
	// made is when it can have been made at the earliest, in a store with
	// no org folder (commitTime), and now is the replay's clock
	made, now int64
	changes   []fileChange
	// merge marks a merge commit: changes are then only the files whose
	// merged version neither parent had (git log -c)
	merge bool
	// snapshot marks the history's one root when it is a compaction's
	// snapshot (TrailerSnapshot): every file accepted with the writer it
	// states, as the trusted view it was made from (compactv2.go)
	snapshot bool
}

// authority is the replay's result at one HEAD.
type authority struct {
	head    string
	orgHead string                // the org store's HEAD a roster-sourced replay used
	state   *rosterState          // the roster as the accepted commits left it
	held    map[string]HeldChange // path ─▶ hold
	trusted map[string]string     // held path ─▶ last accepted blob ("" = none)
	refused map[string]bool       // every commit the replay refused
	// credited is, per path, the HEAD version whose stated writer is not
	// its commit's author, read with the author credited (C35)
	credited map[string]credit
	// heldIdx is held and credited by folder (heldIn), built on first use
	heldIdx *heldIndex
	// admins is who is an admin after each commit, by the trusted roster
	// (AdminAt): one source of "admin at a commit" for the roster check
	// here and the org file check of adapters/orgcfg
	admins map[string]*adminSet
	// accepted (path ─▶ last accepted blob, "" = absent) and snap (the
	// admins after head) are where the replay stopped: a replay of the
	// commits after head goes on from them (replayOver)
	accepted map[string]string
	snap     *adminSet
	// goal is the commit a replay under way ends at ("" = none), and times
	// is leftCommitTimes up to it, nil until asked (commitTime)
	goal  string
	times map[string]int64
	// graph is the commits up to goal, once a chunk with many merges asked
	// for it (readMerges)
	graph *commitGraph
	// orgFile is every change to an org file (lore-org.yaml) in the
	// replay's order, merges included: the org file check of
	// adapters/orgcfg judges them from here (OrgFileChanges) instead of
	// walking the whole history with its own git log on every open
	// (devco:D-999, store growth item 5)
	orgFile []orgFileChange
	// holds is every time a file became held or stopped being held, in
	// the replay's order: the held files at any commit of head's
	// first-parent line are these events without the commits after it
	// (heldAtCut), so a compaction or an adopting clone never replays
	// the history again to the cut (devco:D-1004, store growth SG-6)
	holds []holdEvent
	// view marks a head view (loadHeadView): only head, orgHead, orgFile
	// and the admin sets savedView keeps are set, so it answers
	// OrgFileChanges and AdminAt at those commits and is never carried on,
	// saved or kept in authorityCache
	view bool
}

// holdEvent is one change of a file's hold: held (with the trusted
// version it reads instead) or released, by commit.
type holdEvent struct {
	commit, path string
	held         bool
	trusted      string
}

// orgFileName is the base name of an org's config file (lore-org.yaml;
// adapters/orgcfg.OrgFile): the replay records every change to a file of
// that name, wherever it is kept (an org folder, the store root, the old
// .lore/ place).
const orgFileName = "lore-org.yaml"

// orgFileChange is one change to an org file the replay saw.
type orgFileChange struct {
	commit string
	parent string // the commit's first parent ("" for a root commit)
	author string // the commit's git author email
	path   string
	blob   string // the file's version after the commit (zero = removed)
	merge  bool   // a merge whose version neither parent had (git log -c)
}

// credit is one row version read with its commit's author credited as
// the writer, in place of the writer the file states (C35).
type credit struct {
	actor   string // the commit author's actor id, the writer shown
	claimed string // the updated_by the file states
	hlc     string // the version's stamp: only that version is rewritten
	created bool   // the commit added the file: created_by is the author's too
	commit  string
}

// adminSet is the admins of the trusted roster at one point of the replay.
type adminSet struct {
	emails   map[string]bool // every email of an admin (stable key, contacts)
	anyAdmin bool
}

// admins is the admin set of s now.
func (s *rosterState) adminSnapshot() *adminSet {
	out := &adminSet{emails: map[string]bool{}}
	admin := map[string]bool{}
	for _, d := range s.byTable(schema.TableActorPeriods) {
		if d.EndedOn == "" && d.OrgRole == orgRoleAdmin && d.ActorID != "" {
			admin[d.ActorID], out.anyAdmin = true, true
		}
	}
	for _, d := range s.byTable(schema.TableActors) {
		if !admin[d.ID] && !admin[s.mergedEnd(d.ID)] { // a duplicate merged into an admin is that admin (devco:D-1183)
			continue
		}
		for _, e := range d.humanEmails() { // an earlier email too (devco:D-1087)
			out.emails[e] = true
		}
	}
	for _, d := range s.byTable(schema.TableActorContacts) {
		if (admin[d.ActorID] || admin[s.mergedEnd(d.ActorID)]) && d.ValueNorm != "" {
			out.emails[strings.ToLower(d.ValueNorm)] = true
		}
	}
	return out
}

// AdminAt reports whether email is an admin of the org after commit rev
// of the store clone at dir, by the trusted roster of the replay (a
// member's forged admin stint never counts). decided is false when the
// replay does not reach rev or its roster names no admin yet (an org from
// before org roles, or its first commits): the caller applies its own
// rule then. Why: the org file check (adapters/orgcfg) and the roster
// check must agree on who is admin at a commit (devco R-5, R-7).
func AdminAt(ctx context.Context, dir, rev, email string) (admin, decided bool) {
	if dir == "" || rev == "" || email == "" {
		return false, false
	}
	if _, v := cloneHeadView(ctx, dir); v != nil {
		if _, known := v.admins[rev]; known {
			return v.adminAt(rev, email)
		}
	}
	_, a := cloneAuthority(ctx, dir)
	if a == nil {
		return false, false
	}
	return a.adminAt(rev, email)
}

// adminAt is AdminAt read from the replay a.
func (a *authority) adminAt(rev, email string) (admin, decided bool) {
	set, ok := a.admins[rev]
	if !ok || set == nil || !set.anyAdmin {
		return false, false
	}
	return set.emails[strings.ToLower(strings.TrimSpace(email))], true
}

// cloneAuthority is the roster replay of the store clone at dir at its
// HEAD (nil when git or the replay fails): the one this process holds or
// the one kept on disk, carried on over the new commits (authorityOf),
// with the backend that read it.
func cloneAuthority(ctx context.Context, dir string) (*Backend, *authority) {
	// it reads the replay the clone's opens keep (savedAuthorityFile: the
	// git folder of a lore-owned clone, the lore home cache for a person's
	// own clone in the stores folder), else the one a lore-owned clone keeps
	// in its git folder, and never writes one: a replay it carries on stays
	// in memory (devco:D-1004, D-1012)
	b, h := cloneReader(ctx, dir)
	if b == nil {
		return nil, nil
	}
	a, err := b.authorityOf(ctx, h)
	if err != nil || a == nil {
		return nil, nil
	}
	return b, a
}

// cloneReader is a read-only backend of the store clone at dir and its
// HEAD (nil when git or HEAD cannot be read): it reads the replay the
// clone's opens keep and never writes one (cloneAuthority).
func cloneReader(ctx context.Context, dir string) (*Backend, string) {
	bin, err := lookGit(DefaultBinary)
	if err != nil {
		return nil, ""
	}
	read := savedAuthorityFile(dir)
	if read == "" {
		read = authorityFileFor(dir, "", false)
	}
	b := &Backend{git: runner{bin: bin}, work: dir, mode: modeClone, authorityReadAt: read}
	h, err := b.head(ctx)
	if err != nil || h == "" {
		return nil, ""
	}
	return b, h
}

// cloneHeadView is what OrgFileChanges and AdminAt need of the replay of
// the store clone at dir at its HEAD: the replay this process holds there,
// else the head view saved with it (loadHeadView), else the whole replay
// (cloneAuthority). Why (bug hunt H-277, devco:D-1015): lore doctor's org
// file check decoded the whole saved replay, which grows with every row
// version of the history (~115 MB at 100k commits), to read the org
// file's few changes.
func cloneHeadView(ctx context.Context, dir string) (*Backend, *authority) {
	b, h := cloneReader(ctx, dir)
	if b == nil {
		return nil, nil
	}
	orgHead := b.rosterHead(ctx)
	authorityCache.Lock()
	a := authorityCache.byWork[b.work]
	authorityCache.Unlock()
	if a != nil && a.head == h && a.orgHead == orgHead {
		return b, a
	}
	headViews.Lock()
	v := headViews.byWork[b.work]
	headViews.Unlock()
	if v == nil || v.head != h || v.orgHead != orgHead {
		v = b.loadHeadView(h, orgHead)
	}
	if v != nil {
		headViews.Lock()
		headViews.byWork[b.work] = v
		headViews.Unlock()
		return b, v
	}
	a, err := b.authorityOf(ctx, h)
	if err != nil || a == nil {
		return nil, nil
	}
	return b, a
}

// headViews keeps each clone's loaded head view (loadHeadView) for the
// process: the org file check asks for it once per org entry and store.
var headViews = struct {
	sync.Mutex
	byWork map[string]*authority
}{byWork: map[string]*authority{}}

// OrgFileChange is one change to an org file (lore-org.yaml) in a store
// clone's history, in the order the roster replay decides commits, with
// whether its author was an admin at the commit's first parent by the
// trusted roster. Why exported: the org file check (adapters/orgcfg)
// judges each change from these instead of a `git log` of the whole
// history on every open, and a merge that brings a version neither
// parent had is judged like any other commit (devco:D-999).
type OrgFileChange struct {
	// Commit is the full commit id; Parent its first parent ("" for a
	// root commit).
	Commit, Parent string
	// Email is the commit's git author email (lower case).
	Email string
	// Path is the file, slash separated from the store's top.
	Path string
	// Blob is the file's version after the commit; Removed is true when
	// the commit removed the file.
	Blob    string
	Removed bool
	// Merge marks a merge commit (its version is neither parent's).
	Merge bool
	// Admin is whether Email is an admin of the org at Parent; Decided
	// is false when the roster names no admin there (the caller's own
	// rule applies, as with AdminAt).
	Admin, Decided bool
}

// OrgFileChanges lists every change to an org file in the history of the
// store clone at dir up to tip, oldest first in the replay's order. ok
// is false when tip is not the clone's HEAD or the replay fails: the
// caller reads the history itself then.
func OrgFileChanges(ctx context.Context, dir, tip string) (changes []OrgFileChange, ok bool) {
	if dir == "" || tip == "" {
		return nil, false
	}
	b, a := cloneHeadView(ctx, dir)
	if a == nil {
		return nil, false
	}
	if tip != a.head && !commitIDPattern.MatchString(tip) {
		// a ref (HEAD, a branch): the commit it names
		if id, err := b.resolve(ctx, dir, tip); err == nil {
			tip = id
		}
	}
	if tip != a.head {
		return nil, false
	}
	out := make([]OrgFileChange, 0, len(a.orgFile))
	for _, c := range a.orgFile {
		admin, decided := false, false
		if c.parent != "" {
			admin, decided = a.adminAt(c.parent, c.author)
		}
		out = append(out, OrgFileChange{Commit: c.commit, Parent: c.parent, Email: c.author, Path: c.path, Blob: c.blob, Removed: zeroBlob(c.blob),
			Merge: c.merge, Admin: admin, Decided: decided})
	}
	return out, true
}

// authorityCache keeps the last replay per clone (folders of one clone share it).
var authorityCache = struct {
	sync.Mutex
	byWork map[string]*authority
}{byWork: map[string]*authority{}}

// authorityOf replays the clone's history up to head. A failure of git
// holds nothing back (the read goes on as before) and is returned for
// the caller to report.
func (b *Backend) authorityOf(ctx context.Context, head string) (*authority, error) {
	if b.mode != modeClone || head == "" {
		return nil, nil
	}
	authorityCache.Lock()
	a := authorityCache.byWork[b.work]
	authorityCache.Unlock()
	orgHead := b.rosterHead(ctx)
	if a != nil && a.head == head && a.orgHead == orgHead {
		return a, nil
	}
	a, err := b.replayOverHeld(ctx, a, head, orgHead)
	if err != nil {
		return nil, err
	}
	if a == nil {
		a, err = b.replayFromDisk(ctx, head, orgHead)
		if err != nil {
			return nil, err
		}
	}
	if a == nil && HookRead(ctx) {
		// a git hook after an upgrade: the verdicts the earlier lore saved,
		// held apart from authorityCache (hookread.go, devco:D-1122)
		if a, err = b.hookAuthority(ctx, head, orgHead); err != nil || a != nil {
			return a, err
		}
	}
	if a == nil {
		defer b.lockFullReplay()()
		// another read may have checked the same history while this one waited
		authorityCache.Lock()
		a = authorityCache.byWork[b.work]
		authorityCache.Unlock()
		if a != nil && a.head == head && a.orgHead == orgHead {
			return a, nil
		}
		if a, err = b.replayFromDisk(ctx, head, orgHead); err != nil {
			return nil, err
		}
	}
	if a == nil {
		if a, err = b.fullReplay(ctx, head); err != nil {
			return nil, err
		}
		b.saveAuthority(ctx, a)
	}
	if b.holdViewsOnly(a) {
		return a, nil
	}
	authorityCache.Lock()
	authorityCache.byWork[b.work] = a
	authorityCache.Unlock()
	return a, nil
}

// authorityHoldFiles is the most row files a replay may cover and still
// be kept whole in the process (authorityCache). A var: a test keeps a
// small one.
var authorityHoldFiles = 1 << 18

// holdViewsOnly keeps only a's row view and head view in the process,
// read back from what saveAuthority just wrote, when a covers more than
// authorityHoldFiles row files; false (a is kept whole, as before) for a
// smaller replay or when the views were not saved. Why (bug hunt H-280,
// devco:D-1018): a compacted store's replay holds every row file of the
// store, ~375 MB at 1.26M files, and the process kept it for its whole
// life although its reads (heldBlob, creditRow) and the org file check
// need only the views; a later replay in the process reads the saved one
// back from disk.
func (b *Backend) holdViewsOnly(a *authority) bool {
	if a == nil || len(a.accepted) <= authorityHoldFiles {
		return false
	}
	rows, view := b.loadRowView(a.head, a.orgHead), b.loadHeadView(a.head, a.orgHead)
	if rows == nil || view == nil {
		return false
	}
	authorityCache.Lock()
	delete(authorityCache.byWork, b.work)
	authorityCache.Unlock()
	rowViews.Lock()
	rowViews.byWork[b.work] = rows
	rowViews.Unlock()
	headViews.Lock()
	headViews.byWork[b.work] = view
	headViews.Unlock()
	return true
}

// CheckHistory makes the check of the clone's history at HEAD that its
// first row read waits for (rowAuthorityOf), so stores read one after the
// other can be checked at once. An error is that read's to say.
func (b *Backend) CheckHistory(ctx context.Context) {
	if h, err := b.head(ctx); err == nil {
		_, _ = b.rowAuthorityOf(ctx, h)
	}
}

// rowAuthorityOf is what a row read at head needs of the replay
// (heldBlob, creditRow): the replay this process already holds, else the
// row view saved with it (loadRowView, devco:D-826: no decode of the whole
// roster replay for one row), else the replay itself (authorityOf).
func (b *Backend) rowAuthorityOf(ctx context.Context, head string) (*authority, error) {
	if b.mode != modeClone || head == "" {
		return nil, nil
	}
	authorityCache.Lock()
	a := authorityCache.byWork[b.work]
	authorityCache.Unlock()
	orgHead := b.rosterHead(ctx)
	if a != nil && a.head == head && a.orgHead == orgHead {
		return a, nil
	}
	rowViews.Lock()
	v := rowViews.byWork[b.work]
	rowViews.Unlock()
	if v != nil && v.head == head && v.orgHead == orgHead {
		return v, nil
	}
	if v = b.loadRowView(head, orgHead); v != nil {
		rowViews.Lock()
		rowViews.byWork[b.work] = v
		rowViews.Unlock()
		return v, nil
	}
	return b.authorityOf(ctx, head)
}

// rowViews keeps each clone's loaded row view (loadRowView) for the
// process: every folder of a clone and every row read asks for it.
var rowViews = struct {
	sync.Mutex
	byWork map[string]*authority
}{byWork: map[string]*authority{}}

// replayOverHeld carries held (the replay this process already holds for
// the clone) on to head when head only added plain commits on top of it
// and the org head is the same: a copy of held replays those commits, and
// is saved like any replay; nil when held cannot be carried on. Why
// (devco:D-848): a long-lived process (the read server) holds the replay
// across commands, and after each sync replayFromDisk decoded the whole
// saved replay again (~13 ms of each served read after a sync) to rebuild
// what it held already. The copy keeps held as it was for any caller still
// reading it.
func (b *Backend) replayOverHeld(ctx context.Context, held *authority, head, orgHead string) (*authority, error) {
	if held == nil || held.orgHead != orgHead || held.head == "" {
		return nil, nil
	}
	commits, ok := b.replayRangeAfter(ctx, held.head, head)
	if !ok {
		return nil, nil
	}
	a := held.clone()
	if err := b.replayOver(ctx, a, commits); err != nil {
		return nil, err
	}
	a.head = head
	b.saveAuthority(ctx, a)
	return a, nil
}

// clone copies a deep enough for replayOver to carry the copy on without
// changing a: every map replayOver writes is copied (the stamps of each
// file too, whose lists it appends to). The values themselves (row docs,
// admin sets, holds) are never changed in place, so they are shared.
func (a *authority) clone() *authority {
	st := &rosterState{docs: maps.Clone(a.state.docs), stamps: make(map[string][]stampRec, len(a.state.stamps)), orgless: a.state.orgless,
		leftSince: maps.Clone(a.state.leftSince), roles: a.state.cloneRoles()}
	for p, recs := range a.state.stamps {
		st.stamps[p] = slices.Clip(recs) // an append copies instead of writing past a's end
	}
	return &authority{head: a.head, orgHead: a.orgHead, state: st, held: maps.Clone(a.held), trusted: maps.Clone(a.trusted), refused: maps.Clone(a.refused),
		credited: maps.Clone(a.credited), admins: maps.Clone(a.admins), accepted: maps.Clone(a.accepted), snap: a.snap, orgFile: slices.Clip(a.orgFile),
		holds: slices.Clip(a.holds)}
}

// replayFromDisk is the replay at head from the one kept on disk
// (loadAuthority): as is when it was made at head, or carried on over the
// commits after it when the saved head is on head's first-parent line
// (replayRangeAfter: plain commits and merges alike); nil when neither (a
// full replay is due).
func (b *Backend) replayFromDisk(ctx context.Context, head, orgHead string) (*authority, error) {
	// the replay saved last, then the one saved at the remote tip: after a
	// push squashed the waiting commits only the second lies on HEAD's
	// history (authorityBaseSuffix)
	saved := b.authorityReadPath()
	for _, p := range []string{saved, saved + authorityBaseSuffix} {
		if saved == "" {
			break
		}
		a := b.loadAuthorityAt(p)
		if a == nil || a.orgHead != orgHead {
			continue
		}
		if a.head == head {
			if p != saved {
				b.saveAuthority(ctx, a) // the replay saved last is behind or unreadable: this one replaces it
			}
			return a, nil
		}
		commits, ok := b.replayRangeAfter(ctx, a.head, head)
		if !ok {
			continue
		}
		if err := b.replayOver(ctx, a, commits); err != nil {
			return nil, err
		}
		a.head = head
		b.saveAuthority(ctx, a)
		return a, nil
	}
	return nil, nil
}

// replayRangeAfter lists the commits from (exclusive) to to in the order a
// full replay of to decides them, when replaying them after from's replay
// is the same as replaying to's whole history: from is on to's
// first-parent line (each commit's first parent, from to back, reaches
// from). Then git's reverse topological order of to's history is from's
// whole history first, then from..to in the order `git log --reverse
// --topo-order from..to` gives (git lists a merge's other side before
// its first parent's line, so in reverse the first-parent line, which
// holds from, comes first), and the replay of from goes on over exactly
// those commits. That covers a write, a fast-forward and the merge a
// sync makes (its first parent is the clone's own HEAD): before
// devco:D-999 every merge replayed the whole history and read every row
// version again. ok is false otherwise (from only reached through a
// merge's other parent, a rewrite, from not under to, a git failure): a
// full replay is due, never a guess.
func (b *Backend) replayRangeAfter(ctx context.Context, from, to string) ([]replayCommit, bool) {
	if commits, ok := ownCommitsAfter(b.work, from, to); ok {
		return commits, true // this process made them and listed each (noteCommitted)
	}
	if from == "" || to == "" || from == to {
		return nil, false
	}
	commits, err := b.replayCommits(ctx, from+".."+to)
	if err != nil || len(commits) == 0 || commits[len(commits)-1].id != to {
		return nil, false
	}
	return commits, onFirstParentLine(commits, from, to)
}

// onFirstParentLine reports whether following first parents from to
// through commits (from..to) reaches from. A rewritten history, or from
// reached only through a merge's other side, leaves the listed commits
// first: false.
func onFirstParentLine(commits []replayCommit, from, to string) bool {
	byID := make(map[string]*replayCommit, len(commits))
	for i := range commits {
		byID[commits[i].id] = &commits[i]
	}
	for id := to; id != from; {
		c, ok := byID[id]
		if !ok || len(c.parents) == 0 {
			return false
		}
		delete(byID, id) // each commit once: a broken listing cannot loop
		id = c.parents[0]
	}
	return true
}

// commitMark starts each commit's record in replayCommits' log output.
const commitMark = "\x01"

// replayCommits lists the commits of revs (head, a from..to range, or
// "-1 HEAD": the last commit alone) oldest first with their parents and
// the files each changed (blob ids on both sides).
func (b *Backend) replayCommits(ctx context.Context, revs ...string) ([]replayCommit, error) {
	args := append(append([]string(nil), replayLogArgs...), revs...)
	out, err := b.git.run(ctx, call{dir: b.work, args: append(args, "--")})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: read the store's history for the roster check", err)
	}
	var commits []replayCommit
	for _, rec := range strings.Split(string(out), commitMark) {
		if c, ok := parseReplayRecord(rec); ok {
			commits = append(commits, c)
		}
	}
	return commits, nil
}

// replay walks commits and decides each one.
func (b *Backend) replay(ctx context.Context, head string, commits []replayCommit) (*authority, error) {
	a, err := b.newReplay(ctx, head)
	if err != nil {
		return nil, err
	}
	b.markSnapshotRoot(ctx, commits)
	if err := b.replayOver(ctx, a, commits); err != nil {
		return nil, err
	}
	a.goal, a.times, a.graph = "", nil, nil
	return a, nil
}

// newReplay is a replay at head before its first commit: an empty roster,
// or for a store with no org folder its org's roster as it is now.
func (b *Backend) newReplay(ctx context.Context, head string) (*authority, error) {
	st := newRosterState()
	orgHead := ""
	if src := b.rosterSource(); src != nil {
		// a store with no org folder: its org's roster, as it is now, by
		// this lore's rules in a git hook too (the replay made here is saved)
		base, h, serr := src(withoutHookRead(ctx))
		if serr != nil {
			return nil, serr
		}
		if base != nil {
			st, orgHead = base.forOrgless(), h
		}
	}
	return &authority{head: head, goal: head, orgHead: orgHead, state: st, admins: map[string]*adminSet{}, held: map[string]HeldChange{}, trusted: map[string]string{}, refused: map[string]bool{}, credited: map[string]credit{},
		accepted: map[string]string{}, snap: st.adminSnapshot()}, nil
}

// markSnapshotRoot marks the root of a full replay's commits as a
// compaction snapshot when it is the history's only root and its message
// carries TrailerSnapshot. Why: a compaction's snapshot holds every row
// with the writer it states; judged as one commit by the compactor, a
// client store would credit the compactor with every row (C35). A fresh
// clone trusts its root commit anyway (it is where the history starts);
// with two roots (an unrelated history merged in) none is trusted beyond
// the usual rules.
func (b *Backend) markSnapshotRoot(ctx context.Context, commits []replayCommit) {
	root := -1
	for i, c := range commits {
		if len(c.parents) == 0 {
			if root >= 0 {
				return
			}
			root = i
		}
	}
	if root < 0 {
		return
	}
	m, err := b.metaOf(ctx, commits[root].id)
	if err == nil && trailerValue(m.msg, TrailerSnapshot) != "" {
		commits[root].snapshot = true
	}
}

// replayedCommits counts the commits replayOver decided in this process:
// the tests' proof that a read at a known HEAD replays nothing and one
// after a plain commit replays that commit only (devco:D-797).
var replayedCommits atomic.Int64

// replayOver decides commits, the commits right after where a's replay
// stopped, and carries a's state on over them, replayChunkCommits at a
// time: a long range (a first sync's fetch of many commits) never holds
// every row version it read at once (bug hunt H-279, devco:D-1017).
func (b *Backend) replayOver(ctx context.Context, a *authority, commits []replayCommit) error {
	return b.replayOverRead(ctx, a, commits, nil)
}

// replayOverRead is replayOver with what readChunkAhead read for the
// first chunk of commits (nil = nothing).
func (b *Backend) replayOverRead(ctx context.Context, a *authority, commits []replayCommit, ahead *chunkReads) error {
	a.dropHeldIndex()
	if a.goal == "" && len(commits) > 0 { // carried on: the range ends at the new head
		a.goal = commits[len(commits)-1].id
		defer func() { a.goal, a.times, a.graph = "", nil, nil }()
	}
	if len(commits) > replayChunkCommits {
		paceReplayGC()
	}
	for len(commits) > 0 {
		n := min(len(commits), replayChunkCommits)
		if err := b.replayChunk(ctx, a, commits[:n], ahead); err != nil {
			return err
		}
		ahead = nil
		commits = commits[n:]
	}
	return nil
}

// replayChunk is replayOver for one chunk, with what was read for it
// ahead (nil = nothing yet: it is read here). The roster's own rows (the
// tables a commit's checks read across its files, crossFile) are read
// once for the whole chunk, up front; every other row version is read a
// window of replayWindowFiles files at a time, in the order the replay
// decides them (replayWindow), and dropped when the window is decided.
// Why (bug hunt H-280, devco:D-1018): a compacted store's snapshot is one
// commit holding every row file, and reading the whole chunk's versions
// at once held all 1.26M of them decoded (~1.7 GB) for one commit.
func (b *Backend) replayChunk(ctx context.Context, a *authority, commits []replayCommit, ahead *chunkReads) error {
	replayedCommits.Add(int64(len(commits)))
	r := ahead
	if r == nil {
		var err error
		if r, err = b.readChunk(ctx, commits, a.accepted); err != nil {
			return err
		}
	}
	w, merges := r.window, r.merges
	if err := w.takeOver(ctx, a.accepted); err != nil {
		return err
	}
	if a.graph == nil {
		a.graph = r.graph
	}
	docOf := w.docOf
	mread, err := b.readMerges(ctx, a, commits, r)
	if err != nil {
		return err
	}
	st, accepted, snap := a.state, a.accepted, a.snap
	now := b.clockNow().Unix()
	for ci, c := range commits {
		rosterMoved := false
		actor := st.authorActor(c, docOf)
		c.now, c.made = now, c.at
		if st.orgless {
			if c.made, err = b.commitTime(ctx, a, c, actor); err != nil {
				return err
			}
		}
		listed := len(c.changes) // the files the window reads; a merge's further ones are read by judgeMerge
		var m mergeOwn
		own := c
		if files := merges[c.id]; len(files) > 0 && (st.orgless || st.hasAdmin()) {
			// a merge: only what it changes itself is judged (authoritymerge.go)
			if err = mread.reach(ctx, a, docOf, ci); err != nil {
				return err
			}
			if m, err = b.judgeMerge(ctx, a, w, mread, c, actor, files); err != nil {
				return err
			}
			c, own = m.commit, m.own
			for _, f := range m.orgFiles {
				a.orgFile = append(a.orgFile, orgFileChange{commit: c.id, parent: c.parents[0], author: c.author, path: f.path, blob: f.newBlob, merge: true})
			}
		}
		reason := ""
		switch {
		case len(own.changes) == 0 || c.snapshot:
		case st.orgless:
			reason = st.orglessRefusal(c, actor)
		default:
			reason = st.refusal(own, docOf)
		}
		about := map[string]bool{} // the people whose roster rows c changes
		rejoined := st.rejoinStamp(own, actor, docOf)
		for fi, f := range c.changes {
			if path.Base(f.path) == orgFileName {
				parent := ""
				if len(c.parents) > 0 {
					parent = c.parents[0]
				}
				a.orgFile = append(a.orgFile, orgFileChange{commit: c.id, parent: parent, author: c.author, path: f.path, blob: f.newBlob, merge: c.merge})
			}
			if !isRowFile(f.path) {
				continue
			}
			if fi < listed {
				if err := w.reach(ctx, ci, fi); err != nil {
					return err
				}
			}
			if old, ok := st.docs[f.path]; ok && !st.orgless {
				leftSubject(about, f.path, old)
			}
			reason := reason
			credited := false
			carried := m.carried[f.path]
			if carried {
				reason = "" // each parent's version was judged where it was made
			}
			if reason == "" && !c.snapshot && !carried {
				if d, ok := docOf(f.newBlob); ok && !zeroBlob(f.newBlob) && st.rowAfterLeft(actor, d, now) {
					reason = leftRefusalOf(c)
				} else if reason, credited = st.fileRefusal(c, actor, f, docOf); reason == "" {
					reason = st.removalRefusal(c, actor, f, accepted[f.path], docOf)
				}
				if reason == "" && st.writtenBefore(f, rejoined, docOf) {
					reason = leftRefusalOf(c)
				}
			}
			if reason == "" && !c.snapshot && !m.settled[f.path] {
				reason = st.roleRefusal(c, actor, f, accepted[f.path], b.orgFolderName(), docOf)
			}
			if reason != "" {
				a.refused[c.id] = true
			}
			if reason != "" && (f.newBlob == accepted[f.path] || (zeroBlob(f.newBlob) && accepted[f.path] == "")) {
				// back to the accepted content (a revert of a held change,
				// one that added the file included): nothing to hold
				a.release(c.id, f.path)
				continue
			}
			if reason != "" {
				if _, ok := a.held[f.path]; !ok {
					prev, known := accepted[f.path]
					if !known && !zeroBlob(f.oldBlob) {
						prev = f.oldBlob
					}
					a.trusted[f.path] = prev
					a.holds = append(a.holds, holdEvent{commit: c.id, path: f.path, held: true, trusted: prev})
				}
				a.held[f.path] = HeldChange{Path: f.path, Table: tableOfPath(f.path), ID: strings.TrimSuffix(path.Base(f.path), ".json"),
					Commit: c.id, Author: c.author, Reason: reason}
				continue
			}
			a.release(c.id, f.path)
			was := a.credited[f.path]
			delete(a.credited, f.path) // a held change keeps serving the accepted version, credit and all
			rosterMoved = rosterMoved || rosterTables[tableOfPath(f.path)]
			if zeroBlob(f.newBlob) {
				accepted[f.path] = ""
				st.dropDoc(f.path)
				continue
			}
			accepted[f.path] = f.newBlob
			if d, ok := docOf(f.newBlob); ok {
				if credited {
					a.credited[f.path] = credit{actor: actor, claimed: d.UpdatedBy, hlc: d.HLC, created: zeroBlob(f.oldBlob), commit: c.id}
				}
				if carried {
					if cr, ok := st.carriedCredit(f.path, d, was); ok {
						if cr.commit == "" {
							cr.commit = c.id
						}
						a.credited[f.path] = cr
					}
				}
				stamper := actor
				if c.snapshot && d.UpdatedBy != "" {
					stamper = d.UpdatedBy // the snapshot vouches for the writer each row states
				}
				st.stamp(f.path, d.HLC, stamper, d.content)
				if t := tableOfPath(f.path); kept(t) && (!st.orgless || t == schema.TableProjects) {
					st.setDoc(f.path, d)
					if !st.orgless {
						leftSubject(about, f.path, d)
					}
				}
			}
		}
		st.noteRoles(c, about)
		st.noteLeft(c, about)
		if rosterMoved {
			snap = st.adminSnapshot()
		}
		a.admins[c.id] = snap
	}
	a.snap = snap
	return nil
}

// release ends p's hold by commit (nothing when p was not held).
func (a *authority) release(commit, p string) {
	if _, ok := a.held[p]; !ok {
		delete(a.trusted, p)
		return
	}
	delete(a.held, p)
	delete(a.trusted, p)
	a.holds = append(a.holds, holdEvent{commit: commit, path: p})
}

// refusal is why commit c has no authority over what it changes ("" =
// accepted), judged on the roster before it.
func (s *rosterState) refusal(c replayCommit, docOf func(string) (rosterDoc, bool)) string {
	if !s.hasAdmin() {
		return "" // no admin yet: a personal store, or the org's first commits
	}
	actor := s.authorActor(c, docOf)
	if actor != "" && s.isAdmin(actor) {
		return ""
	}
	// an invite counts only while it is pending, and brings someone back
	// only when it was made since they left
	inv, invited := s.pendingInvite(c.author)
	if made := dayOf(inv.CreatedAt); invited && made != "" && actor != "" && s.left(actor) && made < s.leftDay(actor) {
		invited = false
	}
	if actor != "" && s.left(actor) && !(invited && s.takesUpInvite(c, actor, docOf)) {
		return leftRefusalOf(c)
	}
	if why := s.addsPerson(c, actor, docOf); why != "" {
		return why
	}
	authors := s.authorIDs(c, actor)
	for _, f := range c.changes {
		table := tableOfPath(f.path)
		if (!rosterTables[table] && !membershipTables[table] && !teamInfoTables[table]) || !isRowFile(f.path) {
			continue
		}
		old, hadOld := s.docs[f.path]
		next, hasNext := docOf(f.newBlob)
		if zeroBlob(f.newBlob) {
			hasNext = false
		}
		switch table {
		case schema.TableActorPeriods:
			if why := s.stintRefusal(actor, invited, old, hadOld, next, hasNext); why != "" {
				return why
			}
		case schema.TableActors:
			subject := next
			if !hasNext {
				subject = old
			}
			if actor == "" || !s.ownRosterRow(authors, subject) {
				return "changes another person's roster entry and " + c.author + " is not an admin"
			}
			// naming oneself the owner of an entry someone else had is a
			// takeover, not an own change (devco U-1 class)
			if hadOld && !s.ownRosterRow(authors, old) {
				return "changes another person's roster entry and " + c.author + " is not an admin"
			}
			if hadOld && hasNext && old.Status != next.Status && !invited && (gone(old.Status) || gone(next.Status)) {
				return "changes a roster status and " + c.author + " is not an admin"
			}
		case schema.TableActorContacts:
			subject := next
			if !hasNext {
				subject = old
			}
			if actor == "" || (!slices.Contains(authors, subject.ActorID) && !s.ownedBy(authors, subject.ActorID)) {
				return "changes another person's contacts and " + c.author + " is not an admin"
			}
		case schema.TableInvites:
			subject := next
			if !hasNext {
				subject = old
			}
			if !hadOld || !strings.EqualFold(subject.Email, c.author) || (hasNext && !takenUp(old, next)) {
				return "changes an invite and " + c.author + " is not an admin"
			}
		case schema.TableProjectMembers, schema.TableTeams:
			if why := s.membershipRefusal(c.author, actor, table, old, hadOld, next, hasNext); why != "" {
				return why
			}
		case schema.TableTeamContacts:
			return "changes a team's contacts and " + c.author + " is not an admin (only an admin changes the teams)"
		}
	}
	return ""
}

// takenUp reports whether next is the invite old as its invitee may leave
// it: the same person, projects, roles and teams, its status as it was or
// accepted. What an invite gives and whether it is open is an admin's.
func takenUp(old, next rosterDoc) bool {
	return strings.EqualFold(old.Email, next.Email) && slices.Equal(old.Projects, next.Projects) && slices.Equal(old.Roles, next.Roles) &&
		slices.Equal(old.Teams, next.Teams) && old.CreatedAt == next.CreatedAt && (next.Status == old.Status || next.Status == schema.InviteStatusAccepted) &&
		(next.deleted() || !old.deleted())
}

// addsPerson names what commit c does when it puts a new person on the
// roster (a new actor row that is neither the author's own nor owned by
// them), with an admin stint when one of its new stints has org_role
// admin: "" when it adds nobody. Why (devco T-18): the refusal named the
// first row file it met ("changes another person's contacts") for each of
// the three rows a member add writes, never what the commit did.
func (s *rosterState) addsPerson(c replayCommit, actor string, docOf func(string) (rosterDoc, bool)) string {
	who, admin := "", false
	authors := s.authorIDs(c, actor)
	for _, f := range c.changes {
		// only a new actor or stint adds a person: no other version is
		// read (the replay reads those a window at a time, replayWindow)
		if t := tableOfPath(f.path); !isRowFile(f.path) || zeroBlob(f.newBlob) || (t != schema.TableActors && t != schema.TableActorPeriods) {
			continue
		}
		if _, hadOld := s.docs[f.path]; hadOld {
			continue
		}
		next, ok := docOf(f.newBlob)
		if !ok {
			continue
		}
		switch tableOfPath(f.path) {
		case schema.TableActors:
			if actor == "" || !s.ownRosterRow(authors, next) {
				who = next.ID
				if next.DisplayName != "" {
					who = next.DisplayName + " (" + next.ID + ")"
				}
			}
		case schema.TableActorPeriods:
			if next.OrgRole == orgRoleAdmin && next.ActorID != actor {
				admin = true
			}
		}
	}
	switch {
	case who == "":
		return ""
	case admin:
		return "adds a person, " + who + ", to the roster with an admin stint and " + c.author + " is not an admin"
	}
	return "adds a person, " + who + ", to the roster and " + c.author + " is not an admin"
}

// membershipRefusal judges a non-admin's change of one project_members
// or teams row (devco D-328): a lead of the row's project may change who
// is on that project; a team row is an admin's change only (devco D-694:
// who is on a team decides in which company folder they add rules and
// notes, the same rule the local write guard keeps, so a lead's team
// change refused on their machine is not taken from a hand-made commit
// at sync). Past that only a person taking up their own pending invite
// is read (their own membership of a project the invite names, with
// roles it or the stint already gave; or adding only themselves to a
// team it names). Anything else, a person's own row included, is held
// back: a hand-made membership row would otherwise open another
// project's folders to a contractor.
func (s *rosterState) membershipRefusal(author, actor, table string, old rosterDoc, hadOld bool, next rosterDoc, hasNext bool) string {
	why := "changes who is on a project and " + author + " is neither an admin nor a lead of that project"
	if table == schema.TableTeams {
		why = "changes who is on a team and " + author + " is not an admin (only an admin changes the teams)"
	}
	if actor == "" {
		return why
	}
	if table == schema.TableProjectMembers && (hadOld || hasNext) && (!hadOld || s.leads(actor, old.ProjectID)) && (!hasNext || s.leads(actor, next.ProjectID)) {
		return ""
	}
	inv, ok := s.pendingInvite(author)
	if !ok || !hasNext || next.deleted() {
		return why
	}
	if table == schema.TableProjectMembers {
		own := next.ActorID == actor && (!hadOld || (old.ActorID == actor && old.ProjectID == next.ProjectID && !old.deleted()))
		if !own || next.EndedOn != "" || !inv.Projects.has(next.ProjectID) {
			return why
		}
		for _, r := range next.Roles {
			if !inv.Roles.has(r) && !(hadOld && old.Roles.has(r)) {
				return why
			}
		}
		return ""
	}
	// a team: the joiner adds only themselves to a team the invite names
	if !hadOld || old.deleted() || !inv.Teams.has(old.Handle) || !sameTeam(old, next) {
		return why
	}
	for _, m := range next.Members {
		if m != actor && !old.Members.has(m) {
			return why
		}
	}
	for _, m := range old.Members {
		if !next.Members.has(m) {
			return why
		}
	}
	return ""
}

// sameTeam reports whether two versions of a team row differ at most in
// their actors.
func sameTeam(a, b rosterDoc) bool {
	return a.Handle == b.Handle && a.ProjectID == b.ProjectID && a.DisplayName == b.DisplayName &&
		string(a.Active) == string(b.Active) && a.LeftAt == b.LeftAt && a.deleted() == b.deleted()
}

// authorActor is the actor of commit c's author: by the roster before
// it, or, for a first join, by the actors row the commit itself adds.
func (s *rosterState) authorActor(c replayCommit, docOf func(string) (rosterDoc, bool)) string {
	if actor := s.actorOf(c.author); actor != "" {
		return actor
	}
	for _, f := range c.changes {
		if tableOfPath(f.path) != schema.TableActors || zeroBlob(f.newBlob) {
			continue
		}
		if d, ok := docOf(f.newBlob); ok && strings.EqualFold(d.StableKey, humanKeyPrefix+c.author) {
			return d.ID
		}
	}
	return ""
}

// fileRefusal is why one file of commit c may not be read ("" = it may):
// the writer an authority-gated row states is not the author (R-4), or
// the author is a contractor writing outside their own roster rows and
// projects (R-15). credit is true when the file is read with the author
// credited as its writer: an ordinary row whose stated writer is someone
// else, committed by a member (C35).
func (s *rosterState) fileRefusal(c replayCommit, actor string, f fileChange, docOf func(string) (rosterDoc, bool)) (reason string, credit bool) {
	if zeroBlob(f.newBlob) || (!s.orgless && !s.hasAdmin()) {
		return "", false // a removed file (removalRefusal), or no org yet
	}
	d, ok := docOf(f.newBlob)
	if !ok {
		return "", false // not a row: rowfs reports the file
	}
	role := s.roleIn(c, actor, d)
	if role.Admin {
		return "", false
	}
	if why := s.mergeRefusal(c, actor, f, d); why != "" {
		return why, false
	}
	claimed := []string{d.UpdatedBy}
	if zeroBlob(f.oldBlob) {
		claimed = append(claimed, d.CreatedBy, d.CreatedByID)
	}
	var authors []string // the author's actors, read only when a writer differs
	for _, w := range claimed {
		if w == "" || w == actor {
			continue
		}
		if actor != "" && authors == nil {
			authors = s.authorIDs(c, actor)
		}
		if (actor != "" && s.authorsOwn(c, authors, w, docOf)) || s.stampBy(f.path, d.HLC, w, d.content) {
			continue
		}
		if actor == "" && !s.known(w) {
			continue // neither side is on the roster: nothing to compare
		}
		if actor == "" || gated(tableOfPath(f.path)) {
			return "claims to be written by " + s.name(w) + ", but the commit's author is " + c.author, false
		}
		credit = true // C35: read, with the author named as the writer
	}
	if actor == "" || !role.Contractor {
		return "", credit
	}
	switch tableOfPath(f.path) {
	case schema.TableActors:
		if d.ID == actor || d.Owner == actor {
			return "", credit
		}
	case schema.TableActorContacts, schema.TableActorPeriods:
		if d.ActorID == actor {
			return "", credit
		}
	case schema.TableProjectMembers, schema.TableTeams:
		// refusal already allowed it (a lead's change, or their own invite
		// taken up); a membership row lives in the org folder
		if d.ActorID == actor || d.Members.has(actor) || s.leads(actor, d.ProjectID) {
			return "", credit
		}
	case schema.TableInvites:
		if strings.EqualFold(d.Email, c.author) {
			return "", credit
		}
	}
	if folder, _, ok := rowPlace(f.path); ok && s.folderHoldsProjectOf(folder, actor) {
		return "", credit
	}
	return "written by " + c.author + ", a contractor in this org, outside their projects' folders", false
}

// removalRefusal is why the removal of row file f by commit c is held back
// ("" = it is read): who may not change a row may not take its file away.
// The author is not on the roster and the row's writer is, or the author is
// a contractor outside their projects' folders (their own roster and
// membership rows are refusal's). acceptedBlob is the version the replay
// accepted last ("" none). The file of a deleted row is anyone's to clear
// away: nobody reads it.
func (s *rosterState) removalRefusal(c replayCommit, actor string, f fileChange, acceptedBlob string, docOf func(string) (rosterDoc, bool)) string {
	if !zeroBlob(f.newBlob) || (!s.orgless && !s.hasAdmin()) {
		return ""
	}
	if role := s.roleIn(c, actor, rosterDoc{}); actor != "" && (role.Admin || !role.Contractor) {
		return "" // a member removes any ordinary row, as they may edit it
	}
	d, ok := docOf(acceptedBlob)
	if !ok {
		d, ok = docOf(f.oldBlob)
	}
	if !ok || d.deleted() {
		return ""
	}
	if actor == "" {
		if !s.known(d.UpdatedBy) {
			return "" // neither side is on the roster: nothing to compare
		}
		return "removes a row of " + s.name(d.UpdatedBy) + " and " + c.author + " is not on the roster"
	}
	if crossFile(tableOfPath(f.path)) && !s.orgless {
		return "" // refusal already allowed it
	}
	if folder, _, ok := rowPlace(f.path); ok && s.folderHoldsProjectOf(folder, actor) {
		return ""
	}
	return "removed by " + c.author + ", a contractor in this org, outside their projects' folders"
}

// mergeRefusal is why a non-admin's version d of an actors row may not be
// read: it merges the row into an actor that is not one of the author's
// own. Why (devco:D-1183): a merged actor's email is judged as the actor
// it was merged into, so without this a member who wrote an admin's id
// into merged_into of their own row would be that admin for every reader.
// Judged per file, so a merge commit's own version is checked too.
func (s *rosterState) mergeRefusal(c replayCommit, actor string, f fileChange, d rosterDoc) string {
	if s.orgless || tableOfPath(f.path) != schema.TableActors || d.MergedInto == "" || d.MergedInto == s.docs[f.path].MergedInto {
		return ""
	}
	if slices.Contains(s.authorIDs(c, actor), d.MergedInto) {
		return ""
	}
	return "merges an actor into another person's and " + c.author + " is not an admin"
}

// pinnable reports whether table's rows can be company pinned (a must
// rule, a critical/high hotfix: profilestore.CompanyPinned).
func pinnable(table string) bool {
	return table == schema.TableRules || table == schema.TableHotfixes
}

// pinned reports whether d, a row file of table, is company pinned: a
// live must rule or critical/high hotfix every repo reading its place
// gets in full (profilestore.CompanyPinned; an L3 adapter cannot import
// ops).
func (d rosterDoc) pinned(table string) bool {
	if d.deleted() {
		return false
	}
	switch table {
	case schema.TableRules:
		return d.Severity == schema.RuleSeverityMust
	case schema.TableHotfixes:
		return d.Severity == schema.HotfixSeverityCritical || d.Severity == schema.HotfixSeverityHigh
	}
	return false
}

// roleRefusal is the role rule of the write guard (ops/profilestore
// writeguard.go) applied to a commit made without lore (devco D-851): in
// a store that holds the org folder every folder is company ground, so a
// commit whose author is not an admin (or not on the roster at all) may
// not change a policy, and may change, remove, add or raise to pinned a
// company pinned row only in the folder of a team the author is on at
// that commit (devco D-1039: the team owns its folder's must rules and
// critical/high hotfixes; orgFolder and the store's root stay an
// admin's). Without it a member's plain `git commit` of a must rule, with
// any created_by it liked, reached every teammate's context as a company
// must. The author is judged, never the writer the row states: a forged
// created_by cannot make a row an admin's. acceptedBlob is the version
// the replay accepted last ("" none); a version whose stamp and content
// an admin committed before (a conflict settled with --take other, a
// revert) and a rewrite that leaves the content as it was (a format
// migration) pass. "" = allowed.
func (s *rosterState) roleRefusal(c replayCommit, actor string, f fileChange, acceptedBlob, orgFolder string, docOf func(string) (rosterDoc, bool)) string {
	if s.orgless || !s.hasAdmin() || (actor != "" && s.isAdmin(actor)) {
		return ""
	}
	table := tableOfPath(f.path)
	if table != schema.TablePolicies && !pinnable(table) {
		return ""
	}
	next, hasNext := docOf(f.newBlob)
	if zeroBlob(f.newBlob) {
		hasNext = false
	}
	if hasNext && next.UpdatedBy != "" && s.isAdmin(s.mergedInto(next.UpdatedBy)) && s.stampBy(f.path, next.HLC, next.UpdatedBy, next.content) {
		return "" // an admin's accepted version, carried as it was
	}
	who := c.author + " is not an admin"
	if actor == "" {
		who = c.author + " is not on the roster"
	}
	if table == schema.TablePolicies {
		return "changes a company policy without lore and " + who
	}
	// the author's own team folder: membership as the replay has the
	// roster at this commit, so a leaver's later edit and a newcomer's
	// earlier one are both held (devco D-1039)
	folder, _, placed := rowPlace(f.path)
	teamOwned := placed && teamFolder(folder, orgFolder)
	if teamOwned && actor != "" && s.onTeamOf(actor, folder) {
		return "" // a member changes the rules of their own team's folder
	}
	if teamOwned {
		who += " nor on the team @" + folder + " that owns the folder " + folder
	}
	var prevs []rosterDoc
	for _, sha := range []string{f.oldBlob, acceptedBlob} {
		if d, ok := docOf(sha); ok && !zeroBlob(sha) {
			prevs = append(prevs, d)
		}
	}
	for _, p := range prevs {
		if !p.pinned(table) {
			continue
		}
		if hasNext && next.content == p.content {
			return "" // the same row, rewritten (a format migration)
		}
		return "changes " + pinnedName(table) + " of the company and " + who
	}
	if !hasNext || !next.pinned(table) {
		return ""
	}
	return "adds " + pinnedName(table) + " to the company folder, outside a folder of a team the author is on, and " + who
}

// teamFolder reports whether folder can be a team's own folder (the one
// named like the team's handle, @web -> web): never the org folder
// (orgFolder, "org" when the store names none) nor the store's root,
// which stay an admin's whatever teams exist (devco D-1039).
func teamFolder(folder, orgFolder string) bool {
	if orgFolder == "" {
		orgFolder = rowfs.FolderOrg
	}
	return folder != "" && folder != rowfs.FolderRoot && folder != rowfs.StoreDataDir && folder != orgFolder
}

// orgFolderName is the org folder this clone's store names (lore-store.yaml
// org_folder), "" when it names none.
func (b *Backend) orgFolderName() string { return b.marker.OrgFolder }

// pinnedName names a pinned row of table in a hold's reason.
func pinnedName(table string) string {
	if table == schema.TableHotfixes {
		return "a critical/high hotfix"
	}
	return "a must rule"
}

// onTeamOf reports whether actor is on an active team whose handle is
// folder (a member's add right, profilestore callerTeams).
func (s *rosterState) onTeamOf(actor, folder string) bool {
	for _, d := range s.byTable(schema.TableTeams) {
		if strings.TrimPrefix(d.Handle, "@") != folder || d.LeftAt != "" || string(d.Active) == "false" {
			continue
		}
		if d.Members.has(actor) {
			return true
		}
	}
	return false
}

// forOrgless is a copy of s's roster for checking a store with no org
// folder: roster rows, people's roles and when they left only, no stamps,
// orgless set.
func (s *rosterState) forOrgless() *rosterState {
	out := newRosterState()
	out.orgless = true
	for p, d := range s.docs {
		if t := tableOfPath(p); rosterTables[t] || t == schema.TableProjectMembers {
			out.docs[p] = d
		}
	}
	out.leftSince, out.roles = maps.Clone(s.leftSince), s.cloneRoles()
	return out
}

// rosterFunc gives the org's trusted roster and the org store's HEAD.
type rosterFunc func(ctx context.Context) (*rosterState, string, error)

// SetRosterSource makes org (the clone of the store that holds the org
// folder) the roster this clone's rows are checked against: a client
// store has no roster of its own, and without one a contractor's hand
// commit there was read by everyone (devco R-15). Nil, or a backend that
// is not a clone with an org folder, removes the source. Call it once
// after open, before the first read.
func (b *Backend) SetRosterSource(org *Backend) {
	b.rosterMu.Lock()
	defer b.rosterMu.Unlock()
	if org == nil || org == b || org.mode != modeClone || org.marker.OrgFolder == "" || b.marker.OrgFolder != "" {
		b.rosterFrom, b.rosterAt = nil, nil
		return
	}
	b.rosterAt = org.head
	b.rosterFrom = func(ctx context.Context) (*rosterState, string, error) { return rosterOf(ctx, org) }
}

// rosterSource is the SetRosterSource function, nil when none.
func (b *Backend) rosterSource() rosterFunc {
	b.rosterMu.Lock()
	defer b.rosterMu.Unlock()
	return b.rosterFrom
}

// rosterHead is the roster source's HEAD ("" without one), so a cached
// replay is redone when the org's roster moved.
//
// It reads the org clone's HEAD only. Why (bug hunt H-277, devco:D-1015):
// it asked the roster source, which replays (or decodes the saved replay
// of) the org store's whole history, so every read of a client store
// whose replay was already known paid for the org's whole history.
func (b *Backend) rosterHead(ctx context.Context) string {
	b.rosterMu.Lock()
	at := b.rosterAt
	b.rosterMu.Unlock()
	if at == nil {
		return ""
	}
	h, _ := at(ctx)
	return h
}

// HasOrgFolder reports whether this clone's store holds the org folder
// (lore-store.yaml org_folder).
func (b *Backend) HasOrgFolder() bool { return b.mode == modeClone && b.marker.OrgFolder != "" }

// stintRefusal judges a non-admin's change of one actor_periods row.
func (s *rosterState) stintRefusal(actor string, invited bool, old rosterDoc, hadOld bool, next rosterDoc, hasNext bool) string {
	const who = "changes the roster (a stint) and the author is not an admin"
	switch {
	case actor == "":
		return who
	case !hasNext: // a removed file
		return who
	case next.ActorID != actor:
		return "changes another person's stint and the author is not an admin"
	case next.OrgRole == orgRoleAdmin && (!hadOld || old.OrgRole != orgRoleAdmin):
		return "makes its author an admin and the author is not an admin"
	case !hadOld:
		// a person's own first stint (a join), or a rejoin an admin invited
		if s.stints(actor) == 0 || invited {
			return ""
		}
		return who
	case old.stintFields() != next.stintFields() && !invited:
		return who
	}
	return ""
}

// gone reports a status only an admin sets or lifts (left, archived);
// a person may mark their own leave.
func gone(status string) bool {
	return status == schema.ActorStatusLeft || status == schema.ActorStatusArchived
}

// ownsIn reports whether actor owns agent by the roster before commit
// c, or because c itself adds agent's actors row with actor as its owner
// (devco U-1): a member's first write through a coding agent registers
// the agent in the same commit as the row it writes, and asking only the
// roster before c held the member's own agent back for every reader.
// refusal has already judged that actors row (a non-admin may add only
// rows they own, never take over another person's), so trusting it here
// gives no one a name they could not write themselves.
func (s *rosterState) ownsIn(c replayCommit, actor, agent string, docOf func(string) (rosterDoc, bool)) bool {
	if s.owns(actor, agent) {
		return true
	}
	if s.known(agent) {
		return false // an existing actor changes owner only through an admin
	}
	for _, d := range s.addedActors(c, docOf)[agent] {
		if d.Owner == actor && d.ID != actor {
			return true
		}
	}
	return false
}

// owns reports whether actor owns agent (actors.owner_actor_id).
func (s *rosterState) owns(actor, agent string) bool {
	return s.actorIdx().owned[agent+"\x00"+actor]
}

// authorIDs is every actor on the roster that commit c's author is
// (devco:D-1114, bug hunt H-378): actor (authorActor) and each other
// actor whose key, earlier key or identity contact is the author's
// e-mail. Why: one person can stand on the roster under two rows (an
// identity contact an admin added, a copy made under another identity),
// and a row their agent wrote names whichever one the agent was
// registered to (an actor merged into one of them included, devco:D-1183:
// rows keep the merged id in their history stamps); judging the author by the first row the e-mail matched
// called that person's own agent a forgery once `lore store compact
// --agent-commits` signed its commits with the e-mail. nil when actor is
// "" (the author is not on the roster).
func (s *rosterState) authorIDs(c replayCommit, actor string) []string {
	if actor == "" {
		return nil
	}
	out := []string{actor}
	email := strings.ToLower(strings.TrimSpace(c.author))
	if email == "" {
		return out
	}
	x := s.actorIdx()
	for _, ids := range [][]string{x.byEmail[email], x.byContact[email]} {
		for _, id := range ids {
			if !slices.Contains(out, id) {
				out = append(out, id)
			}
		}
	}
	for _, id := range slices.Clone(out) {
		for _, from := range x.mergedFrom[id] {
			if !slices.Contains(out, from) {
				out = append(out, from)
			}
		}
	}
	return out
}

// authorsOwn reports whether w, the writer a row states, is the commit
// author's own (devco:D-1114): one of the author's actors (authorIDs), an
// agent one of them owns (ownsIn), or an agent whose actors row (on the
// roster, else new in c) names no owner and whose detected-agent key is
// one of theirs (ownAutoKey). Only a writer belonging to a different
// person is a mismatch.
func (s *rosterState) authorsOwn(c replayCommit, authors []string, w string, docOf func(string) (rosterDoc, bool)) bool {
	if slices.Contains(authors, w) {
		return true
	}
	for _, a := range authors {
		if s.ownsIn(c, a, w, docOf) {
			return true
		}
	}
	d, ok := s.actorRowIn(c, w, docOf)
	return ok && d.Owner == "" && s.ownAutoKey(d.StableKey, authors)
}

// actorRowIn is actor id's row: on the roster before c, else the one c
// adds.
func (s *rosterState) actorRowIn(c replayCommit, id string, docOf func(string) (rosterDoc, bool)) (rosterDoc, bool) {
	if ds := s.actorIdx().byID[id]; len(ds) > 0 {
		return ds[0], true
	}
	if ds := s.addedActors(c, docOf)[id]; len(ds) > 0 {
		return ds[0], true
	}
	return rosterDoc{}, false
}

// ownedBy reports whether one of actors owns agent on the roster.
func (s *rosterState) ownedBy(actors []string, agent string) bool {
	for _, a := range actors {
		if s.owns(a, agent) {
			return true
		}
	}
	return false
}

// ownRosterRow reports whether actors row d is the author's own entry:
// one of their actors (authors), an agent one of them owns, or an agent
// that names no owner and whose detected-agent key is one of theirs
// (ownAutoKey; an older lore's agent row may lack owner_actor_id).
func (s *rosterState) ownRosterRow(authors []string, d rosterDoc) bool {
	return slices.Contains(authors, d.ID) || slices.Contains(authors, d.Owner) || (d.Owner == "" && s.ownAutoKey(d.StableKey, authors))
}

// agentAutoKeyPrefix starts a detected agent's stable key:
// agent:auto/<tool>/<the first hex of its owner's act_ id>
// (adapters/identity agentAutoKey; an L3 adapter does not import it).
const agentAutoKeyPrefix = "agent:auto/"

// minAutoKeyHex is the fewest owner hex digits a detected agent's key
// carries (identity's 6-hex key; 10 after a collision).
const minAutoKeyHex = 6

// ownAutoKey reports whether key is the detected-agent key of one of
// actors: its last part is at least minAutoKeyHex hex digits that start
// exactly one roster actor's id, and that actor is one of actors. A
// prefix two roster actors share names nobody (identity widens such a
// key to 10 digits).
func (s *rosterState) ownAutoKey(key string, actors []string) bool {
	rest, ok := strings.CutPrefix(key, agentAutoKeyPrefix)
	if !ok {
		return false
	}
	hex := rest[strings.LastIndexByte(rest, '/')+1:]
	if len(hex) < minAutoKeyHex || strings.Trim(hex, "0123456789abcdef") != "" {
		return false
	}
	x := s.actorIdx()
	named, seen := x.autoKeys[hex]
	if !seen {
		named = s.autoKeyActor(hex)
		x.autoKeys[hex] = named
	}
	return named != "" && slices.Contains(actors, named)
}

// autoKeyActor is the one roster actor whose id's hex starts with hex,
// "" when none or more than one does (ownAutoKey).
func (s *rosterState) autoKeyActor(hex string) string {
	named := ""
	for _, d := range s.byTable(schema.TableActors) {
		if _, idHex, found := strings.Cut(d.ID, "_"); found && strings.HasPrefix(idHex, hex) {
			if named != "" && named != d.ID {
				return ""
			}
			named = d.ID
		}
	}
	return named
}

// Held lists the row files this clone's reads hold back, by path, in
// every folder of the clone. Best
// effort: a history that cannot be read holds nothing back and lists
// nothing.
func (b *Backend) Held(ctx context.Context) ([]HeldChange, error) {
	if err := b.usable(ctx); err != nil {
		return nil, err
	}
	h, err := b.head(ctx)
	if err != nil {
		return nil, err
	}
	// the held files are in the row view saved with the replay: no decode
	// of the whole replay (bug hunt H-277, devco:D-1015)
	a, err := b.rowAuthorityOf(ctx, h)
	if err != nil || a == nil {
		return nil, err
	}
	out := make([]HeldChange, 0, len(a.held))
	for _, hc := range a.held {
		out = append(out, hc) // every folder of the clone: one store, one list
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, nil
}

// heldBlob is what a read serves for path at head: the last accepted
// blob id ("" = nothing) and true when the path is held back.
func (a *authority) heldBlob(p string) (string, bool) {
	if a == nil {
		return "", false
	}
	if _, ok := a.held[p]; !ok {
		return "", false
	}
	return a.trusted[p], true
}

// heldWriteErr turns a stale write of a row the clone's reads hold back
// into a refusal that names the hold (devco U-1): reads serve the
// accepted version of a held row while the file holds the refused one,
// so every write of it failed the version check with a bare "row changed
// since it was read" and no way out. Any other error is returned as is.
//
// It asks what reads ask (rowAuthorityOf), not only the replay kept whole
// in this process: a process that read the row through the saved row view
// holds no such replay, and the write answered a bare "row changed since
// it was read" and "rerun the command" (devco:D-1185).
func (b *Backend) heldWriteErr(ctx context.Context, changes []store.Change, err error) error {
	if err == nil || b.mode != modeClone || !errors.Is(err, store.ErrStale) {
		return err
	}
	head, herr := b.head(ctx)
	if herr != nil {
		return err // the stale write is the answer; the hold only explains it
	}
	a, aerr := b.rowAuthorityOf(ctx, head)
	if aerr != nil || a == nil {
		return err
	}
	for _, c := range changes {
		h, ok := a.held[b.folder.StorePath(c.Row.Table, c.Row.ID)]
		if !ok {
			continue
		}
		refusal := errs.New(errs.PolicyDenied, "git: "+h.Table+" "+h.ID+" is held back in this store (commit "+h.Short()+" by "+h.Author+": "+h.Reason+"), so it cannot be written; nothing was changed")
		if gone, gerr := rowFileGone(filepath.Join(b.work, filepath.FromSlash(h.Path))); gerr == nil && gone {
			return refusal.WithHint(b.putBack(ctx, h, a.trusted[h.Path]))
		}
		return refusal.WithHint("an admin who agrees makes that change with lore (or reverts the commit) and the hold ends; `git -C " + b.work + " show " + h.Short() + "` shows what it changed")
	}
	return err
}

// headIfHeld is HEAD when the clone's last replay holds path back,
// credits its writer (C35) or no replay ran yet, "" otherwise: Get skips
// the git call for the common case of a file nobody's hold names.
func (b *Backend) headIfHeld(ctx context.Context, p string) (string, error) {
	authorityCache.Lock()
	a := authorityCache.byWork[b.work]
	authorityCache.Unlock()
	if a != nil {
		_, held := a.held[p]
		_, credited := a.credited[p]
		if !held && !credited && len(a.held) == 0 {
			return "", nil
		}
	}
	return b.head(ctx)
}

// AuthoredCommit is one commit of the clone a person authored
// (CommitsBy): the audit view of `lore member show --history`.
type AuthoredCommit struct {
	Commit  string
	At      string // author date, YYYY-MM-DD HH:MM (UTC as git wrote it)
	Subject string
	Files   int
	Held    bool // every reader holds back what it changed
}

// maxAuthoredCommits caps the commits CommitsBy lists per clone.
const maxAuthoredCommits = 200

// CommitsBy lists the clone's commits authored by any of emails, newest
// first (merges skipped), each marked when the roster check holds it
// back. Why: the store's git log is the only trail of what a person did
// in it, and what a reader held back is part of that trail (devco R-18).
func (b *Backend) CommitsBy(ctx context.Context, emails []string) ([]AuthoredCommit, error) {
	if err := b.usable(ctx); err != nil || b.mode != modeClone || len(emails) == 0 {
		return nil, err
	}
	h, err := b.head(ctx)
	if err != nil || h == "" {
		return nil, err
	}
	args := []string{"log", "--no-merges", "--fixed-strings", "--regexp-ignore-case", "-z", "--name-only",
		"--max-count=" + strconv.Itoa(maxAuthoredCommits), "--date=format-local:%Y-%m-%d %H:%M", "--format=" + "%x01%H%x00%ad%x00%s%x00"}
	for _, e := range emails {
		args = append(args, "--author=<"+strings.TrimSpace(e)+">")
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: append(args, h, "--"), env: []string{"TZ=UTC"}})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: read the store's history", err)
	}
	held := map[string]bool{}
	a, aerr := b.authorityOf(ctx, h)
	if aerr != nil {
		return nil, aerr // a held commit is never listed as accepted (devco:D-997)
	}
	if a != nil {
		held = a.refused
	}
	var list []AuthoredCommit
	for _, rec := range strings.Split(string(out), commitMark) {
		parts := strings.Split(rec, "\x00")
		if len(parts) < 3 {
			continue
		}
		c := AuthoredCommit{Commit: parts[0], At: parts[1], Subject: parts[2]}
		for _, f := range parts[3:] {
			if f = strings.TrimSpace(f); f != "" {
				c.Files++
			}
		}
		c.Held = held[c.Commit]
		list = append(list, c)
	}
	return list, nil
}

// heldSeenFile is where a folder's last re-served hold set is kept (next
// to the replay file, heldSeenPath), so heldRecheck re-serves only when it
// changes.
const heldSeenFile = "lore-held-seen-"

// heldRecheck lists, for an incremental read, the held and credited
// files of this folder the read did not already cover (changed is the
// read's paths): held ones with an accepted version, and credited ones
// (C35, read at head for creditRow), as blob names to read (name ─▶
// root-relative path), and held ones with none as tombstones that hide
// the row in the cache. Why: a cache filled before the check existed, or before a later
// roster change made a hold, still has the held version; it must never
// stay readable. Runs only when the folder's hold set changed since the
// last time it ran (one small file per folder in the git dir). The caller
// runs done once it has read every returned name: a read that fails (a
// blob this clone lacks, offline) leaves the hold set unrecorded, so the
// next read serves the holds again instead of keeping the held version
// (fail closed, devco:D-997).
func (b *Backend) heldRecheck(ctx context.Context, a *authority, head string, changed []string) (names map[string]string, tombs []store.Row, done func(), err error) {
	done = func() {}
	if a == nil {
		return nil, nil, done, nil
	}
	covered := make(map[string]bool, len(changed))
	for _, p := range changed {
		covered[p] = true
	}
	var keys []string
	mine := a.heldIn(b.folder) // this folder's held and credited files (devco:D-1116)
	for p := range mine.held {
		keys = append(keys, p+"="+a.held[p].Commit)
	}
	for p := range mine.credited {
		keys = append(keys, p+"=credit:"+a.credited[p].commit)
	}
	sort.Strings(keys)
	sig := strings.Join(keys, "\n")
	seen := b.heldSeenPath(strings.NewReplacer("/", "_", ".", "_root").Replace(b.folder.Name()))
	if seen == "" {
		return nil, nil, done, nil
	}
	if old, rerr := os.ReadFile(seen); (rerr == nil && string(old) == sig) || (rerr != nil && sig == "") {
		return nil, nil, done, nil
	}
	names = map[string]string{}
	for p, rel := range mine.held {
		if covered[p] {
			continue
		}
		if blob := a.trusted[p]; blob != "" {
			names[blob] = p
			continue
		}
		docs, rerr := b.readBlobs(ctx, []string{head + ":" + p})
		if rerr != nil {
			return nil, nil, done, rerr
		}
		r, err := rowfs.DecodeRowFile(rel, docs[head+":"+p])
		if err != nil {
			continue
		}
		t, err := store.FromRow(row.Row{Table: r.Table, ID: r.ID, HLC: r.HLC, Deleted: true})
		if err != nil {
			continue
		}
		tombs = append(tombs, t)
	}
	for p := range mine.credited {
		if _, held := a.held[p]; held || covered[p] {
			continue
		}
		names[head+":"+p] = p // a cache that took the stated writer gets the committer
	}
	done = func() {
		if KeepInMemory(ctx) {
			return // a dry run writes no mark (devco:D-1144): the next run serves the holds again
		}
		if os.MkdirAll(filepath.Dir(seen), authorityDirMode) == nil {
			_ = os.WriteFile(seen, []byte(sig), 0o600) // best effort: the worst case is serving the holds again
		}
	}
	return names, tombs, done, nil
}

// fieldCreatedByActorID is the content tables' creator field (schema
// builtin_content.go contentCreatedBy).
const fieldCreatedByActorID = "created_by_actor_id"

// creditRow is r (the row file at root-relative path p) with the commit
// author credited as its writer when the replay credited that version
// (C35): updated_by, and on a version that added the file created_by
// and created_by_actor_id, name the person who committed it, never the
// writer the file states. Any other row, or a version other than the
// credited one (a later write of lore's own), is returned as it is.
func (a *authority) creditRow(p string, r store.Row) store.Row {
	if a == nil || r.Deleted {
		return r
	}
	c, ok := a.credited[p]
	if !ok {
		return r
	}
	var stated struct {
		HLC       string `json:"_hlc"`
		UpdatedBy string `json:"updated_by"`
	}
	if json.Unmarshal(r.Doc, &stated) != nil || stated.HLC != c.hlc || stated.UpdatedBy != c.claimed {
		return r
	}
	writer, err := ids.Parse[ids.Actor](c.actor)
	if err != nil {
		return r
	}
	m, err := r.Decode()
	if err != nil {
		return r
	}
	m.UpdatedBy = writer
	if c.created {
		m.CreatedBy = writer
		if _, has := m.Fields[fieldCreatedByActorID]; has {
			if v, terr := value.TextOf(c.actor); terr == nil {
				m.Fields[fieldCreatedByActorID] = v
			}
		}
	}
	out, err := store.FromRow(m)
	if err != nil {
		return r
	}
	return out
}
