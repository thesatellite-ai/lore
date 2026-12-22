// Package leakcheck decides whether content about to reach something a
// client can read carries internal or personal content (LORE_TEAM_SPEC
// F16, §6.3, ADR TEAM-024). It is pure: callers hand it the items (staged
// files, a commit message, a live write, a landing commit, a PR body) and
// an Index of what is internal, and get findings back.
//
// Three rules, in the spec's words:
//
//  1. id rule — a row whose id belongs to another project, or content that
//     names an internal or personal row id (a pointer alone reveals the
//     hidden row, F15). Exception: actor files a client row references,
//     copied as the allow-listed projection {id, display name, kind}.
//  2. text rule — after normalising (lowercase, Unicode NFKC, punctuation
//     stripped, whitespace collapsed), any run of at least MinRunWords
//     consecutive words that also appears in an internal or personal row.
//  3. secret rule — the credential scanner (security, §6.5 extended set).
//
// CheckCI is the client CI's variant: no index (the CI cannot read the
// store), structure only, and its findings never name an internal id,
// store or org.
//
// This is a copy-paste catch, not a wall (§6.6): paraphrase, --no-verify
// and the web UI pass it. Callers must say so where it matters.
package leakcheck

import (
	"fmt"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/thesatellite-ai/lore/logic/actorsource"
	"github.com/thesatellite-ai/lore/logic/canonjson"
)

// MinRunWords is the text rule's threshold (F16: "any run of ≥ 8
// consecutive words"). Seven matching words are allowed: short shared
// phrases ("send the estimate before the call") are common English.
// ds:def id=team-leak-words-jpw3kpv4 owner=@khanakia stability=stable desc="words in a run the leak text rule matches"
const MinRunWords = 8

// MinContentWords is how many tokens of a MinRunWords-word window must be
// content words (ContentWord) for the window to count as a copy of a
// note (#265). Why: Words splits regex character classes and minified
// code into one- and two-rune fragments (`[A-Za-z0-9_]` is "a za z0 9"),
// so any two regexes that share a class, one in code and one quoted in a
// note, made 8 "words in a row" and refused a commit no allow could fix.
// A window of such fragments is no verbatim copy of anyone's text.
const MinContentWords = MinRunWords / 2

// minContentRunes is the length from which a token holding a letter is a
// content word.
const minContentRunes = 3

// ContentWord reports whether w (one token of Words) is a content word:
// at least minContentRunes runes, one of them a letter. "za", "z0", "9"
// and "127" are not; "the", "order" and "2fa" are.
func ContentWord(w string) bool {
	if utf8.RuneCountInString(w) < minContentRunes {
		return false
	}
	return strings.IndexFunc(w, unicode.IsLetter) >= 0
}

// contentWindow reports whether the window words holds at least
// MinContentWords content words: only such windows are matched (#265).
func contentWindow(words []string) bool {
	n := 0
	for _, w := range words {
		if ContentWord(w) {
			if n++; n >= MinContentWords {
				return true
			}
		}
	}
	return false
}

// Rule names a finding's rule.
type Rule string

// Rules.
const (
	RuleID     Rule = "id"
	RuleRef    Rule = "reference"
	RuleText   Rule = "text"
	RuleSecret Rule = "secret"
	RuleActor  Rule = "actor-projection"
	// RuleSession: a raw tool session id known on this machine appears in
	// text bound for git (AGENT_IDENTITY_DESIGN section 9, OQ14: session
	// ids are machine-local and never shared).
	RuleSession Rule = "session-id"
)

// Item is one thing to check.
type Item struct {
	// Where names it in findings: a repo-relative path, "commit message",
	// "PR body", "live write".
	Where string
	// Path is the repo-relative path for files ("" otherwise); a path under
	// .lore/data/<table>/<id>.json is a row file.
	Path    string
	Content []byte
	// AllowRows names internal rows whose TEXT this item may carry because
	// it is the deliberate transfer of them (`lore move`, §6.4). Only the text
	// rule honours it, and only for this item: every other internal row
	// still blocks, and the id and reference rules are unchanged.
	AllowRows []string
	// LiveRow marks a row file the caller recognised at a path rowPathRe
	// does not (a live-ref row, <folder>/<table>/<id>.json). Its rows
	// reference roster actors by id as any client row does (the actor
	// projection), so the roster-id rule for text outside row files (F-4)
	// does not apply to it: every task written in a linked client repo
	// names its author, and was refused as naming a person of the org.
	LiveRow bool
}

// Index is what the id and text rules compare against: every internal and
// personal row loaded for this repo.
type Index struct {
	// IDs maps an internal or personal row id to its source label
	// ([northwind/acme], [me]).
	IDs map[string]string
	// ProjectIDs are the ids of internal and personal projects.
	ProjectIDs map[string]string
	// actors are roster ids: a client row may reference them (projection).
	actors map[string]bool
	// actorLabels maps a roster actor id to its source label: outside row
	// files (a commit message, a source file) the id itself is an internal
	// detail and blocks like any other row id (F-4).
	actorLabels map[string]string
	// emails maps a lowercased roster email to its actor and source label
	// (F-4: a person's address on the org's roster never goes into a
	// client repo as text; identity trailers aside, see emailHits).
	emails map[string]rosterEmail
	// windows are the text rows in index order, each with the hashes of
	// its MinRunWords-word windows (IndexRow.Windows).
	windows []rowWindows
	// shingles maps the hash of a normalised MinRunWords-word window
	// (WindowHash) to every row id whose text holds it, in index order.
	// Every row is kept (not only the first) so that allowing one row's
	// text for a shared copy never hides a second internal row that holds
	// the same words. Check fills it only with the windows the checked
	// items hold (forItems, devco:D-1105): a check of one commit message
	// never builds the windows of every row of a 10k-row store.
	shingles map[uint64][]string
	// sharedFrom maps the id of a deliberately shared copy to the internal
	// row it was copied from (IndexRow.SharedAs): that copy's row file may
	// carry the source's text, nothing else may.
	sharedFrom map[string]string
	// meta holds the metadata rules' inputs (metarules.go).
	meta metaIndex
}

