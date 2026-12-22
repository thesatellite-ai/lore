package wire

// leakdocs.go — the F16 leak check of content about to reach something the
// client can read, from the core's own stores (LORE_TEAM_SPEC F16, §6.3;
// ported from saas/cmd/cli check_cmd.go leakCheckDocs + leak_core_index.go
// for the binary built from this module, P3-MODEB-5).
//
// Flow:
//
//	org situation ── own repo (link known) ─▶ nothing to check
//	              └─ client repo, or link unknown ─▶ index:
//	                   every attached store of class personal (always) or
//	                   internal (client repo only), not shareable, every
//	                   core table; the org stores the link names must be
//	                   attached, else "cannot check"
//	logic/leakcheck.Check(id, text, ref, metadata rules) ─▶ E_LEAK_BLOCKED
//
// Fails closed: a store or table that cannot be read, or a link that cannot
// be resolved, refuses with E_LEAK_BLOCKED "cannot check", never passes.
//
// The secret rule is not run here: every row reaching a live write or a
// landing went through the engine's own secret scan with the row's allow
// entries (SECRETS 4) when it was written; re-scanning the bare document
// without them would refuse a row the person allowed.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/live"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/logic/direction"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/logic/meta"
	"github.com/thesatellite-ai/lore/logic/orgresolve"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// leakCannotCheck is the refusal when the internal rows cannot be read.
const leakCannotCheck = "cannot check: store unreachable and nothing cached"

// leakCannotCheckHint is the way out of every "cannot check" refusal: the
// check reads stores this machine could not read, and nothing was written.
//
// It names no org and no client (devco:D-1049): the same refusal comes in a
// personal repo of no org, whose internal notes are the person's own stores.
const leakCannotCheckHint = "the leak check reads the stores that hold this repo's internal notes before anything is written, and one could not be read here; nothing was written. Run `lore sync` once the store is reachable (`lore doctor` names it), then run the command again"

// leakCannotCheckErr is the E_LEAK_BLOCKED "cannot check" refusal: what
// could not be read ("" for nothing more specific), the cause's own line
// when there is one, and leakCannotCheckHint (B-15: it used to print the
// bare line with no store, no cause and no way out).
func leakCannotCheckErr(what string, cause error) error {
	msg := leakCannotCheck
	if what != "" {
		msg += " (" + what + ")"
	}
	if cause == nil {
		return errs.New(errs.LeakBlocked, msg).WithHint(leakCannotCheckHint)
	}
	return errs.Wrap(errs.LeakBlocked, msg+": "+oneLine(cause.Error()), cause).WithHint(leakCannotCheckHint)
}

// leakTextFields are the prose fields of core rows the text rule compares
// against. Only prose: a field holding ids would make an internal row that
// legitimately points at a client row match the client row's own id.
var leakTextFields = []string{"title", "name", "body", "description", "reason", "notes", "message"}

// leakGitCopyFields are prose fields lore fills by copying git itself, per
// table: a commit link's message is the linked commit's own message (`lore
// link add` reads it from git log). Why they are not indexed text: the text
// came from a code repo, not from an internal note, so it must never block
// the commit it was copied from. After a rebase or an amend that commit is
// new to the push and its message equals the link row word for word; the
// guard refused it as a leak of the link row (issue #127). A row's meta
// values stay indexed: a person writes those.
var leakGitCopyFields = map[row.Table]map[string]bool{
	schema.TableCommitLinks: {leakCommitLinkMessage: true},
}

// leakApprovalTables are tables whose rows approve text instead of noting
// it, so their prose is never indexed as a note (public issue #268,
// devco:D-1080). An allow's reason says which text is public, and naturally
// repeats it ("the setting names X and Y are public"); indexed as a note,
// the allow matched the very passage it allowed, the next commit was
// refused again naming the allow, and every allow asked for another one.
// The row's id and meta values stay indexed (the id rule still blocks a
// client repo that names the allow, and a person writes meta values).
var leakApprovalTables = map[row.Table]bool{
	schema.TableSecretAllows: true,
}

// leakCommitLinkMessage is the commit_links field holding the copied commit
// message (schema linkDefs).
const leakCommitLinkMessage = "message"

// leakIsGitCopy reports whether field f of table t is a copy of git text
// (leakGitCopyFields), which the text rule never reads.
func leakIsGitCopy(t row.Table, f string) bool {
	return leakGitCopyFields[t][f]
}

// leakStoreLabelPrefix starts the label a finding names for a row's store.
const leakStoreLabelPrefix = "store "

// Key row fields the leak index reads (schema meta_keys).
const (
	leakKeyName      = "name"
	leakKeyScope     = "scope"
	leakKeyType      = "type"
	leakKeyInternal  = "internal"
	leakKeySensitive = "sensitive"
)

// LeakCheckDocs runs F16 over docs (repo-relative path → bytes) about to be
// written where the client of this repo can read them; where names the
// action in the refusal ("landing", "live write"). res is the binary's org
// resolution (StandaloneOptionsOrg).
func (a *App) LeakCheckDocs(ctx context.Context, res *OrgResolution, where string, docs map[string][]byte) error {
	return a.LeakCheckDocsExplain(ctx, res, where, docs, false)
}

// LeakCheckDocsExplain is LeakCheckDocs whose refusal, with explain, names
// each finding's rule, its full detail and the internal row's source
// (`lore check leaks|pr-body --explain`, v0.1.17 leakBlockedError).
func (a *App) LeakCheckDocsExplain(ctx context.Context, res *OrgResolution, where string, docs map[string][]byte, explain bool) error {
	ctx = withGitReads(ctx) // one answer per git question in the check (H-401)
	_, err := a.leakCheckDocsAllowed(ctx, res, where, docs, explain)
	return err
}

// leakCheckDocsAllowed is LeakCheckDocsExplain that also returns the text
// findings a text allow covered (#129), and those whose passage the remote
// already has (#267, WithKnownText), which `lore check leaks` names.
func (a *App) leakCheckDocsAllowed(ctx context.Context, res *OrgResolution, where string, docs map[string][]byte, explain bool) ([]leakcheck.Finding, error) {
	whole := docs                    // before narrowing: a generated file is told by its head
	docs = AddedLinesOnly(ctx, docs) // devco:D-728: a push reads only the lines its commits add
	if len(docs) == 0 || res == nil {
		return nil, nil
	}
	set, err := a.leakCheckSetupOf(ctx, res, where) // leak_localonly.go (devco:D-1180)
	if err != nil {
		return nil, err
	}
	if set == nil {
		// an own repo with a known link is not checked; above the repo's
		// lore projects, each of them checks (devco:D-1180: the pre-push
		// hook runs at the top of the repo)
		return a.leakCheckBelow(ctx, res, where, whole, explain)
	}
	s, rows := set.situation, set.rows
	items := make([]leakcheck.Item, 0, len(docs))
	for p, b := range docs {
		label := where + " " + p
		if p == where {
			label = where // a PR body is one text, named once
		}
		items = append(items, leakcheck.Item{Where: label, Path: p, Content: b, LiveRow: liveRowDoc(where, p)})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Path < items[j].Path })
	all := a.leakCheckByProject(ctx, items, set.idx, set.opts) // per monorepo project folder (leakdocs_projects.go)
	fs, moved := withoutSelfMatches(where, leakcheck.Blocking(all), rows, func(p string) bool { return leakcheck.RowDeleted(docs[p]) })
	if where == LeakWhereCommit || where == LeakWherePush {
		// devco:D-1180: a move is over when its files are committed or
		// pushed. The refusal is the commit's or push's own: its advice, and
		// kept for --from-refusal. It used to be read as the move ("Nothing
		// written"), and `lore leaks allow --from-refusal` found nothing.
		moved = false
		fs = a.withoutCarried(ctx, where, whole, fs) // leak_ownrows.go
	}
	var known []leakcheck.Finding
	if !moved {
		// #267: a passage the remote already has, in any file, is not new
		fs, known = splitKnownPassages(ctx, fs, set.opts.TextAllows)
	}
	if len(fs) == 0 {
		return append(textAllowed(all), known...), nil
	}
	fs = metaEmailsUnallowed(fs)
	repo := leakRepoOf(s) // devco:D-1049: the refusal names the repo by its kind
	if repo == leakRepoPersonal {
		repo.Why = leakPersonalWhy(where) // devco:D-1180
	}
	if moved {
		return nil, leakBlockedIn(repo, leakWhereMove, fs, explain)
	}
	a.noteLeakRefusal(ctx, where, fs) // #226: lore leaks allow --from-refusal approves them all
	return nil, withUnlistedHint(leakBlockedIn(repo, where, fs, explain), UnlistedOwnStep(UnlistedClientRepo(s.Result.Org, s.Result.Links, s.ClassRemotes())))
}

// leakDocsSetup is what F16 checks text against in this repo: its
// situation, the internal rows (with the repo's own key rows in a client
// repo), their index and the check options (the text allows of #129).
// The commit check and `lore check leaks --history` (H-262) share it, so
// a passage the commit hook refuses is refused in an old version too.
type leakDocsSetup struct {
	situation *orgcfg.Situation
	rows      []leakcheck.IndexRow
	idx       *leakcheck.Index
	opts      leakcheck.Options
}