// IndexRow is one internal row for NewIndex.
type IndexRow struct {
	ID     string
	Table  string
	Label  string
	Texts  []string
	Source string
	// SharedAs lists the ids of copies v0.1.17's `lore share` made of this
	// row (the row's shared_as field, which only the internal side can
	// read; the command is removed in 0.1.18, BATCH 2, but copies already in
	// client repos stay). Such a copy's row file may carry this row's text.
	SharedAs []string
	// Tokens are the row's internal and sensitive metadata values (the
	// exact-token and key-pair rules, METADATA 3.15 step 6).
	Tokens []Token
	// KeyNames are the internal key names a meta_keys row defines (the
	// key-name rule, 3.15 step 1).
	KeyNames []string
	// RepoKey marks a key row of the checked repo itself (not internal):
	// its id and RepoKeyScope feed only the client foreign-key rule (3.11
	// item 1), never the id or text rules.
	RepoKey      bool
	RepoKeyScope string
	// Emails are a roster actor's addresses (its stable key and email
	// contacts), for the email rule; set on actor rows only.
	Emails []string
	// Windows are the hashes of Texts' MinRunWords-word windows (each
	// once), as PrepareWindows computes them; WindowsSet marks them set.
	// Why (devco:D-1105): a caller that keeps index rows between calls
	// keeps these with them, so a check never normalises every row's text
	// again. Unset, NewIndex computes them from Texts.
	Windows    []uint64
	WindowsSet bool
}

// rowWindows is one text row's id and window hashes.
type rowWindows struct {
	id     string
	hashes []uint64
}

// PrepareWindows sets Windows on every row of rows whose text the text
// rule reads (not a roster, project or repo key row), so they can be kept
// with the rows (see IndexRow.Windows).
//
// A big set is split over the cores (devco:D-1142, bug hunt H-405: the
// ~10,000 notes of a team store's full build took a tenth of a cold commit
// check on one core); each row is its own, so the result is the same.
func PrepareWindows(rows []IndexRow) {
	one := func(i int) {
		r := &rows[i]
		if r.RepoKey || r.Table == tableActors || r.Table == tableTeams || r.Table == tableProjects {
			return
		}
		r.Windows, r.WindowsSet = TextWindows(r.Texts), true
	}
	workers := min(runtime.GOMAXPROCS(0), len(rows)/prepareWindowsPerWorker)
	if workers < 2 {
		for i := range rows {
			one(i)
		}
		return
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for i := int(next.Add(1)) - 1; i < len(rows); i = int(next.Add(1)) - 1 {
				one(i)
			}
		})
	}
	wg.Wait()
}

// prepareWindowsPerWorker is how many rows make one more PrepareWindows
// worker worth its start.
const prepareWindowsPerWorker = 256