// leakDocsSetupOf builds the leakDocsSetup of the repo res resolves; nil
// (no error) for a repo F16 does not check (an own repo with a known
// link, or no project). An unreadable store refuses (fail closed).
func (a *App) leakDocsSetupOf(ctx context.Context, res *OrgResolution) (*leakDocsSetup, error) {
	if res == nil {
		return nil, nil
	}
	s, err := res.Situation(ctx)
	if err != nil {
		return nil, leakCannotCheckErr("", err)
	}
	if s.ResolveErr != nil {
		return nil, leakCannotCheckErr("the org of this repo", s.ResolveErr)
	}
	client := s.Result.Role == orgresolve.RoleClient
	if (s.Result.Role == orgresolve.RoleOwn && !s.Result.LinkUnknown) || s.ProjectID == "" {
		return nil, nil // an own repo with a known link (or no project) is not checked
	}
	expected, err := res.OrgStores(ctx)
	if err != nil {
		return nil, leakCannotCheckErr("", err)
	}
	names := make([]store.Source, 0, len(expected))
	for _, e := range expected {
		names = append(names, e.Name)
	}
	// #133/#135: in a client repo the index reads every folder of the
	// org's internal stores and none of the stores shared with the
	// client's team (leakscope.go)
	scope := a.leakScopeOf(s, client, a.leakAttached(ctx, expected))
	var stored leakStored
	ctx = engine.EnsureReadSnapshot(ctx) // devco:D-1105: each store read once for the index and the allows
	err = a.withExtra(scope.Extra, func() error {
		// leak_rowcache.go (devco:D-1105, D-1106): kept per store version,
		// told and brought up to date without opening a store; the #129
		// allows are read before the repo's own key rows join the rows
		var rerr error
		stored, rerr = a.leakStoredCached(ctx, client, names, scope.Shared, scope.NoMeta, client)
		return rerr
	})
	if err != nil {
		return nil, err
	}
	rows, allows := stored.rows, stored.allows
	if client {
		rows = withRepoKeyRecs(rows, stored.repoKeys)
	}
	return &leakDocsSetup{situation: s, rows: rows, idx: leakcheck.NewIndex(rows, nil),
		opts: leakcheck.Options{RepoProjectID: s.ProjectID, ClientRepo: client, TextAllows: allows, LoreText: res.loreText()}}, nil
}

// leakDocsExtra is the org folders leakDocsSetupOf attaches for the leak
// index of the repo res resolves (its leakScope.Extra), nil when it
// attaches none or checks nothing. The commit and push checks attach them
// before the secret rules open the stores (withLeakExtras), so both read
// one open; a resolution that fails here fails again, with its refusal,
// in leakDocsSetupOf.
func (a *App) leakDocsExtra(ctx context.Context, res *OrgResolution) []attach.Store {
	if res == nil {
		return nil
	}
	s, err := res.Situation(ctx)
	if err != nil || s.ResolveErr != nil || s.Result.Role != orgresolve.RoleClient || s.ProjectID == "" {
		return nil // only a client repo's index reads extra folders (leakScopeOf)
	}
	expected, err := res.OrgStores(ctx)
	if err != nil {
		return nil
	}
	return a.leakScopeOf(s, true, a.leakAttached(ctx, expected)).Extra
}

// textAllowed are the findings of fs a text allow covered (#129).
func textAllowed(fs []leakcheck.Finding) []leakcheck.Finding {
	var out []leakcheck.Finding
	for _, f := range fs {
		if f.Allowed.ID != "" {
			out = append(out, f)
		}
	}
	return out
}

// withUnlistedHint adds why (UnlistedOwnStep) to a client repo's leak
// refusal. devco D-706: a commit refused in a repo that is a client repo
// only by the fail-closed default never said that it was, nor how an own
// repo of the org stops being one.
func withUnlistedHint(err error, why string) error {
	var e *errs.Error
	if why == "" || !errors.As(err, &e) {
		return err
	}
	out := *e
	if out.Hint == "" {
		out.Hint = why
	} else {
		out.Hint += "; " + why
	}
	return &out
}

// leakWhereMove names a write that carries an internal row to the client
// under its own id (`lore move <id> --to repo`).
const leakWhereMove = "move"

// withoutSelfMatches drops findings where a row file matches the internal
// row of its own id: that row is being moved on purpose (`lore move` keeps
// the id, shows the text and asks), which is not a leak of another note.
// moved reports whether any checked file is such a move; its remaining
// findings (it also quotes another note) get the move's advice.
//
// where is the action (leakRowFileOf: which paths are row files); a move keeps
// the row's table, so the internal row must be of the file's table too.
//
// gone reports whether the row file at a path is a deleted row's: a row
// moved OUT of the repo leaves one, with the id the internal row now has.
// Its self match is dropped too, but it is no move into the repo
// (devco:D-1180: every commit that carried one was refused as "this move
// would share", with a move's advice).
func withoutSelfMatches(where string, fs []leakcheck.Finding, rows []leakcheck.IndexRow, gone func(path string) bool) ([]leakcheck.Finding, bool) {
	internal := make(map[string]string, len(rows))
	for _, r := range rows {
		// a roster actor or team is never moved (a client row names it by
		// id and the repo holds its projection), so its row file is not a
		// move: an actor copy carrying more than the projection still
		// blocks (leakRosterRows put the roster in rows, and the actor
		// rule's finding on the copy was dropped as a self-match)
		if !r.RepoKey && !rosterTable(r.Table) {
			internal[r.ID] = r.Table
		}
	}
	out := fs[:0:0]
	moved := false
	for _, f := range fs {
		id, table, isRow := leakRowFileOf(where, f.Path)
		if t, ok := internal[id]; isRow && ok && t == table {
			moved = moved || !gone(f.Path)
			if f.RowID == id {
				continue
			}
		}
		out = append(out, f)
	}
	return out, moved
}

// rosterTable reports whether table holds the roster (actors, teams),
// whose rows a client repo references by id and never receives by move.
func rosterTable(table string) bool {
	return table == string(schema.TableActors) || table == string(schema.TableTeams)
}

// leakRepo is how a leak refusal names the repo the content would reach and
// where its fix keeps a row internal, by the repo's kind as the org
// resolution knows it.
//
// Why (devco:D-1049, hunt H-312): every refusal said "with the client repo"
// and "lore move --to <org>", also in a personal repo of no org, where there
// is no client and no org to move a row to; the person took the check for a
// misconfigured org.
type leakRepo struct {
	// Name ends the refusal's first line ("would share internal content
	// with <Name>:").
	Name string
	// MoveTo is the --to of `lore move` that keeps a repo row internal (a
	// placeholder the person fills in).
	MoveTo string
	// MoveNoun names that place in prose ("move the row to <MoveNoun>").
	MoveNoun string
	// Why says why the content counts as internal here, on a line of its
	// own under the findings; "" prints none.
	Why string
}

// leakRepoClient is a client repo of an org: the client reads every commit,
// and the internal notes live in the org's stores. `lore check leaks
// --as-client` reads an own repo as this kind on purpose.
var leakRepoClient = leakRepo{Name: "the client repo", MoveTo: "<org>", MoveNoun: "the org"}

// leakRepoPersonal is a repo of no org (orgresolve.RoleNone): the internal
// notes are the person's own stores (personal class), and nothing in the
// repo belongs to a client.
var leakRepoPersonal = leakRepo{Name: "this repo (a personal repo, no org)", MoveTo: "<store>", MoveNoun: "a store of yours"}

// leakRepoOf is the leakRepo of the repo s resolves: a client repo, an own
// repo of an org (checked only while its link is unknown) or a personal
// repo of no org. A nil situation is a client repo (fail closed).
func leakRepoOf(s *orgcfg.Situation) leakRepo {
	if s == nil {
		return leakRepoClient
	}
	switch r := s.Result; {
	case r.Role == orgresolve.RoleClient:
		return leakRepoClient
	case r.Role == orgresolve.RoleOwn && r.Org != nil:
		return leakRepo{Name: "this repo (an own repo of " + r.Org.Name + ")", MoveTo: "<org>", MoveNoun: "the org"}
	case r.Org == nil:
		return leakRepoPersonal
	}
	return leakRepoClient
}

// leakBlocked is leakBlockedIn for a client repo (the refusal tests and
// `lore check leaks --as-client`, which reads the repo as the client would).
func leakBlocked(where string, fs []leakcheck.Finding, explain bool) error {
	return leakBlockedIn(leakRepoClient, where, fs, explain)
}

// leakBlockedIn is the F16 refusal in repo: one line per finding, the fix
// as hint (one per finding, by action). A text finding names the internal
// note it matched by id, never its text.
func leakBlockedIn(repo leakRepo, where string, fs []leakcheck.Finding, explain bool) error {
	var b strings.Builder
	fmt.Fprintf(&b, "blocked, this %s would share internal content with %s:", where, repo.Name)
	var hints []string
	seen := map[string]bool{}
	for _, f := range fs {
		detail := f.Describe(explain)
		at := f.Where
		if f.Line > 0 && f.Path != "" && f.Path != where {
			at += ":" + strconv.Itoa(f.Line) // devco:D-720: name the line that matched
		}
		fmt.Fprintf(&b, "\n  %-40s %s", at, detail)
		if explain {
			b.WriteString(leakExplainLine(f)) // leak_findings.go (devco:D-1180)
		}
		if f.Rule == leakcheck.RuleActor {
			continue // its detail says what to remove; `lore actor delete` is refused (v0.1.17 leakFix gives none)
		}
		h := leakFixIn(repo, where, f.Path)
		if f.Detail == leakcheck.DetailOtherProject {
			h = otherProjectFix // two project rows: re-point, never move or delete the row (b-flow3)
		}
		if metaEmailHit(f) {
			h = metaEmailFix // lore 0.1.18's migrated_by: migrate run rewrites it (devco:D-705)
		}
		if f.Rule == leakcheck.RuleText && where != leakWhereMove {
			h += "; " + textAllowFix(f, where) // #129: approved public text the note quotes
		}
		if (f.Rule == leakcheck.RuleExactToken || f.Rule == leakcheck.RuleKeyPair) && where != leakWhereMove {
			h += "; " + metaAllowFix(f, where) // #138: a metadata value that is public
		}
		if rowNameAllowable(f) && where != leakWhereMove {
			h += "; " + rowNameAllowFix(f, where) // #261: a row id named on purpose
		}
		if rosterEmailAllowable(f) && where != leakWhereMove {
			h += "; " + rosterEmailAllowFix(f, where) // devco:D-1121: an address meant to be there
		}
		if !seen[h] {
			seen[h] = true
			hints = append(hints, h)
		}
	}
	if where != leakWhereMove && slices.ContainsFunc(fs, leakcheck.Allowable) {
		hints = append(hints, leakFromRefusalFix) // #226: every passage above in one command
	}
	if repo.Why != "" {
		b.WriteString("\n" + repo.Why)
	}
	if leakWritesNothing[where] {
		b.WriteString("\nNothing written.")
	}
	out := errs.New(errs.LeakBlocked, b.String()).WithHint(strings.Join(hints, "; "))
	out.Details = leakDetails(fs, where, explain) // leak_findings.go (devco:D-1180)
	return out
}