// TextWindows is the sorted set of WindowHash of every MinRunWords-word
// window of texts that holds words of a note (contentWindow, #265).
func TextWindows(texts []string) []uint64 {
	var out []uint64
	for _, t := range texts {
		words := Words(t)
		for i := 0; i+MinRunWords <= len(words); i++ {
			if !contentWindow(words[i : i+MinRunWords]) {
				continue // #265: regex or code fragments, no words of the note
			}
			out = append(out, WindowHash(words[i:i+MinRunWords]))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// WindowHash is the 64-bit FNV-1a hash of words joined by one space: the
// key of a window in the index. A stable function (not a seeded map hash),
// so hashes kept on disk match the ones a later process computes.
func WindowHash(words []string) uint64 {
	const offset64, prime64 = 14695981039346656037, 1099511628211
	h := uint64(offset64)
	for i, w := range words {
		if i > 0 {
			h = (h ^ ' ') * prime64
		}
		for j := 0; j < len(w); j++ {
			h = (h ^ uint64(w[j])) * prime64
		}
	}
	return h
}

// forItems is idx with shingles holding only the windows the items'
// texts hold: the only keys textHits looks up. idx itself is not changed
// (Check runs items in parallel over one index).
func (idx *Index) forItems(items []Item) *Index {
	want := map[uint64]bool{}
	for _, it := range items {
		ws := contentWords(string(it.Content))
		for i := 0; i+MinRunWords <= len(ws); i++ {
			want[windowAt(ws, i)] = true
		}
	}
	v := *idx
	v.shingles = map[uint64][]string{}
	if len(want) == 0 {
		return &v
	}
	for _, rw := range idx.windows {
		for _, h := range rw.hashes {
			if want[h] && !containsID(v.shingles[h], rw.id) {
				v.shingles[h] = append(v.shingles[h], rw.id)
			}
		}
	}
	return &v
}

// wordPos is one normalised word of checked text and its 1-based line.
type wordPos struct {
	w    string
	line int
}

// contentWords is content's words, line by line, as textHits reads them.
func contentWords(content string) []wordPos {
	var words []wordPos
	for i, l := range strings.Split(content, "\n") {
		for _, w := range Words(l) {
			words = append(words, wordPos{w, i + 1})
		}
	}
	return words
}

// windowAt is the WindowHash of the MinRunWords words of ws from i.
func windowAt(ws []wordPos, i int) uint64 {
	var parts [MinRunWords]string
	for j := range parts {
		parts[j] = ws[i+j].w
	}
	return WindowHash(parts[:])
}

// NewIndex builds an Index. Actor rows feed only the actor exception, never
// the text rule (names are not secrets on their own).
func NewIndex(rows []IndexRow, projectIDs map[string]string) *Index {
	idx := &Index{IDs: map[string]string{}, ProjectIDs: map[string]string{}, actors: map[string]bool{},
		actorLabels: map[string]string{}, emails: map[string]rosterEmail{}, sharedFrom: map[string]string{}}
	for k, v := range projectIDs {
		idx.ProjectIDs[k] = v
	}
	idx.meta = metaIndex{keyNames: map[string]string{}, repoKeys: map[string]string{}}
	for _, r := range rows {
		if r.RepoKey {
			idx.meta.repoKeys[r.ID] = r.RepoKeyScope
			continue
		}
		idx.meta.addMeta(r)
		if r.Table == tableActors || r.Table == tableTeams {
			idx.actors[r.ID] = true
			if r.Label != "" {
				idx.actorLabels[r.ID] = r.Label
			}
			for _, e := range r.Emails {
				if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
					idx.emails[e] = rosterEmail{actor: r.ID, label: r.Label}
				}
			}
			continue
		}
		if r.Table == tableProjects {
			continue
		}
		idx.IDs[r.ID] = r.Label
		for _, c := range r.SharedAs {
			idx.sharedFrom[c] = r.ID
		}
		hs := r.Windows
		if !r.WindowsSet {
			hs = TextWindows(r.Texts)
		}
		if len(hs) > 0 {
			idx.windows = append(idx.windows, rowWindows{id: r.ID, hashes: hs})
		}
	}
	return idx
}

// containsID reports whether ids holds id (shingle owner lists are short).
func containsID(ids []string, id string) bool {
	for _, x := range ids {
		if x == id {
			return true
		}
	}
	return false
}

// Tables with special handling.
const (
	tableActors   = "actors"
	tableTeams    = "teams"
	tableProjects = "projects"
)

// Words normalises text into words: NFKC, lowercase, every rune that is
// not a letter or digit is a separator.
func Words(s string) []string {
	s = norm.NFKC.String(s)
	s = strings.ToLower(s)
	return strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// Finding is one reason to block.
type Finding struct {
	Rule  Rule
	Where string
	// Line is 1-based for text and id hits in a file (0 = not located).
	Line int
	// RowID is the internal row matched (text, id, reference rules).
	RowID string
	// Label is the internal row's source label.
	Label string
	// Words is the length of the matched run (text rule).
	Words int
	// Path is the checked item's repo-relative path ("" for a commit
	// message or PR body), so a caller can name the repo row that leaks.
	Path string
	// Detail explains it in one line.
	Detail string
	// Warn marks a finding that is reported but does not block (see
	// StableKeyBlocks).
	Warn bool
	// Secret is set on a secret-rule finding of a row field (19.4): what
	// a `lore secrets allow` entry for it names. Zero otherwise.
	Secret SecretHit
	// Hash is a text finding's PassageHash (the matched run of words): what
	// a `lore leaks allow --match-hash` entry for it names (#129).
	Hash uint32
	// Passage is a text finding's matched run of words, normalised (Words)
	// and joined by one space: the commit and push checks look for it in
	// the commits the remote already has (#267), in any file.
	Passage string
	// Allowed is the text allow that covered this finding (ID set); such a
	// finding is Warn, so it never blocks, and `lore check leaks` names it.
	Allowed TextAllow
	// Literal is the exact row id, roster actor id or lowercased roster
	// address an id or email finding matched (never printed: the detail
	// names its owner's store only). Why (devco:D-1121): the commit and
	// push checks look for it in the commits the remote already has, so
	// content a commit only carries over (a cherry-pick, a rebase, an edit
	// beside it) is not refused as new; LiteralIn finds it there.
	Literal string
}

// StableKeyBlocks records that a person's stable_key, handle or email in a
// client repo's actor file blocks a commit; it never only warns.
//
// BATCH2 #14 (owner): the commit check blocks client-repo actor files
// carrying stable_key, handle or email, because the client copy of an
// actor is {id, display_name, kind} (F18, FLAG6) and anything more
// publishes a teammate's identity to the client; fail closed (coordinator
// ruling 18:40, BUG-D2). The finding names the file, the actor id and the
// keys (PRINCIPLE EXACT ERRORS). A correct flow never trips it: an
// explicit self-register (which keeps a handle, BATCH2 #15) writes to the
// org store's org/ folder, never to the client repo.
const StableKeyBlocks = true

// TextDetail is the text rule's one-line detail: the internal note by id
// and the run length, plus the threshold, so a user who pasted a shorter
// copy that passed knows where the line is (D-651).
func TextDetail(rowID string, words int) string {
	return fmt.Sprintf("matches internal note %s (%d words in a row; the check blocks a verbatim copy of %d or more words)", rowID, words, MinRunWords)
}

// Describe is the line a refusal prints for f. Plain: the detail, the text
// rule naming the note by id only. explain adds the rule and the source
// label, once: a detail that already names the label ("names a row of
// store acme") does not get it a second time (D-651).
func (f Finding) Describe(explain bool) string {
	detail := f.Detail
	if f.Rule == RuleText && !explain && f.Allowed.ID == "" {
		detail = TextDetail(f.RowID, f.Words)
	}
	if !explain {
		return detail
	}
	if f.Label != "" && !strings.Contains(detail, f.Label) {
		detail += " " + f.Label
	}
	return fmt.Sprintf("[%s rule] %s", f.Rule, detail)
}

// Blocking returns the findings that block (Warn unset).
func Blocking(fs []Finding) []Finding {
	var out []Finding
	for _, f := range fs {
		if !f.Warn {
			out = append(out, f)
		}
	}
	return out
}

// Options tune Check.
type Options struct {
	// Secrets runs the secret rule with SecretScan, the scanner (D4: the
	// composition root passes the core scanner with the committed allow
	// entries). This package imports no scanner (layer L1): a caller that
	// sets Secrets must pass SecretScan, a nil one runs no secret rule.
	Secrets    bool
	SecretScan SecretScan
	// ClientRepo turns on the actor projection rule: in a client repo an
	// actor file may hold only {id, display name, kind} (F18 client copy);
	// in any other repo actor files are the repo's own business.
	ClientRepo bool
	// DataPrefix is this project's repo-relative ".lore/data/" path
	// ("web/.lore/data/" in a monorepo). The project-id rule applies only
	// to row files under it: another project of the same repo checks its
	// own rows from its own hook block. "" = every row file.
	DataPrefix string
	// RepoProjectID is this repo's project id; a row file carrying another
	// project id is an id-rule finding even when the index does not know
	// that id (copied from an unloaded store).
	RepoProjectID string
	// SessionIDs are the raw tool session ids known on this machine
	// (lore.db sessions, saas/pkg/aicoder/sessions.KnownToolSessionIDs).
	// Any of them in an item blocks it (RuleSession); the finding never
	// prints the id.
	SessionIDs []string
	// TextAllows are the text-rule allows of the internal stores (#129):
	// a text finding whose note, passage hash and (when set) path match one
	// is reported as allowed, never blocking.
	TextAllows []TextAllow
	// LoreText is text lore itself ships and writes into repo files (the
	// fixed parts of a render, a pointer block). It is published with lore,
	// so a note that quotes it makes no line of it internal: a text finding
	// it holds is dropped (devco:D-1180). nil holds nothing.
	LoreText *Carried
}

// SecretHit is one secret finding in an item, safe to print: the rule id
// and a masked preview, never the value. Line is 1-based in the item.
type SecretHit struct {
	Line    int
	Rule    string
	Preview string
	// Field names the row field of a row file ("" for other text), and
	// Hash is the match hash (scan.HashMatch; safe to print, it does not
	// reveal the value), so the fix can name the `lore secrets allow`
	// entry that would cover it.
	Field string
	Hash  uint32
}

// SecretScan scans one item for secrets (Options.SecretScan).
type SecretScan func(it Item) []SecretHit

// idRe finds lore row ids in any text (prefix_ + 32 hex, ids.go).
var idRe = regexp.MustCompile(`\b[a-z]{3}_[0-9a-f]{32}\b`)

// rowPathRe recognises .lore/data/<table>/<id>.json (any project folder).
var rowPathRe = regexp.MustCompile(`(?:^|/)\.lore/data/([a-z_]+)/([a-z]{3}_[0-9a-f]{32})\.json$`)

// allowedActorKeys is the projection a client repo may hold for an actor a
// client row references (F16 exception, F18 client copy). A client copy
// carries no origin stamp (SOURCE_OF_TRUTH actors, actorsource
// Copy.Projected): a store id or an HLC naming the writer is not the
// client's to see, so origin_store and origin_version block like any
// other key.
var allowedActorKeys = map[string]bool{
	"_table": true, "_v": true, "id": true, "display_name": true, "name": true, "kind": true,
	"created_at": true, "updated_at": true, "archived_at": true, "active": true,
}

// Row-envelope keys every 0.1.18 row file carries (model/row, STORE_SERVER_SPEC
// 4.1). They hold bookkeeping, not content, so a client actor copy may carry
// them, but only in the shape that names nothing internal:
//   - "_hlc": the edit stamp (time/counter/writer act_ id); always allowed.
//   - "created_by", "updated_by": an act_ id (the writer; actor ids are
//     already public in a client repo, every row's created_by_actor_id is one).
//   - "_o": the provenance block (engine originOf, logic/origin
//     ClientFilter), allowed only with "store": "repo" and the client-safe
//     keys cmd, dir, repo and git {state, commit, branch} as text. PROV8:
//     a client repo keeps the commit id and state of a row born there, and a
//     branch name only when it has an upstream on the client's remote (the
//     engine drops a local-only one; this check cannot see git, so it
//     accepts the key the engine let through). Any other store name, a
//     "moves" list or another key (org, folder, plugin, import, …) would
//     tell the client about an internal place, so it blocks.
//   - "_w": the write stamp, allowed only as {"v": <text>}. Q-R3-3 / OQ7: a
//     client repo gets the lore version only, never "m": no machine id of
//     ours reaches a client.
const (
	envHLC       = "_hlc"
	envCreatedBy = "created_by"
	envUpdatedBy = "updated_by"
	envOrigin    = "_o"
	envWrite     = "_w"
	// The _o members a client copy may hold (logic/origin keys).
	originStoreKey = "store"
	originCmdKey   = "cmd"
	originDirKey   = "dir"
	originRepoKey  = "repo"
	originGitKey   = "git"
	// writeVersionKey is the only _w member a client copy may hold.
	writeVersionKey = "v"
	// repoStoreSource is the repo store's source name (store.Source "repo"):
	// the only origin a client actor copy may name.
	repoStoreSource = "repo"
)

// actorIDRe is a bare actor id (ids.go: act_ + 32 hex).
var actorIDRe = regexp.MustCompile(`^act_[0-9a-f]{32}$`)

// envelopeKeyAllowed reports whether envelope key k with value v may sit in
// a client actor copy (see the key list above). Fails closed: an unknown
// key or an unexpected shape is not allowed.
func envelopeKeyAllowed(k string, v canonjson.Value) bool {
	switch k {
	case envHLC:
		_, ok := v.AsString()
		return ok
	case envCreatedBy, envUpdatedBy:
		s, ok := v.AsString()
		return ok && actorIDRe.MatchString(s)
	case envOrigin:
		o, ok := v.AsObject()
		if !ok {
			return false
		}
		for ok2, ov := range o {
			switch ok2 {
			case originStoreKey:
				if s, _ := ov.AsString(); s != repoStoreSource {
					return false
				}
			case originCmdKey, originDirKey, originRepoKey:
				if _, isText := ov.AsString(); !isText {
					return false
				}
			case originGitKey:
				if !onlyTextKeys(ov, clientGitKeys) {
					return false
				}
			default:
				return false
			}
		}
		return true
	case envWrite:
		return onlyTextKeys(v, clientWriteKeys)
	}
	return false
}

// clientGitKeys are the _o.git members a client copy may hold (PROV8).
var clientGitKeys = map[string]bool{"state": true, "commit": true, "branch": true}

// clientWriteKeys are the _w members a client copy may hold (Q-R3-3: v
// only, never the machine id m).
var clientWriteKeys = map[string]bool{writeVersionKey: true}

// onlyTextKeys reports whether v is an object whose every member is in
// allowed and holds text. Fails closed on any other shape.
func onlyTextKeys(v canonjson.Value, allowed map[string]bool) bool {
	m, ok := v.AsObject()
	if !ok {
		return false
	}
	for k, mv := range m {
		if _, isText := mv.AsString(); !isText || !allowed[k] {
			return false
		}
	}
	return true
}

// originMovesKey / moveToKey are the move entries of _o (engine/move.go).
const (
	originMovesKey = "moves"
	moveToKey      = "moved_to"
)

// originIsRepo reports whether a 0.1.18 row's provenance block (its "_o"
// value, nil when absent) says the row belongs in the repo it sits in: it
// was created in the repo store, or its last move put it there (`lore
// move … --to repo`, a deliberate choice). A row with no _o (v0.1.17, or
// written before provenance existed) is judged by the other rules only.
//
// Why: a 0.1.18 store row carries no project_id when it has no project (a
// global memory), so CI mode's project rule cannot see it; the provenance
// says where it was written. A copy of a store's row file committed into a
// client repo names that store in _o.store, so it is caught without any
// store access, and the finding names no store.
// An absent "_o" reads as null (canonjson's zero Value).
func originIsRepo(o canonjson.Value) bool {
	if o.IsNull() {
		return true
	}
	m, ok := o.AsObject()
	if !ok {
		return false
	}
	if moves, ok := m[originMovesKey].AsArray(); ok && len(moves) > 0 {
		last, ok := moves[len(moves)-1].AsObject()
		return ok && last.Str(moveToKey) == repoStoreSource
	}
	return m.Str(originStoreKey) == repoStoreSource
}

// actorFileName is the file an actor finding names: the item's path, or
// where it was found when it has none.
func actorFileName(it Item) string {
	if it.Path != "" {
		return it.Path
	}
	return it.Where
}

// actorExtraKeys lists the keys of an actor row document that a client
// repo's copy may not hold: anything outside allowedActorKeys that is not
// empty and not an allowed envelope key. Sorted, nil when the copy is clean.
func actorExtraKeys(doc canonjson.Object) []string {
	var extra []string
	for k, v := range doc {
		if allowedActorKeys[k] || emptyValue(v) || envelopeKeyAllowed(k, v) {
			continue
		}
		extra = append(extra, k)
	}
	sort.Strings(extra)
	return extra
}

// Check runs the id, text and secret rules over items against idx. idx may
// be nil only when the caller decided there is nothing internal loaded
// (then only the secret and project-id rules run).
//
// Items are checked in parallel, one worker per CPU (C-9: `lore check
// leaks --as-client` scanned a 10 000-file repo's 74 MB of tracked text
// for secrets on one core, 70 s). idx is only read once built and
// o.SecretScan must be safe for concurrent use (the shared gitleaks
// scanner is: P3-PERF-1). The findings are gathered in item order, then
// sorted, so the result is the same as one item at a time.
func Check(items []Item, idx *Index, o Options) []Finding {
	secrets := o.SecretScan
	if !o.Secrets {
		secrets = nil
	}
	projected := projectedActors(items)
	if idx != nil && idx.shingles == nil {
		idx = idx.forItems(items) // devco:D-1105: only the windows these items hold
	}
	per := make([][]Finding, len(items))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range min(runtime.GOMAXPROCS(0), len(items)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= len(items) {
					return
				}
				per[i] = checkItem(items[i], idx, o, secrets, projected)
			}
		}()
	}
	wg.Wait()
	var out []Finding
	for _, f := range per {
		out = append(out, f...)
	}
	sortFindings(out)
	return out
}

// projectedActors are the actor ids whose row file (.lore/data/actors/<id>.json,
// or a live row <folder>/actors/<id>.json) is among items: the client repo
// receives that actor's projection with them, so its id named beside it is
// nothing new there (lore's own land commit lists the ids of the rows it
// lands, the actor copy among them, and the pre-push check refused it).
func projectedActors(items []Item) map[string]bool {
	out := map[string]bool{}
	for _, it := range items {
		if m := rowPathRe.FindStringSubmatch(it.Path); m != nil && m[1] == tableActors {
			out[m[2]] = true
		} else if m := liveActorPathRe.FindStringSubmatch(it.Path); it.LiveRow && m != nil {
			out[m[1]] = true
		}
	}
	return out
}

// liveActorPathRe is a live-ref actor row file, <folder>/actors/<id>.json.
var liveActorPathRe = regexp.MustCompile(`(?:^|/)` + tableActors + `/([a-z]{3}_[0-9a-f]{32})\.json$`)

// checkItem is Check's rules over one item; secrets is nil when the
// secret rule is off; projected is projectedActors of the whole check.
func checkItem(it Item, idx *Index, o Options, secrets SecretScan, projected map[string]bool) []Finding {
	var out []Finding
	content := string(it.Content)
	if table, id, ok := profileRowFile(it.Path); ok && o.ClientRepo {
		// TP-7 (TEAM_PROFILES 7 layer 4): a profile row file in a
		// client repo blocks, whatever it holds.
		out = append(out, profileHit(it, table, id))
	}
	if m := rowPathRe.FindStringSubmatch(it.Path); m != nil {
		out = append(out, checkRowFile(it, m[1], m[2], idx, o)...)
	} else if idx != nil {
		out = append(out, idHits(it, content, idx, projected, o.TextAllows)...)
		out = append(out, emailHits(it, content, idx, o.TextAllows)...)
	}
	if idx != nil {
		allowed := allowedRows(it, idx)
		out = append(out, textHits(it, content, idx, allowed, o.TextAllows)...)
		out = append(out, metaHits(it, content, idx, allowed, o.TextAllows)...) // METADATA 3.15 steps 1, 6
	}
	out = append(out, sessionHits(it, content, o.SessionIDs)...)
	if secrets != nil {
		for _, h := range secrets(it) {
			detail := "credential pattern " + h.Rule + " (" + h.Preview + ")"
			if h.Field != "" {
				detail = "credential pattern " + h.Rule + " in field " + h.Field + " (" + h.Preview + ")"
			}
			f := Finding{Rule: RuleSecret, Where: it.Where, Line: h.Line, Detail: detail}
			if h.Field != "" {
				f.Secret = h
			}
			out = append(out, f)
		}
	}
	if o.LoreText != nil {
		out = slices.DeleteFunc(out, func(f Finding) bool { return f.Rule == RuleText && o.LoreText.Holds(f) })
	}
	for i := range out {
		out[i].Path = it.Path
	}
	return out
}

// sessionHits finds every known tool session id in content (section 9).
// The detail names the rule, never the id: the finding itself may be
// printed into a CI log.
func sessionHits(it Item, content string, sessionIDs []string) []Finding {
	var out []Finding
	for _, id := range sessionIDs {
		if id == "" {
			continue
		}
		for from := 0; ; {
			i := strings.Index(content[from:], id)
			if i < 0 {
				break
			}
			off := from + i
			from = off + len(id)
			if LocalPathSegment(content, off, len(id)) {
				continue // a folder named after the session (localpath.go)
			}
			out = append(out, Finding{Rule: RuleSession, Where: it.Where, Line: lineOf(content, off),
				Detail: "an agent's tool session id (machine-local, never shared; remove it from the text)"})
			break
		}
	}
	return out
}

// allowedRows is the set of internal rows whose text item may carry: the
// caller's AllowRows plus, for the row file of a deliberately shared copy,
// the row it was copied from (Index.sharedFrom).
func allowedRows(it Item, idx *Index) map[string]bool {
	out := map[string]bool{}
	for _, id := range it.AllowRows {
		out[id] = true
	}
	if m := rowPathRe.FindStringSubmatch(it.Path); m != nil {
		if src, ok := idx.sharedFrom[m[2]]; ok {
			out[src] = true
		}
	}
	return out
}

// DetailOtherProject is the detail of a row whose project_id is not the
// repo's project (callers match it to name `lore sync fix-projects`: two
// project rows after two inits were merged).
const DetailOtherProject = "row of another project"

// DetailRosterEmail starts the detail of a finding that names a roster
// person's email ("… of <label>"); the host tells such a hit in lore's own
// _meta.json apart by it (devco:D-705).
const DetailRosterEmail = "names the email of a person on the roster of "

// checkRowFile applies the id rule to one row file.
func checkRowFile(it Item, table, id string, idx *Index, o Options) []Finding {
	var out []Finding
	doc := decodeDoc(it.Content) // a broken row file is the sync check's business
	if idx != nil {
		if label, ok := idx.IDs[id]; ok {
			out = append(out, Finding{Rule: RuleID, Where: it.Where, RowID: id, Label: label, Detail: "id belongs to " + label})
		}
	}
	if table == tableActors {
		if !o.ClientRepo {
			return out
		}
		if extra := actorExtraKeys(doc); len(extra) > 0 {
			// BATCH2 #14: every extra key blocks (StableKeyBlocks), and the
			// reason names the file, the actor id and the keys.
			out = append(out, Finding{Rule: RuleActor, Where: it.Where, RowID: id, Path: it.Path, Warn: !StableKeyBlocks,
				Detail: "actor " + id + " in client-repo file " + actorFileName(it) + " carries " + strings.Join(extra, ", ") +
					": a client repo may hold only {id, display name, kind} of an actor (privacy rule); trim every actor copy with: " + ActorCopyFix})
		}
		return out
	}
	if o.ClientRepo && !originIsRepo(doc[envOrigin]) {
		out = append(out, Finding{Rule: RuleID, Where: it.Where, RowID: id, Detail: "row written in another store (its provenance is not this repo's)"})
	}
	if pid := doc.Str("project_id"); o.RepoProjectID != "" && pid != "" && pid != o.RepoProjectID && (o.DataPrefix == "" || strings.HasPrefix(it.Path, o.DataPrefix)) {
		label := ""
		if idx != nil {
			label = idx.ProjectIDs[pid]
		}
		out = append(out, Finding{Rule: RuleID, Where: it.Where, RowID: id, Label: label, Detail: DetailOtherProject})
	}
	if idx != nil {
		refs := refsIn(doc)
		if table == tableMetaKeys {
			// 3.11 R2-Q1: a client key row's origin may name a store key id.
			refs = refsIn(withoutKey(doc, keyOriginField))
		}
		refs = append(refs, metaEntryIDs(doc)...) // 3.15 step 3: meta map keys too
		if o.ClientRepo {
			out = append(out, foreignKeyHits(it, id, doc, idx)...)
		}
		for _, ref := range refs {
			if ref == id {
				continue
			}
			if label, ok := idx.IDs[ref]; ok {
				out = append(out, Finding{Rule: RuleRef, Where: it.Where, RowID: ref, Label: label, Detail: "refers to a row of " + label + " (pointers flow inward only, F15)"})
			}
		}
		for _, pid := range projectRefsIn(doc) {
			if label, ok := idx.ProjectIDs[pid]; ok {
				out = append(out, Finding{Rule: RuleRef, Where: it.Where, Label: label, Detail: "points into " + label + " (pointers flow inward only, F15)"})
			}
		}
	}
	return out
}

// emptyValue: a key present with null, "" or false carries no information
// (the engine writes every column; an unset handle is not a leak).
func emptyValue(v canonjson.Value) bool {
	switch v.Kind() {
	case canonjson.KindNull:
		return true
	case canonjson.KindString:
		s, _ := v.AsString()
		return s == ""
	case canonjson.KindBool:
		b, _ := v.AsBool()
		return !b
	case canonjson.KindNumber, canonjson.KindArray, canonjson.KindObject:
	}
	return false
}

// refsIn returns every row id appearing as a string value anywhere in doc.
func refsIn(doc canonjson.Object) []string {
	var out []string
	var walk func(v canonjson.Value)
	walk = func(v canonjson.Value) {
		if s, ok := v.AsString(); ok {
			out = append(out, idRe.FindAllString(s, -1)...)
		}
		if arr, ok := v.AsArray(); ok {
			for _, e := range arr {
				walk(e)
			}
		}
		if obj, ok := v.AsObject(); ok {
			for _, e := range obj {
				walk(e)
			}
		}
	}
	walk(canonjson.ObjectValue(doc))
	return out
}

// withoutKey is a shallow copy of doc without k.
func withoutKey(doc canonjson.Object, k string) canonjson.Object {
	out := make(canonjson.Object, len(doc))
	for dk, v := range doc {
		if dk != k {
			out[dk] = v
		}
	}
	return out
}

// projectRefKeys are the reference fields that name another project (C16).
var projectRefKeys = []string{"entity_project_id", "dst_project_id"}

func projectRefsIn(doc canonjson.Object) []string {
	var out []string
	for _, k := range projectRefKeys {
		if s := doc.Str(k); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// idHits finds internal ids named in any other content (source, message);
// a roster actor id in projected (projectedActors) is not one. A row id
// (not a person's) carries RowNameHash, so an allow in that row's own
// store (`lore leaks allow --note <id> --match-hash <n>`) clears it where
// the id is named on purpose (#261: a provenance line citing the row a
// file was built from); such a finding is reported as Warn. A roster id
// never gets a hash: a person on the roster is not allowed out by a note.
func idHits(it Item, content string, idx *Index, projected map[string]bool, allows []TextAllow) []Finding {
	var out []Finding
	seen := map[string]bool{}
	for _, loc := range idRe.FindAllStringIndex(content, -1) {
		id := content[loc[0]:loc[1]]
		label, ok := idx.IDs[id]
		isRow := ok
		detail := "names a row of " + label
		if !ok && !it.LiveRow && !projected[id] {
			// F-4: a roster actor id outside a row file (the projection
			// rule covers row files) names a person of the org
			if label, ok = idx.actorLabels[id]; ok {
				detail = "names a person on the roster of " + label
			}
		}
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		f := Finding{Rule: RuleID, Where: it.Where, Path: it.Path, Line: lineOf(content, loc[0]), RowID: id, Label: label, Detail: detail, Literal: id}
		if isRow {
			f.Hash = RowNameHash(id)
			if a, aok := matchTextAllow(allows, id, f.Hash, it.Path); aok {
				f.Warn, f.Allowed = true, a
				f.Detail = detail + ", allowed by " + a.ID + allowedWhy(a)
			}
		}
		out = append(out, f)
	}
	return out
}

// RowNameHash is the hash an allow for a row id named in a file keys it by
// (#261): PassageHash of the id's words, the same number `lore leaks allow
// --phrase <id>` computes, so the printed --match-hash and the phrase
// spelling write one allow.
func RowNameHash(id string) uint32 { return PassageHashText(id) }

// IsRowID reports whether s is one whole row id as the id rule finds it
// (a three-letter prefix and 32 hex digits).
func IsRowID(s string) bool {
	loc := idRe.FindStringIndex(s)
	return loc != nil && loc[0] == 0 && loc[1] == len(s)
}

// emailRe finds email addresses in text (loose: the roster decides).
var emailRe = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}`)

// identityTrailerRe is a git identity trailer line (Signed-off-by:,
// Co-authored-by:): it names the commit's people by design, as the author
// line does, so the email rule skips it.
var identityTrailerRe = regexp.MustCompile(`(?i)^[a-z-]+-by:`)

// rosterEmail is the roster actor an address belongs to and its store's
// label.
type rosterEmail struct {
	actor, label string
}

// emailHits finds roster emails (F-4) in content outside row files. The
// finding names the store label, never the address's owner. It carries
// the actor's id and EmailHash, so an allow in the roster's store (`lore
// leaks allow --note <actor> --file <path> --match-hash <n>`, printed under
// the refusal) lets an address that is there on purpose through, as a row
// id named on purpose is (#261). Why (devco:D-1121): the refusal offered
// no allow at all, so --no-verify, which turns every check off, was the
// only way past an address that must be in a file (a config owner line).
// Such a finding is Warn and names the allow.
func emailHits(it Item, content string, idx *Index, allows []TextAllow) []Finding {
	if len(idx.emails) == 0 {
		return nil
	}
	var out []Finding
	seen := map[string]bool{}
	for _, loc := range emailRe.FindAllStringIndex(content, -1) {
		e := strings.ToLower(content[loc[0]:loc[1]])
		who, ok := idx.emails[e]
		if !ok || seen[e] {
			continue
		}
		start := strings.LastIndexByte(content[:loc[0]], '\n') + 1
		if identityTrailerRe.MatchString(strings.TrimSpace(content[start:loc[0]])) {
			continue
		}
		seen[e] = true
		f := Finding{Rule: RuleID, Where: it.Where, Line: lineOf(content, loc[0]), RowID: who.actor, Label: who.label,
			Detail: DetailRosterEmail + who.label, Hash: EmailHash(e), Literal: e}
		if a, aok := matchTextAllow(allows, who.actor, f.Hash, it.Path); aok {
			f.Warn, f.Allowed = true, a
			f.Detail += ", allowed by " + a.ID + allowedWhy(a)
		}
		out = append(out, f)
	}
	return out
}

// EmailHash is the hash an allow for a roster address keys it by
// (devco:D-1121): PassageHashText of the lowercased address, the number a
// refusal prints and `lore leaks allow --phrase <address>` computes.
func EmailHash(addr string) uint32 { return PassageHashText(strings.ToLower(strings.TrimSpace(addr))) }

// IsEmail reports whether s is one whole address as the email rule finds
// it.
func IsEmail(s string) bool {
	loc := emailRe.FindStringIndex(s)
	return loc != nil && loc[0] == 0 && loc[1] == len(s)
}

// LiteralIn reports whether content holds lit (a Finding.Literal) as a
// whole token, the way the id or email rule would find it there: an
// address case-insensitively, a row id exactly.
func LiteralIn(content, lit string) bool {
	if lit == "" {
		return false
	}
	if strings.Contains(lit, "@") {
		for _, m := range emailRe.FindAllString(content, -1) {
			if strings.EqualFold(m, lit) {
				return true
			}
		}
		return false
	}
	for _, m := range idRe.FindAllString(content, -1) {
		if m == lit {
			return true
		}
	}
	return false
}

// AllowCoversLiteral reports whether an allow of row rowID with hash h lets
// its literal into the file at path: the check that a copy of an id or
// address there may be one an allow let in, not one the repo holds on its
// own (devco:D-1121, as AllowCoversRun is for a passage).
func AllowCoversLiteral(allows []TextAllow, rowID string, h uint32, path string) bool {
	if h == 0 {
		return false
	}
	_, ok := matchTextAllow(allows, rowID, h, path)
	return ok
}

// textHits finds runs of ≥ MinRunWords words shared with an internal row:
// one finding per run (#226: per passage, not only the longest run of each
// row, so the refusal lists every passage an allow must name).
// Rows in allowed are skipped (a deliberate shared copy of them). A run a
// text allow covers (#129) is reported apart, as an allowed (Warn)
// finding, and never hides a second run of the same row that is not
// covered: each run is measured from its own first word.
func textHits(it Item, content string, idx *Index, allowed map[string]bool, allows []TextAllow) []Finding {
	if len(idx.shingles) == 0 {
		return nil
	}
	words := contentWords(content)
	hashes := make([]uint64, max(len(words)-MinRunWords+1, 0))
	for i := range hashes {
		hashes[i] = windowAt(words, i)
	}
	window := func(i int) uint64 { return hashes[i] }
	seen := map[string]bool{}
	var blocking, covered []Finding
	for i := 0; i+MinRunWords <= len(words); i++ {
		key := window(i)
		for _, row := range idx.shingles[key] {
			if allowed[row] {
				continue
			}
			if i > 0 && containsID(idx.shingles[window(i-1)], row) {
				continue // inside a run that started earlier: measured there
			}
			n := MinRunWords
			for i+n < len(words) && containsID(idx.shingles[window(i+n-MinRunWords+1)], row) {
				n++
			}
			run := make([]string, n)
			for j := range run {
				run[j] = words[i+j].w
			}
			h := PassageHash(run)
			f := Finding{Rule: RuleText, Where: it.Where, Line: words[i].line, RowID: row, Label: idx.IDs[row], Words: n,
				Detail: TextDetail(row, n), Hash: h, Passage: strings.Join(run, " ")}
			if a, ok := coveringAllow(allows, row, run, h, it.Path); ok {
				f.Warn, f.Allowed, f.Detail = true, a, AllowedDetail(row, n, a)
				covered = append(covered, f)
				continue
			}
			// #226: every uncovered run is its own finding (one per passage
			// of the note), so one round of allows covers them all; the
			// same passage twice in the item is named once
			if k := row + "\x00" + strconv.FormatUint(uint64(h), 10); !seen[k] {
				seen[k] = true
				blocking = append(blocking, f)
			}
		}
	}
	return append(blocking, covered...)
}

func lineOf(s string, off int) int {
	if off < 0 || off > len(s) {
		return 0
	}
	return strings.Count(s[:off], "\n") + 1
}

func sortFindings(fs []Finding) {
	sort.SliceStable(fs, func(i, j int) bool {
		if fs[i].Where != fs[j].Where {
			return fs[i].Where < fs[j].Where
		}
		if fs[i].Line != fs[j].Line {
			return fs[i].Line < fs[j].Line
		}
		return fs[i].RowID < fs[j].RowID
	})
}

// CIFinding is a CI-mode finding: it names the place and the kind of
// problem only — never an internal id, store, org or folder.
type CIFinding struct {
	// Where is "<table> row file" or a reference field description; the
	// row id itself is withheld (it may be an internal id).
	Where  string
	Detail string
	// Path is the repo-relative file (a path names nothing internal), and
	// Fix the one command that repairs it ("" when the author must remove
	// the file by hand), so the CI line is actionable (user report).
	Path string
	Fix  string
}

// CheckCI is the client CI's check (F16 CI mode): it needs no store. For
// every row file under .lore/data it checks that the file's project_id and
// reference project fields are this repo's (repoProjectID) and that actor
// files hold only the allowed projection; a team profile row file
// (profileTables, TP-7) blocks outright. files maps repo-relative paths to
// content.
func CheckCI(files map[string][]byte, repoProjectID string) []CIFinding {
	return CheckCIMode(files, repoProjectID, CIClientRules)
}

// CIMode chooses which actor copies a CI check accepts (CheckCIMode).
type CIMode int

const (
	// CIClientRules holds every actor copy to the client projection
	// ({id, display name, kind}): the hand-over check (--as-client), where
	// the repo is about to become the client's.
	CIClientRules CIMode = iota
	// CIOwnCopiesKept also accepts the full actor copy lore writes in an
	// org's own repo (Q-R2-2: stable_key and handle, stamped with an org
	// origin; OwnRepoActorCopy). `lore check leaks --ci` runs with no store
	// and cannot read the org config, so the stamp is what tells it the
	// copy came from an own repo's write: lore never stamps a copy in a
	// client repo or a repo outside any org (actorsource Copy.Projected).
	// An unstamped copy, a 0.1.17 copy and `_o` still block.
	CIOwnCopiesKept
)

// ownCopyKeys are the keys a full actor copy of an org's own repo adds to
// the projection (actorsource: the source's identity fields and the stamp).
var ownCopyKeys = map[string]bool{
	actorsource.FieldStableKey: true, actorsource.FieldHandle: true, actorsource.FieldKeyAliases: true,
	actorsource.FieldOriginStore: true, actorsource.FieldOriginVersion: true,
}

// ownOriginPrefixes start the origin_store of a copy written inside an org:
// the roster store's id (sto_…) or the org entry's identity (org:<org>).
var ownOriginPrefixes = []string{"sto_", actorsource.OriginOrgPrefix}

// formatVersionOwn is the row format lore 0.1.18 writes (model/row
// FormatVersion); a 0.1.17 copy (_v 1) is never an own-repo copy of this
// release, so `lore migrate run` still trims it.
const formatVersionOwn = 2

// OwnRepoActorCopy reports whether doc is the full actor copy lore 0.1.18
// writes in an org's own repo: format 2, an origin_store naming an org
// origin and an origin_version (devco R-13: `lore check leaks --ci` failed
// every own repo where a teammate had written a row, on the copies lore
// itself wrote, and hinted `lore migrate run`, which keeps them).
func OwnRepoActorCopy(doc canonjson.Object) bool {
	if v, ok := doc["_v"].AsNumber(); !ok || v != strconv.Itoa(formatVersionOwn) {
		return false
	}
	if doc.Str(actorsource.FieldOriginVersion) == "" {
		return false
	}
	origin := doc.Str(actorsource.FieldOriginStore)
	for _, p := range ownOriginPrefixes {
		if strings.HasPrefix(origin, p) && len(origin) > len(p) {
			return true
		}
	}
	return false
}

// repoRosterKeys are the keys a roster row adds to the projection when the
// repo itself is the roster (RepoRosterActorRow): a person's stable key,
// handle and key aliases, an agent's label and owner.
var repoRosterKeys = map[string]bool{
	actorsource.FieldStableKey: true, actorsource.FieldHandle: true, actorsource.FieldKeyAliases: true,
	actorLabelKey: true, actorOwnerKey: true,
}

// Actor fields of an agent's roster row (schema actors: label,
// owner_actor_id).
const (
	actorLabelKey = "label"
	actorOwnerKey = "owner_actor_id"
)

// RepoRosterActorRow reports whether doc is a roster row lore 0.1.18 wrote
// into a repo outside any org, where the repo is the roster (`lore actor
// register`, `lore agent start`, and a `lore sync` landing them from the
// live ref: Q12): format 2, lore's write stamp (`_w` with its version) and
// no origin stamp, since only a copy of an org's roster is stamped (devco
// S-16, a regression of R-13: `lore check leaks --ci` refused these rows
// in every no-org repo where a person had registered, and hinted `lore
// migrate run`, which keeps them as the roster needs them for `--assign
// @handle`). A hand-made copy, a 0.1.17 copy and `_o` still block, and
// `--as-client` (CIClientRules) holds every copy to the projection.
func RepoRosterActorRow(doc canonjson.Object) bool {
	if v, ok := doc["_v"].AsNumber(); !ok || v != strconv.Itoa(formatVersionOwn) {
		return false
	}
	if doc.Str(actorsource.FieldOriginStore) != "" || doc.Str(actorsource.FieldOriginVersion) != "" {
		return false
	}
	w, ok := doc[envWrite].AsObject()
	if !ok {
		return false
	}
	v, ok := w[writeVersionKey].AsString()
	return ok && v != ""
}

// CheckCIMode is CheckCI with the actor-copy rule mode chose.
func CheckCIMode(files map[string][]byte, repoProjectID string, mode CIMode) []CIFinding {
	var out []CIFinding
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	repoKeys := ciRepoKeys(files) // METADATA 3.15 step 4
	for _, p := range paths {
		if table, _, ok := profileRowFile(p); ok {
			// TP-7: a client repo never holds a team profile row.
			out = append(out, profileCIHit(table))
			continue
		}
		m := rowPathRe.FindStringSubmatch(p)
		if m == nil {
			continue
		}
		table := m[1]
		doc, ok := decodeObject(files[p])
		if !ok {
			continue
		}
		where := table + " row file"
		out = append(out, ciMetaFindings(where, table, doc, repoKeys)...)
		if table == tableActors {
			// BATCH2 #14: name the keys (exact reason); the id stays
			// withheld as for every CI finding.
			extra := actorExtraKeys(doc)
			switch {
			case mode != CIOwnCopiesKept:
			case OwnRepoActorCopy(doc):
				extra = slices.DeleteFunc(extra, func(k string) bool { return ownCopyKeys[k] })
			case RepoRosterActorRow(doc):
				extra = slices.DeleteFunc(extra, func(k string) bool { return repoRosterKeys[k] })
			}
			if len(extra) > 0 {
				out = append(out, CIFinding{Where: where, Path: p, Fix: ActorCopyFix, Detail: "an actor copy holds more than {id, display name, kind}: " + strings.Join(extra, ", ")})
			}
			continue
		}
		if pid := doc.Str("project_id"); pid != "" && pid != repoProjectID {
			out = append(out, CIFinding{Where: where, Detail: "belongs to another project (its project id is not this repo's)"})
		}
		if !originIsRepo(doc[envOrigin]) {
			out = append(out, CIFinding{Where: where, Detail: "was written in another store (its provenance is not this repo's)"})
		}
		for _, k := range projectRefKeys {
			if s := doc.Str(k); s != "" && s != repoProjectID {
				out = append(out, CIFinding{Where: where, Detail: k + " points outside this repo"})
			}
		}
	}
	return out
}

// NeedsIndex reports whether the outcome of Check over items can depend on
// the Index: true for any file (a staged file is always checked against
// the store, F16), and for text that has an id-shaped token or at least
// MinRunWords words. A caller that cannot build the index fails closed
// only when this is true (FB-META-2: the metadata rules of metarules.go
// run whenever the index exists, but a short message does not make an
// unreachable store refuse the commit) — an empty commit with a one-word message cannot
// leak anything, whatever the store holds.
func NeedsIndex(items []Item) bool {
	for _, it := range items {
		if it.Path != "" {
			return true
		}
		s := string(it.Content)
		if idRe.MatchString(s) || len(Words(s)) >= MinRunWords {
			return true
		}
	}
	return false
}

// decodeObject decodes a row document; false when it is not a JSON object.
func decodeObject(b []byte) (canonjson.Object, bool) {
	doc, err := canonjson.Decode(b, canonjson.DefaultMaxDepth)
	return doc, err == nil
}

// decodeDoc is decodeObject with an empty document for a broken file.
func decodeDoc(b []byte) canonjson.Object {
	doc, ok := decodeObject(b)
	if !ok {
		return canonjson.Object{}
	}
	return doc
}