// leakFromRefusalFix is the way to approve every passage a refusal listed
// at once (#226), after the per-finding lines.
const leakFromRefusalFix = `if every passage listed is public text: lore leaks allow --from-refusal --reason "<why it is public>"`

// Leak check actions the hooks and hosts name (the refusal says "this <where>").
const (
	LeakWherePush   = "push"
	LeakWhereCommit = checkWhereCommit
	// LeakWherePRBody is a pull request body or comment (`lore check
	// pr-body`, opscheck.WherePRBody).
	LeakWherePRBody = "PR body"
)

// leakWritesNothing are the actions refused before anything is written.
var leakWritesNothing = map[string]bool{leakWhereLiveWrite: true, leakWhereRepoWrite: true, leakWhereMove: true}

// leakWhereRepoWrite is a row write into the repo's own .lore/data (`--to
// repo`), checked before the file is written (wire/host live_hook.go).
const leakWhereRepoWrite = "repo write"

// leakFix is leakFixIn for a client repo.
func leakFix(where, path string) string {
	return leakFixIn(leakRepoClient, where, path)
}

// leakFixIn is the advice for one finding at path in repo (v0.1.17
// check_cmd.go leakFix): a repo row is moved to repo.MoveTo or deleted; a
// pushed commit is rewritten; any other file has the text removed.
func leakFixIn(repo leakRepo, where, path string) string {
	id, table, isRow := repoRowOf(path)
	switch where {
	case LeakWherePush:
		if isRow {
			return fmt.Sprintf("%s (a %s in this repo) is in a commit you are pushing: rewrite that commit without it (git commit --amend, or git rebase), then keep it internal: lore move --id %s --to %s", id, singularKind(table), id, repo.MoveTo)
		}
		return "Remove the internal text from " + path + " and rewrite the commit(s) that carry it (git commit --amend, or git rebase) before pushing"
	case LeakWherePRBody:
		return "Remove the internal text before posting"
	case LeakWhereCommit:
		if isRow {
			k := singularKind(table)
			return fmt.Sprintf("%s is a %s in this repo. Keep it internal: lore move --id %s --to %s   or remove it: lore %s delete --id %s --confirm", id, k, id, repo.MoveTo, k, id)
		}
		return "Remove the internal text from " + path
	}
	if where == leakWhereRepoWrite {
		// devco:D-1049: nothing was written, so there is no row to move or
		// delete and nothing on the live ref; the way out is the write's --to
		return "Nothing written: keep it internal by writing it to " + repo.MoveNoun + " instead (--to " + repo.MoveTo + "), or take the internal text out of it"
	}
	if where == leakWhereMove && isRow {
		return fmt.Sprintf("Not moved: %s carries text of an internal note named above, which stays internal. Remove that part from %s, then move it again; nothing written", id, id)
	}
	return "move the row to " + repo.MoveNoun + " (`lore move --id <id> --to " + repo.MoveTo + "`) or delete it; the rows stay on the live ref until then"
}

// metaEmailFix is the fix of a roster email in lore's own _meta.json: lore
// 0.1.18's migrate recorded migrated_by as "Name <email>", and this
// release's migrate run keeps the name only (wire/migratedby.go
// migrateMigratedByEmail). "Remove the internal text" sent the person to
// hand-edit a file lore writes (devco:D-705 follow-up).
const metaEmailFix = rowfs.RepoMetaPath + " names a person's email in migrated_by (lore 0.1.18 wrote it there): run `lore migrate run`, which keeps the name only, then commit again"

// metaEmailHit reports whether f is a roster email found in a project's
// .lore/data/_meta.json (any folder of a monorepo).
func metaEmailHit(f leakcheck.Finding) bool {
	return strings.HasPrefix(f.Detail, leakcheck.DetailRosterEmail) &&
		(f.Path == rowfs.RepoMetaPath || strings.HasSuffix(f.Path, "/"+rowfs.RepoMetaPath))
}

// metaEmailsUnallowed is fs with the allow hash of every roster address in
// lore's own _meta.json dropped (a copy; fs is not changed): its fix is
// `lore migrate run` (metaEmailFix), so neither the refusal nor `lore
// leaks allow --from-refusal` offers an allow for it (devco:D-1121 gave
// the email rule an allow for addresses in a person's own files).
func metaEmailsUnallowed(fs []leakcheck.Finding) []leakcheck.Finding {
	out := slices.Clone(fs)
	for i := range out {
		if metaEmailHit(out[i]) {
			out[i].Hash = 0
		}
	}
	return out
}

// otherProjectFix is the fix of a "row of another project" finding: the
// repo holds a second project row (two `lore init`s merged), and the rows
// are re-pointed by fix-projects, not moved to the org or deleted.
const otherProjectFix = "this repository holds rows of a second project (two `lore init`s merged?): run `" + fixProjectsCommand + "` to keep one project and re-point its rows, then commit again"

// repoRowPathRe matches a row file of this repo's .lore/data (any project
// folder of a monorepo): .lore/data/<table>/<id>.json.
var repoRowPathRe = regexp.MustCompile(`(?:^|/)\.lore/data/([a-z_]+)/([a-z]{3}_[0-9a-f]{32})\.json$`)

// liveRowPathRe matches a row on the live ref: <folder>/<table>/<id>.json
// (adapters/live RowPath; a monorepo folder may hold slashes).
var liveRowPathRe = regexp.MustCompile(`^(.+)/([a-z_]+)/([a-z]{3}_[0-9a-f]{32})\.json$`)

// leakWhereLiveWrite is the action whose docs are live-ref paths (wire/host
// leakWhereLive): only there is <folder>/<table>/<id>.json a row file.
const leakWhereLiveWrite = "live write"

// The other actions whose docs are live-ref rows (wire/host
// leakWhereLanding, leakWhereRide): the rows a landing or a ride-along
// commit moves onto the branch.
const (
	leakWhereLanding = "landing"
	leakWhereRide    = "ride-along commit"
)

// liveRowDoc reports whether the doc at p of the action where is a
// live-ref row file (<folder>/<table>/<id>.json): the docs of a live
// write, a landing and a ride-along commit are keyed by live path
// (wire/host liveHost.leakCheck), not by .lore/data path, and their rows
// name roster actors as any client row does (leakcheck.Item.LiveRow).
func liveRowDoc(where, p string) bool {
	if where != leakWhereLiveWrite && where != leakWhereLanding && where != leakWhereRide {
		return false
	}
	m := liveRowPathRe.FindStringSubmatch(p)
	return m != nil && !strings.Contains(m[1], rowfs.LoreDir) && live.ValidateFolder(m[1]) == nil
}

// leakRowFileOf is the row id and table of a doc path that is a real row file
// of the write named where: a .lore/data row file for every action, and for
// a live write also a live-ref row file whose folder is one a project may
// use (live.ValidateFolder). Any other file (docs/tasks/tsk_….json in a
// commit) is not a row, so it never reads as a move nor gets row advice.
func leakRowFileOf(where, p string) (id, table string, ok bool) {
	if id, table, ok = repoRowOf(p); ok || where != leakWhereLiveWrite {
		return id, table, ok
	}
	m := liveRowPathRe.FindStringSubmatch(p)
	if m == nil || strings.Contains(m[1], rowfs.LoreDir) || live.ValidateFolder(m[1]) != nil {
		return "", "", false
	}
	return m[3], m[2], true
}

// repoRowOf is the row id and table of a repo row file path.
func repoRowOf(path string) (id, table string, ok bool) {
	m := repoRowPathRe.FindStringSubmatch(path)
	if m == nil {
		return "", "", false
	}
	return m[2], m[1], true
}

// singularKind is the command noun of a table ("memories" → "memory").
func singularKind(table string) string {
	if k, ok := strings.CutSuffix(table, "ies"); ok {
		return k + "y"
	}
	return strings.TrimSuffix(table, "s")
}

// leakReader is what the leak index reads of the App: the attached stores,
// their classes and their rows. *App is the one implementation; tests pass
// a reader whose calls fail, to prove every read failure refuses.
type leakReader interface {
	StoreIdentities(ctx context.Context) ([]StoreIdentity, error)
	StoreClass(ctx context.Context, name store.Source) (direction.Class, error)
	List(ctx context.Context, source store.Source, table row.Table) ([]row.Row, error)
}

var _ leakReader = (*App)(nil)

// leakRows is the index rows of every attached store internal to this repo
// (see the file comment); expected stores must be attached. shared names
// the attached stores shared with a client repo's team (leakScope.Shared):
// never indexed, whatever their class (#133); noMeta names the attached
// org stores the repo is not linked to (leakScope.NoMeta): indexed without
// their metadata values (#138).
func (a *App) leakRows(ctx context.Context, client bool, expected []store.Source, shared, noMeta map[store.Source]bool) ([]leakcheck.IndexRow, error) {
	s, err := a.leakStoredCached(ctx, client, expected, shared, noMeta, false) // leak_rowcache.go (devco:D-1105, D-1106): kept per store version
	return s.rows, err
}

// leakRowsFrom is leakRows over any leakReader; a read that fails refuses
// (E_LEAK_BLOCKED "cannot check"), never counts as empty.
func leakRowsFrom(ctx context.Context, a leakReader, client bool, expected []store.Source, shared, noMeta map[store.Source]bool) ([]leakcheck.IndexRow, error) {
	// devco:D-1105 (hunt H-369): one read of each store for every table
	// (the snapshot), and every copy as the store holds it: hiding a move's
	// leftovers re-read each table of every other store per list (stores x
	// tables x stores reads), and a leftover copy is still internal text
	ctx = engine.WithMovedCopies(engine.EnsureReadSnapshot(ctx))
	rows, _, err := leakRowsRead(ctx, a, client, expected, shared, noMeta)
	return rows, err
}

// leakStoreRead is one store leakRowsRead indexed, as it read it: the
// cache keeps it to index a changed row file of that store alone
// (leak_rowcache.go).
type leakStoreRead struct {
	name     store.Source
	label    string
	withMeta bool
	keys     map[string]leakKey
}

// leakRowsRead is leakRowsFrom on a context that already reads one
// snapshot with the moved copies, also naming every store it indexed.
func leakRowsRead(ctx context.Context, a leakReader, client bool, expected []store.Source, shared, noMeta map[store.Source]bool) ([]leakcheck.IndexRow, []leakStoreRead, error) {
	idents, err := a.StoreIdentities(ctx)
	if err != nil {
		return nil, nil, leakCannotCheckErr("", err)
	}
	attached := make(map[store.Source]bool, len(idents))
	for _, si := range idents {
		attached[si.Name] = true
	}
	for _, name := range expected {
		if !attached[name] {
			return nil, nil, leakCannotCheckErr("store "+string(name)+": never read on this machine", nil)
		}
	}
	var indexed []StoreIdentity
	for _, si := range idents {
		if si.Shareable || shared[si.Name] {
			continue
		}
		class, err := a.StoreClass(ctx, si.Name)
		if err != nil {
			return nil, nil, leakCannotCheckErr("", err)
		}
		if leakIndexesClass(class, client) {
			indexed = append(indexed, si)
		}
	}
	if p, ok := a.(leakPreloader); ok {
		// devco:D-1110 (hunt H-374): a full build reads each store clone
		// once instead of one store read per folder and table
		names := make([]store.Source, 0, len(indexed))
		for _, si := range indexed {
			names = append(names, si.Name)
		}
		if err := p.preload(ctx, names); err != nil {
			return nil, nil, err
		}
	}
	var out []leakcheck.IndexRow
	var read []leakStoreRead
	for _, si := range indexed {
		label := leakStoreLabelPrefix + string(si.Name)
		keyRows, err := a.List(ctx, si.Name, schema.TableMetaKeys)
		if err != nil {
			return nil, nil, leakCannotCheckErr("store "+string(si.Name), err)
		}
		keys := leakKeysOf(keyRows)
		withMeta := !noMeta[si.Name] // #138: no metadata values of a store the repo is not linked to
		read = append(read, leakStoreRead{name: si.Name, label: label, withMeta: withMeta, keys: keys})
		for _, t := range CoreTables() {
			rows, err := a.List(ctx, si.Name, t)
			if err != nil {
				return nil, nil, leakCannotCheckErr("store "+string(si.Name), err)
			}
			out = append(out, leakIndexRows(rows, t, si.Name, label, keys, withMeta)...)
		}
		if !client {
			// the roster's ids and emails are internal details for a linked
			// client repo only (F-4); elsewhere the personal store's roster
			// is the person themself, and a task naming its author is no leak
			continue
		}
		roster, err := leakRosterRows(ctx, a, si.Name, label)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, roster...)
	}
	return out, read, nil
}

// leakRosterRows is the store's roster as actor index rows: each actor's
// id and its addresses (stable key "human:<email>", email contacts), so a
// roster actor id or email named in a client repo's commit message or
// source blocks (F-4); row files keep the actor projection rule.
func leakRosterRows(ctx context.Context, a leakReader, src store.Source, label string) ([]leakcheck.IndexRow, error) {
	actors, err := a.List(ctx, src, schema.TableActors)
	if err != nil {
		return nil, leakCannotCheckErr("store "+string(src), err)
	}
	if len(actors) == 0 {
		return nil, nil
	}
	contacts, err := a.List(ctx, src, schema.TableActorContacts)
	if err != nil {
		return nil, leakCannotCheckErr("store "+string(src), err)
	}
	return leakRosterIndex(actors, contacts, src, label), nil
}

// leakRosterIndex is leakRosterRows over rows already read: a full build's
// and a kept index's roster read again from its folder (leakRowsUpdate,
// devco:D-1126) make the same rows.
func leakRosterIndex(actors, contacts []row.Row, src store.Source, label string) []leakcheck.IndexRow {
	emails := map[string][]string{}
	for _, c := range contacts {
		if c.Deleted || fieldText(c, schema.FieldContactType) != schema.ContactKindEmail {
			continue
		}
		id := fieldText(c, schema.FieldContactActor)
		emails[id] = append(emails[id], fieldText(c, schema.FieldContactValue))
	}
	out := make([]leakcheck.IndexRow, 0, len(actors))
	for _, r := range actors {
		if r.Deleted {
			continue
		}
		id := r.ID.String()
		es := emails[id]
		if k, ok := strings.CutPrefix(fieldText(r, leakActorStableKey), leakHumanKeyPrefix); ok && strings.Contains(k, "@") {
			es = append(es, k)
		}
		out = append(out, leakcheck.IndexRow{ID: id, Table: string(schema.TableActors), Label: label, Source: string(src), Emails: es})
	}
	return out
}

// Roster fields leakRosterRows reads.
const (
	leakActorStableKey = "stable_key"
	leakHumanKeyPrefix = "human:"
)

// leakIndexesClass: personal stores always, internal ones seen from a
// client repo only, never repo or client-class stores.
func leakIndexesClass(class direction.Class, client bool) bool {
	switch class {
	case direction.Personal:
		return true
	case direction.Internal:
		return client
	case direction.Client:
		return false
	}
	return false // the repo store, or a class this binary does not know
}

// withRepoKeys adds the repo's live key rows as RepoKey index rows (the
// foreign-key rule) and drops their names from the internal key names (a
// key name the client repo defines itself is not a leak there).
func withRepoKeys(out []leakcheck.IndexRow, repoKeys []row.Row) []leakcheck.IndexRow {
	return withRepoKeyRecs(out, leakRepoKeysOf(repoKeys))
}

// withRepoKeyRecs is withRepoKeys over the live key rows as the leak cache
// keeps them (leakRepoKey).
func withRepoKeyRecs(out []leakcheck.IndexRow, repoKeys []leakRepoKey) []leakcheck.IndexRow {
	own := map[string]bool{}
	for _, k := range repoKeys {
		own[k.Name] = true
		out = append(out, leakcheck.IndexRow{ID: k.ID, Table: string(schema.TableMetaKeys), Source: string(store.SourceRepo),
			RepoKey: true, RepoKeyScope: k.Scope})
	}
	for i := range out {
		if len(out[i].KeyNames) > 0 {
			out[i].KeyNames = slices.DeleteFunc(slices.Clone(out[i].KeyNames), func(n string) bool { return own[n] })
		}
	}
	return out
}

// leakKey is what the metadata leak rules need of one key row.
type leakKey struct {
	typ                 string
	internal, sensitive bool
}

// leakKeysOf maps a store's live key rows by id.
func leakKeysOf(rows []row.Row) map[string]leakKey {
	out := make(map[string]leakKey, len(rows))
	for _, k := range rows {
		if !k.Deleted {
			out[k.ID.String()] = leakKey{typ: fieldText(k, leakKeyType), internal: fieldBool(k, leakKeyInternal), sensitive: fieldBool(k, leakKeySensitive)}
		}
	}
	return out
}

// fieldBool is a bool field of r (false when absent).
func fieldBool(r row.Row, f string) bool {
	b, ok := r.Fields[f].(value.Bool)
	return ok && b.Bool()
}

// leakIndexRows turns live rows of one table into index rows: prose
// fields and metadata as text, internal or sensitive metadata values as
// tokens (an unknown key counts as internal), an internal key row's name.
// Tombstones carry no text and are skipped. Without withMeta (an org
// store the repo is not linked to, #138) the rows' metadata values are
// left out: neither text nor tokens nor internal key names, so only ids
// and prose are indexed.
func leakIndexRows(rows []row.Row, t row.Table, src store.Source, label string, keys map[string]leakKey, withMeta bool) []leakcheck.IndexRow {
	out := make([]leakcheck.IndexRow, 0, len(rows))
	for _, r := range rows {
		if r.Deleted {
			continue
		}
		var texts []string
		for _, f := range leakTextFields {
			if leakIsGitCopy(t, f) || leakApprovalTables[t] {
				continue
			}
			if s := fieldText(r, f); s != "" {
				texts = append(texts, s)
			}
		}
		var tokens []leakcheck.Token
		for kid, j := range r.Meta {
			if !withMeta {
				break
			}
			en, err := meta.DecodeEntry(j)
			if err != nil {
				continue // lint reports an entry that does not decode
			}
			k, known := keys[kid.String()]
			secretish := !known || k.internal || k.sensitive || en.Sensitive
			for _, v := range meta.Strings(en.V) {
				if v == "" {
					continue
				}
				texts = append(texts, v, en.Name+": "+v)
				if secretish {
					tokens = append(tokens, leakcheck.Token{Value: v, Key: en.Name, Type: k.typ})
				}
			}
		}
		sort.Strings(texts)
		slices.SortFunc(tokens, func(a, b leakcheck.Token) int { return strings.Compare(a.Key+"\x00"+a.Value, b.Key+"\x00"+b.Value) })
		ir := leakcheck.IndexRow{ID: r.ID.String(), Table: t.String(), Label: label, Source: string(src), Texts: texts, Tokens: tokens}
		if withMeta && t == schema.TableMetaKeys && fieldBool(r, leakKeyInternal) {
			ir.KeyNames = []string{fieldText(r, leakKeyName)}
		}
		out = append(out, ir)
	}
	return out
}
