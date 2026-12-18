package wire

// hooksecrets.go — the secret half of lore's commit and push checks on
// cmd/lore (SECRETS_AND_REFERENCES 19.4, D3, D4; ported from saas/cmd/cli
// secret_scanner.go coreSecrets, P3-MODEB-10). Every repo, not only a
// client repo: a credential must never reach any remote.
//
//	docs (path → bytes: staged files, a commit message, pushed blobs)
//	  ─▶ HookScanner (team rules + repo .gitleaks.toml; a personal "off"
//	     never applies to a shared commit)
//	  ─▶ a .lore/data row file is scanned field by field with the
//	     committed secret_allows entries (only entries in the index count),
//	     then its whole text for anything no field held; any other file as
//	     plain text
//	  ─▶ a commit: findings the same row already held at HEAD are not new
//	     (hooksecrets_history.go), one notice line counts them
//	  ─▶ E_LEAK_BLOCKED naming file, line and rule, never the value
//
// Fails closed: a scanner or allow list that cannot be built refuses.

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/scanner/gitleaks"
	"github.com/thesatellite-ai/lore/engine"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/logic/scan"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/fspath"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/model/value"
	opssettings "github.com/thesatellite-ai/lore/ops/settings"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// secret_allows row fields and folder (schema.Builtin).
const (
	allowsDirRel    = ".lore/data/secret_allows/"
	allowFieldRowID = "row_id"
	allowFieldField = "field"
	allowFieldRule  = "rule_id"
	allowFieldHash  = "match_hash"
	allowFieldPath  = "path"
	maxMatchHash    = 1<<32 - 1
	loreDataMark    = ".lore/data/"
)

// HookSecrets scans docs for credentials before a commit or push from the
// repository at root; where names the action ("commit", "push").
// Findings already in history (hooksecrets_history.go: at HEAD for a
// commit, on the remote for a push) go to the notice sink: one line for
// rows, and one per remote ref naming each plain file's path and line.
func (a *App) HookSecrets(ctx context.Context, root, where string, docs map[string][]byte) error {
	ctx = withGitReads(ctx) // one answer per git question in the check (H-401)
	old, err := a.hookSecrets(ctx, root, where, docs)
	for _, l := range historyLines(old, where) {
		a.notice(l)
	}
	return err
}

// PushCommitMsgPrefix starts the doc key of a pushed commit's message
// ("message of commit <short sha>"), as the pre-push hook names it: a
// message is no file, so it has no row, field or path an allow entry can
// name, and no earlier version to compare with.
const PushCommitMsgPrefix = "message of commit "

// isCommitMessageDoc reports whether doc key p is a commit message (the
// one a commit check reads, or a pushed commit's).
func isCommitMessageDoc(p string) bool {
	return p == checkWhereCommitMsg || strings.HasPrefix(p, PushCommitMsgPrefix)
}

// pushBasesKey is the context key of the commits a push check counts as
// already on the remote (WithPushBases).
type pushBasesKey struct{}

// WithPushBases returns ctx whose push secret check treats a value the
// same row already held at one of bases (commits the remote has: the
// boundary of what the push sends) as not new, exactly as the commit
// check treats a value the row held at HEAD (bug B1-14). Why: after `lore
// migrate run` every row file is rewritten, so every pushed row is a new
// blob; without this the commit passed ("already in the same row at HEAD")
// and the push of that same commit was refused (user report). Without
// bases (an empty remote, or a caller that sets none) every finding of a
// pushed blob blocks, as before.
func WithPushBases(ctx context.Context, bases []string) context.Context {
	return context.WithValue(ctx, pushBasesKey{}, bases)
}

// pushBasesOf is the bases WithPushBases set (nil when none).
func pushBasesOf(ctx context.Context) []string {
	b, _ := ctx.Value(pushBasesKey{}).([]string)
	return b
}

// hookSecrets is HookSecrets returning, instead of printing, the
// findings let through as already in history: `lore check leaks`
// runs on its own App, whose notice sink the command hooks never set, so
// it prints that line as its result.
func (a *App) hookSecrets(ctx context.Context, root, where string, docs map[string][]byte) (inHistory []historyHit, err error) {
	defer func() {
		if err != nil {
			// #261: this refusal (a credential) has nothing `lore leaks
			// allow` approves, and it is now the last one: the kept leak
			// refusal of an earlier action must not be what --from-refusal
			// approves next (best effort, as noteLeakRefusal is)
			_ = a.ForgetLeakRefusal(ctx)
		}
	}()
	if len(docs) == 0 {
		return nil, nil
	}
	// hooksecrets_kept.go (devco:D-1106): the stores' rules and the linked
	// folder's allows as kept, read from the open stores only when changed
	sc, linked, setUp, err := a.hookSecretInputs(ctx)
	if err != nil {
		return nil, errs.Wrap(errs.LeakBlocked, "cannot check for secrets: the scanner could not be built: "+err.Error(), err)
	}
	allows, err := committedAllows(ctx, root)
	if err != nil {
		return nil, err
	}
	allows.entries = append(allows.entries, linked.entries...)
	_, isGit, inStore := rowfs.StoreTop(root)
	inStore = inStore && isGit
	// asked only for a finding's hint; known from the kept inputs when they
	// were used, else it opens the stores (devco:D-1107)
	saves := sync.OnceValue(func() bool { return setUp || a.secretsAllowSaves(ctx) })
	paths := make([]string, 0, len(docs))
	for p := range docs {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	hits := scanDocs(sc, allows, paths, docs, inStore)
	switch where {
	case checkWhereCommit:
		// D2: a commit is blocked only for what it adds; a value the same
		// row already held at HEAD (a format rewrite, a moved row file) is
		// counted and named once (hooksecrets_history.go).
		hits, inHistory = dropHistoryHits(ctx, sc, root, inStore, paths, docs, hits, nil)
	case LeakWherePush:
		// The same rule for a push: a value the same row already held on
		// the remote is not new (WithPushBases).
		if bases := pushBasesOf(ctx); len(bases) > 0 {
			hits, inHistory = dropHistoryHits(ctx, sc, root, inStore, paths, docs, hits, bases)
		}
	}
	var lines, refused []string
	var k findingKinds
	for i, p := range paths {
		for _, h := range hits[i] {
			at := fmt.Sprintf("%s:%d", p, h.Line)
			if h.Field != "" {
				at += " (field " + h.Field + ")"
			}
			lines = append(lines, fmt.Sprintf("  %-40s secret: rule %s match %s", at, h.Rule, h.Preview))
			switch l := allowLineOf(p, h, inStore); {
			case isCommitMessageDoc(p):
				k.message = true
				lines = append(lines, "      fix: "+messageFix(where))
			case l != "" && !isRowDocPath(p, inStore) && !saves():
				// devco D-870: lore is not set up here, so `lore secrets
				// allow` refuses (E_NOT_A_STORE); the repo's .gitleaksignore,
				// which this check reads from the index, is the way
				k.file, k.ignoreFile = true, true
				lines = append(lines, "      not a secret? "+gitleaksIgnoreLine(p, h))
			case l != "":
				k.file = true
				lines = append(lines, "      not a secret? "+l)
			default:
				k.file, k.unnamed = true, true
			}
			refused = append(refused, "path="+p+" rule="+h.Rule)
		}
	}
	if len(lines) == 0 {
		return inHistory, nil
	}
	a.auditHookRefused(ctx, where, refused)
	return inHistory, errs.New(errs.LeakBlocked, "blocked, this "+where+" carries a secret:\n"+strings.Join(lines, "\n")).
		WithHint(leakHint(where, inStore, linked.home, k))
}

// findingKinds is what a refusal's findings were, for its hint: in a
// commit message, in a file, and whether some file finding got no ready
// allow line of its own.
// ignoreFile: lore is not set up in the repo, so the file findings name a
// .gitleaksignore line, not a `lore secrets allow` command.
type findingKinds struct{ message, file, unnamed, ignoreFile bool }

// gitleaksIgnoreLine is the next step of a file finding in a repo lore is
// not set up in: the staged-form fingerprint this check honours.
func gitleaksIgnoreLine(p string, h leakcheck.SecretHit) string {
	return "add this line to the repo's " + gitleaksIgnoreFile + " and stage it: " + p + ":" + h.Rule + ":" + strconv.Itoa(h.Line)
}

// secretsAllowSaves reports whether `lore secrets allow` can save an entry
// for this repo: false in a repo lore is not set up in (no .lore folder,
// no link), where it refuses with E_NOT_A_STORE, so a refusal there must
// not print it as the next step (devco D-870).
func (a *App) secretsAllowSaves(ctx context.Context) bool {
	_, err := a.state(ctx)
	return errs.CodeOf(err) != errs.NotAStore
}

// messageFix is the next step of a finding in a commit message: a message
// has no row id, field or path an allow entry can name, so the fix is
// always to edit the message (user report: the hint asked for --row-id
// and --field).
func messageFix(where string) string {
	if where == LeakWherePush {
		return "reword that commit without the value (git commit --amend for the last commit, git rebase -i for an older one), then push again"
	}
	return "edit the commit message and remove the value, then commit again (git commit --amend if the commit is already made)"
}

// allowLineOf is the exact `lore secrets allow` command that accepts the
// one finding h of the file at p, with its path (or row id and field),
// rule and match hash filled in; only the reason is left to write. ""
// where no entry can accept it: a commit message, or a store file that is
// not a row. A refusal that names the command keeps people from reaching
// for --no-verify (user report).
func allowLineOf(p string, h leakcheck.SecretHit, inStore bool) string {
	const reason = ` --reason "<why>"`
	switch {
	case isCommitMessageDoc(p):
		return ""
	case isRowDocPath(p, inStore):
		id, err := ids.ParseAny(strings.TrimSuffix(path.Base(p), ".json"))
		if err != nil || h.Field == "" {
			return ""
		}
		return leakcheck.AllowRowCommand(id.String(), shellWord(h.Field), h.Rule, h.Preview)
	case inStore:
		return ""
	}
	return "lore secrets allow --file " + shellWord(p) + " --rule " + h.Rule + " --match-hash " + h.Preview + reason
}

// leakHint is the next step of a refused commit or push. A code repo keeps
// its allow entries in .lore/data/secret_allows, to be committed with the
// change (and, for a push, pushed again); a store clone has no .lore/data:
// `lore secrets allow` there writes and commits the entry itself, as
// <folder>/secret_allows/<id>.json in the store, so the person only
// commits (or pushes) again (never --no-verify). k says what the findings
// were: a refusal of a commit message alone never names an allow command.
// linkedHome is the store folder a linked repo's allows are saved in ("" in
// an unlinked repo): there `lore secrets allow` writes and commits the
// entry in that folder, and the repo gets no file to add (issue #126: the
// hint asked for a .lore/data/secret_allows file a linked repo never has).
func leakHint(where string, inStore bool, linkedHome string, k findingKinds) string {
	if !k.file {
		return "the value is in a commit message: follow the `fix:` line under it (no --no-verify needed)"
	}
	vault := "store the value in your vault and reference it (${secret:…}); if it is not a secret: " + leakcheck.AllowRowTemplate()
	if !k.unnamed {
		vault = "store the value in your vault and reference it (${secret:…}, or a placeholder such as ${DB_PASSWORD}); if a finding is not a secret, run the `not a secret?` line printed under it with your reason (a .gitleaksignore <path>:<rule>:<line> entry works too)"
	}
	again, storeAgain := "then commit again", "commit again"
	if where == LeakWherePush {
		again, storeAgain = "commit it, then push again", "push again"
	}
	if k.ignoreFile {
		vault = "store the value in your vault and reference it (${secret:…}, or a placeholder such as ${DB_PASSWORD}); if a finding is not a secret, add the .gitleaksignore line printed under it and stage .gitleaksignore (lore is not set up in this repo, so lore secrets allow cannot save an entry here)"
	}
	if k.message {
		vault += "; for a finding in a commit message, follow the `fix:` line under it"
	}
	if k.ignoreFile {
		return vault + ", " + again + " (no --no-verify needed)"
	}
	if inStore {
		return vault + " (a store has no .lore/data: lore writes and commits the entry itself, as <folder>/secret_allows/<id>.json), then " + storeAgain + " (no --no-verify needed)"
	}
	if linkedHome != "" {
		return vault + "; lore saves the entry in " + linkedHome + ", the store folder this repo is linked to, so there is no file to add here; then " + storeAgain + " (no --no-verify needed)"
	}
	return vault + ", add the new .lore/data/secret_allows file, " + again + " (no --no-verify needed)"
}

// hookIndexEnv passes on the index git gave the hook. `git commit -a`,
// `git commit <paths>` and some `--amend` forms run the hooks with
// GIT_INDEX_FILE naming a temporary index that holds what is being
// committed; gitEnv drops inherited repo-locating variables, so without
// this every check read the default .git/index and a secret added by
// `git commit -a` was never seen (docs bug B1). A relative value is
// relative to the directory git ran the hook in, the worktree top.
func hookIndexEnv(top string) []string {
	idx := os.Getenv(envGitIndexFile)
	if idx == "" {
		return nil
	}
	if !filepath.IsAbs(idx) {
		if top != "" {
			idx = filepath.Join(top, idx)
		} else if abs, err := filepath.Abs(idx); err == nil {
			idx = abs
		}
	}
	return []string{"GIT_INDEX_FILE=" + idx}
}

// storeAllowsPathspec matches every secret_allows row file of a store
// clone: <folder>/secret_allows/<id>.json at any folder depth (and the old
// <folder>/.lore/data/secret_allows/ layout, D-w).
const storeAllowsPathspec = ":(glob)**/" + schema.TableSecretAllows + "/*.json"

// committedAllows reads every secret_allows row file in the git index under
// root's .lore/data (19.4: only the tree being committed counts), and the
// repo top's .gitleaksignore from the same index (gitleaksignore.go). Not
// a git checkout: none. A file that does not decode allows nothing.
func committedAllows(ctx context.Context, root string) (hookAllows, error) {
	top := gitTop(ctx, root)
	if top == "" {
		return hookAllows{}, nil
	}
	env := hookIndexEnv(top)
	list := gitRun{dir: root, env: env, args: []string{"ls-files", "-z", "--full-name", "--", allowsDirRel}}
	if _, isGit, inStore := rowfs.StoreTop(root); inStore && isGit {
		list = gitRun{dir: top, env: env, args: []string{"ls-files", "-z", "--full-name", "--", storeAllowsPathspec}}
	}
	out, err := list.output(ctx)
	if err != nil {
		return hookAllows{}, errs.Wrap(errs.Internal, "list committed secret allow entries", err)
	}
	paths := strings.Split(string(out), "\x00")
	blobs, err := indexBlobs(ctx, top, env, append(paths, gitleaksIgnoreFile)) // one git process, not one per entry
	if err != nil {
		return hookAllows{}, err
	}
	var allows hookAllows
	if b, ok := blobs[gitleaksIgnoreFile]; ok {
		allows.ignore = parseGitleaksIgnore(b)
	}
	for _, p := range paths {
		b, ok := blobs[p]
		if !ok {
			continue
		}
		if al, ok := allowOfFile(b); ok {
			allows.entries = append(allows.entries, al)
		}
	}
	return allows, nil
}

// linkedAllows is the secret_allows entries of the store folder a linked
// repo's link names (devco D-736): there `lore secrets allow --file`
// writes them, since a linked repo's .lore/data holds no rows, and lore
// commits them to the store itself. nil in an unlinked repo, and when the
// folder cannot be read here: the check then takes fewer allows, never
// more (fail closed).
func (a *App) linkedAllows(ctx context.Context) linkedAllowSet {
	// where `lore secrets allow --file` writes them (SettingsHomeStore,
	// devco:D-1090: a linked repo's folder even while its .lore/data
	// still holds rows)
	src, err := a.SettingsHomeStore(ctx, schema.TableSecretAllows)
	if err != nil || src == "" || src == store.SourceRepo {
		return linkedAllowSet{}
	}
	out := linkedAllowSet{home: a.StoreLabel(src)}
	eng, err := a.hookRowsEngine(ctx) // eng.List reads the row files
	if err != nil {
		return out
	}
	rows, err := eng.List(ctx, src, schema.TableSecretAllows)
	if err != nil {
		return out
	}
	for _, r := range rows {
		if al, ok := allowOfRow(r); ok {
			out.entries = append(out.entries, al)
		}
	}
	return out
}

// linkedAllowSet is what linkedAllows found: the entries, and home, the
// folder a linked repo's allows are saved in as a person names it ("" in an
// unlinked repo), which the refusal's hint names (leakHint).
type linkedAllowSet struct {
	entries []scan.Allow
	home    string
}

// allowOfFile reads one secret_allows row file; false for a deleted,
// malformed or incomplete entry (every part must be there: fail closed).
func allowOfFile(b []byte) (scan.Allow, bool) {
	r, err := row.Decode(b)
	if err != nil {
		return scan.Allow{}, false
	}
	return allowOfRow(r)
}

// allowOfRow reads one secret_allows row (a decoded file, or a row of the
// linked folder); false for a deleted, malformed or incomplete entry.
func allowOfRow(r row.Row) (scan.Allow, bool) {
	if r.Deleted {
		return scan.Allow{}, false
	}
	n, ok := r.Fields[allowFieldHash].(value.Number)
	if !ok {
		return scan.Allow{}, false
	}
	h, err := n.Int64()
	if err != nil || h < 0 || h > maxMatchHash {
		return scan.Allow{}, false
	}
	if path := fieldText(r, allowFieldPath); path != "" {
		// a file entry (`secrets allow --file`): no row, the path is the key
		return scan.Allow{Field: fileAllowKey(path), RuleID: fieldText(r, allowFieldRule), MatchHash: uint32(h)}, true
	}
	target, err := ids.ParseAny(fieldText(r, allowFieldRowID))
	if err != nil {
		return scan.Allow{}, false
	}
	return scan.Allow{RowID: target, Field: fieldText(r, allowFieldField), RuleID: fieldText(r, allowFieldRule), MatchHash: uint32(h)}, true
}

// fileAllowPrefix marks a file entry among the allows: its Allow has no
// RowID and Field "file:<repo-relative path>", so scan.Filter (row ids)
// never matches it and fileAllowed matches only that path.
const fileAllowPrefix = "file:"

// fileAllowKey is the Allow.Field of a file entry for path.
func fileAllowKey(path string) string { return fileAllowPrefix + path }

// fileAllowed drops the findings of a plain file at p that a committed
// file entry accepts (same path, rule and match hash).
func fileAllowed(p string, found []scan.Finding, allows []scan.Allow) []scan.Finding {
	key := fileAllowKey(p)
	out := found[:0:0]
	for _, f := range found {
		ok := false
		for _, a := range allows {
			if a.RowID.IsZero() && a.Field == key && a.RuleID == f.RuleID && a.MatchHash == f.MatchHash {
				ok = true
				break
			}
		}
		if !ok {
			out = append(out, f)
		}
	}
	return out
}

// scanDocs scans every document on GOMAXPROCS goroutines (the scanner is
// safe for concurrent use; item 30: a 5,000-row commit scanned one file
// after another). hits[i] are the findings of paths[i], so the refusal
// lists them in path order whatever finished first.
func scanDocs(sc scan.Scanner, allows hookAllows, paths []string, docs map[string][]byte, inStore bool) [][]leakcheck.SecretHit {
	hits := make([][]leakcheck.SecretHit, len(paths))
	if len(paths) == 0 {
		return hits
	}
	_ = sc.Scan("", "") // build a lazy scanner once, before the workers share it
	workers := min(runtime.GOMAXPROCS(0), len(paths))
	next := make(chan int)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				hits[i] = scanDoc(sc, allows, paths[i], docs[paths[i]], inStore)
			}
		}()
	}
	for i := range paths {
		next <- i
	}
	close(next)
	wg.Wait()
	return hits
}

// scanDoc scans one document (see the file comment).
// inStore: p is a path in a store clone, whose row files sit at
// <folder>/<table>/<id>.json rather than under .lore/data.
// A hit a .gitleaksignore fingerprint names (path, rule, line) is dropped
// last, on the hits as the refusal would print them.
func scanDoc(sc scan.Scanner, allows hookAllows, p string, b []byte, inStore bool) []leakcheck.SecretHit {
	if isBinaryDoc(b) {
		return nil // devco:Q-8: a binary file is not scanned (git's rule, as gitleaks)
	}
	content := string(b)
	if strings.Contains("/"+p, "/"+loreDataMark) || (inStore && isStoreRowPath(p)) {
		if r, err := row.Decode(b); err == nil && !r.ID.IsZero() {
			return allows.ignore.drop(p, oneHitPerValue(scanRowDoc(sc, allows.entries, r, content)))
		}
	}
	// The path is the field of a plain document, so path-scoped filters
	// (a go.sum module hash) can tell the file; hits keep no field.
	found := sc.Scan(p, content)
	return allows.ignore.drop(p, oneHitPerValue(hitsOf(content, "", sameValueAllowed(found, fileAllowed(p, found, allows.entries)))))
}

// sameValueAllowed drops from kept (found after the allow entries) every
// finding whose value an entry allowed under another rule: one value is
// often matched by a lore rule and the gitleaks rule it covers, the
// refusal names one of them (oneHitPerValue), and an entry written for
// that one must accept the value, not leave the other rule blocking it.
func sameValueAllowed(found, kept []scan.Finding) []scan.Finding {
	if len(kept) == len(found) {
		return kept
	}
	left := map[scan.Finding]bool{}
	for _, f := range kept {
		left[f] = true
	}
	allowed := map[string]bool{} // field + fingerprint of each allowed value
	for _, f := range found {
		if !left[f] {
			allowed[f.Field+"\x00"+f.Preview] = true
		}
	}
	out := kept[:0:0]
	for _, f := range kept {
		if !allowed[f.Field+"\x00"+f.Preview] {
			out = append(out, f)
		}
	}
	return out
}

// oneHitPerValue keeps one hit per (line, field, fingerprint) (W-9, spec
// 19.10): lore's own rule and the gitleaks rule it covers (github_token
// and github-pat) both match one token, and the refusal listed the value
// twice under two rules. The kept rule is chosen the same way every run:
// a lore pack rule (gitleaks.Covers) before any other, then the smaller
// id. Order otherwise stays as found.
func oneHitPerValue(hits []leakcheck.SecretHit) []leakcheck.SecretHit {
	if len(hits) < 2 {
		return hits
	}
	type key struct {
		line         int
		field, print string
	}
	own := gitleaks.Covers()
	better := func(a, b string) bool { // a is preferred over b
		_, ownA := own[a]
		_, ownB := own[b]
		if ownA != ownB {
			return ownA
		}
		return a < b
	}
	at := map[key]int{}
	out := make([]leakcheck.SecretHit, 0, len(hits))
	for _, h := range hits {
		k := key{h.Line, h.Field, h.Preview}
		if i, dup := at[k]; dup {
			if better(h.Rule, out[i].Rule) {
				out[i] = h
			}
			continue
		}
		at[k] = len(out)
		out = append(out, h)
	}
	return out
}

// isStoreRowPath reports whether p is a row file of a store clone.
func isStoreRowPath(p string) bool {
	_, _, ok := rowfs.LayoutStore.SplitRowPath(p)
	return ok
}

// secretKey identifies one secret value under one rule.
type secretKey struct {
	rule string
	hash uint32
}

// scanRowDoc scans a row file field by field with its allow entries, then
// the whole text for anything no field held.
func scanRowDoc(sc scan.Scanner, allows []scan.Allow, r row.Row, content string) []leakcheck.SecretHit {
	names := make([]string, 0, len(r.Fields))
	for n := range r.Fields {
		names = append(names, n)
	}
	sort.Strings(names)
	seen := map[secretKey]bool{}
	var out []leakcheck.SecretHit
	for _, name := range names {
		for _, text := range fieldTexts(r.Fields[name]) {
			found := sc.Scan(name, text)
			for _, f := range found {
				seen[secretKey{f.RuleID, f.MatchHash}] = true
			}
			line := lineOfField(content, name)
			for _, f := range sameValueAllowed(found, scan.Filter(r.ID, found, allows)) {
				out = append(out, leakcheck.SecretHit{Line: line, Rule: f.RuleID, Preview: f.Preview, Field: name, Hash: f.MatchHash})
			}
		}
	}
	var rest []scan.Finding
	for _, f := range sc.Scan("", content) {
		if !seen[secretKey{f.RuleID, f.MatchHash}] {
			rest = append(rest, f)
		}
	}
	return append(out, hitsOf(content, "", rest)...)
}

// fieldTexts are the texts of a field the write path scans: a text, each
// item of a list, the JSON form of anything else.
func fieldTexts(v value.Value) []string {
	if v == nil {
		return nil
	}
	switch v.Kind() {
	case value.KindText:
		return []string{v.String()}
	case value.KindList:
		return value.ItemStrings(v)
	default: // every other kind is scanned in its JSON form, else its text
		if b, ok := value.JSONForm(v); ok {
			return []string{string(b)}
		}
		return []string{v.String()}
	}
}

// lineOfField is the 1-based line of a field's key in a row file.
func lineOfField(content, name string) int {
	i := strings.Index(content, `"`+name+`"`)
	if i < 0 {
		return 1
	}
	return strings.Count(content[:i], "\n") + 1
}

// hitsOf maps scanner findings over content to hits.
func hitsOf(content, field string, fs []scan.Finding) []leakcheck.SecretHit {
	out := make([]leakcheck.SecretHit, 0, len(fs))
	for _, f := range fs {
		line := f.Line
		if f.Offset >= 0 && f.Offset <= len(content) {
			line = strings.Count(content[:f.Offset], "\n") + 1
		}
		out = append(out, leakcheck.SecretHit{Line: line, Rule: f.RuleID, Preview: f.Preview, Field: field})
	}
	return out
}

// Hook names of secret.hook_refused (v0.1.17 secrets_hookaudit.go).
const (
	hookPreCommit = "pre-commit"
	hookPrePush   = "pre-push"
)

// auditHookRefused records secret.hook_refused for every finding a commit
// or push check refused (SECRETS 16, FA-AGENT-7): hook, path and rule id,
// never the text or its preview. Other checks record nothing. Best effort
// by design: the check already refuses, so a failed audit append must not
// turn the refusal into another error; it goes to the notice sink.
func (a *App) auditHookRefused(ctx context.Context, where string, refused []string) {
	hook := ""
	switch where {
	case checkWhereCommit:
		hook = hookPreCommit
	case LeakWherePush:
		hook = hookPrePush
	default:
		return
	}
	record := a.hookAuditRecorder(ctx) // hookaudit_light.go: no store opened for it (devco:D-1107)
	for _, r := range refused {
		if err := record(ctx, engine.ActionLeakHookRefused, engine.SecretAudit{Command: hook, Result: "hook=" + hook + " " + r}); err != nil {
			a.notice("lore: warning: secret.hook_refused was not recorded: " + err.Error())
		}
	}
}

var _ opssettings.FindingHasher = (*App)(nil)

// FindingMatchHash implements opssettings.FindingHasher (bug B1-15): the
// commit refusal names a finding by its fingerprint (scan.Mask,
// "sha256:" + hex), the allow entry stores the finding's 32-bit match
// hash. The field's texts are scanned with the commit check's rules
// (HookScanner) and the one finding of rule whose fingerprint starts with
// fingerprint (lower-case hex, no prefix) gives the hash; none, or two
// different values, is refused with the command that lists every finding.
func (a *App) FindingMatchHash(ctx context.Context, r row.Row, field, rule, fingerprint string) (uint32, error) {
	sc, err := a.HookScanner(ctx)
	if err != nil {
		return 0, err
	}
	found := map[uint32]bool{}
	var v value.Value = r.Fields[field]
	if field == row.KeyOrigin && !r.Origin.IsZero() {
		v = r.Origin // devco:R-10: `lore check leaks --rows` scans `_o` too
	}
	for _, text := range fieldTexts(v) {
		for _, f := range sc.Scan(field, text) {
			fp := strings.TrimPrefix(f.Preview, "sha256:")
			if f.RuleID == rule && (strings.HasPrefix(fp, fingerprint) || strings.HasPrefix(fingerprint, fp)) {
				found[f.MatchHash] = true
			}
		}
	}
	const list = "list the findings with their exact allow commands: lore check leaks --rows"
	switch len(found) {
	case 1:
		for h := range found {
			return h, nil
		}
	case 0:
		return 0, errs.New(errs.NotFound, "secrets allow: no "+rule+" finding with fingerprint sha256:"+fingerprint+" in the "+field+" of "+r.ID.String()).WithHint(list)
	}
	return 0, errs.New(errs.InvalidInput, "secrets allow: fingerprint sha256:"+fingerprint+" names more than one "+rule+" finding in the "+field+" of "+r.ID.String()).WithHint("give more of the fingerprint, or " + list)
}

var _ opssettings.FileAllower = (*App)(nil)

// RepoFilePath implements opssettings.FileAllower: p as a slash path
// relative to the repo top, the key the commit check compares with. An
// absolute p, or one starting with ./ or ../, is read as usual (from the
// working directory). Any other relative p is the path a refused commit or
// push printed, which is relative to the repo top (H-310, #231): it is read
// from the working directory when a file is there and from the repo top when
// one is there, so the printed allow line works in any folder of the repo,
// also in a lore project in a subfolder. When both name a file and they
// differ, the person picks with ./ or the path from the working directory,
// never a silent guess. A path outside the repo is refused.
func (a *App) RepoFilePath(ctx context.Context, p string) (string, error) {
	top := gitTop(ctx, a.opts.RepoDir)
	if top == "" {
		return "", errs.New(errs.InvalidInput, "secrets allow --file: "+a.opts.RepoDir+" is not in a git repo")
	}
	top = fspath.Canonical(top)
	abs := p
	if !filepath.IsAbs(abs) {
		base := top
		if wd, err := os.Getwd(); err == nil && within(top, fspath.Canonical(wd)) {
			base = fspath.Canonical(wd)
		}
		abs = filepath.Join(base, p)
		if base != top && !explicitlyRelative(p) {
			fromTop := filepath.Join(top, p)
			hereOK, topOK := repoFileExists(ctx, top, abs), repoFileExists(ctx, top, fromTop)
			switch {
			case topOK && !hereOK:
				abs = fromTop
			case topOK && hereOK && filepath.Clean(abs) != filepath.Clean(fromTop):
				here, _ := filepath.Rel(base, abs)
				up, _ := filepath.Rel(base, fromTop)
				return "", errs.New(errs.InvalidInput, "--file "+p+" names two files: "+filepath.ToSlash(mustRel(top, abs))+" (from this folder) and "+filepath.ToSlash(p)+" (from the repo top)").
					WithHint("say which: --file ./" + filepath.ToSlash(here) + " for the one in this folder, --file " + filepath.ToSlash(up) + " for the one a refused commit names")
			}
		}
	}
	abs = filepath.Join(fspath.Canonical(filepath.Dir(abs)), filepath.Base(abs))
	rel, err := filepath.Rel(top, abs)
	if err != nil || !within(top, abs) || rel == "." {
		return "", errs.New(errs.InvalidInput, "secrets allow --file: "+p+" is not a file in this repo ("+top+")")
	}
	return filepath.ToSlash(rel), nil
}

// explicitlyRelative reports p starts with ./ or ../ (either separator):
// the person named a path from the working directory on purpose.
func explicitlyRelative(p string) bool {
	s := filepath.ToSlash(p)
	return s == "." || s == ".." || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../")
}

// repoFileExists reports abs (under top) is a file on disk or in the index
// of the repo at top: a refused commit's file may be staged but gone from
// disk, and the allow still names it.
func repoFileExists(ctx context.Context, top, abs string) bool {
	if fi, err := os.Lstat(abs); err == nil && !fi.IsDir() {
		return true
	}
	rel, err := filepath.Rel(top, abs)
	if err != nil || !within(top, abs) {
		return false
	}
	out, err := gitRun{dir: top, args: []string{"ls-files", "--cached", "--", filepath.ToSlash(rel)}}.output(ctx)
	return err == nil && strings.TrimSpace(string(out)) == filepath.ToSlash(rel)
}

// mustRel is filepath.Rel(base, p), or p when they share no root.
func mustRel(base, p string) string {
	if r, err := filepath.Rel(base, p); err == nil {
		return r
	}
	return p
}

// FileFindingHash implements opssettings.FileAllower: the match hash of
// the one finding of rule in the repo file path (as staged, else as on
// disk) whose fingerprint starts with fingerprint.
func (a *App) FileFindingHash(ctx context.Context, path, rule, fingerprint string) (uint32, error) {
	top := gitTop(ctx, a.opts.RepoDir)
	var content []byte
	if top != "" {
		if blobs, err := indexBlobs(ctx, top, hookIndexEnv(top), []string{path}); err == nil {
			content = blobs[path]
		}
	}
	if content == nil {
		b, err := os.ReadFile(filepath.Join(fspath.Canonical(top), filepath.FromSlash(path)))
		if err != nil {
			return 0, errs.Wrap(errs.NotFound, "secrets allow --file: cannot read "+path, err)
		}
		content = b
	}
	sc, err := a.HookScanner(ctx)
	if err != nil {
		return 0, err
	}
	found := map[uint32]bool{}
	for _, f := range sc.Scan(path, string(content)) {
		fp := strings.TrimPrefix(f.Preview, "sha256:")
		if f.RuleID == rule && (strings.HasPrefix(fp, fingerprint) || strings.HasPrefix(fingerprint, fp)) {
			found[f.MatchHash] = true
		}
	}
	switch len(found) {
	case 1:
		for h := range found {
			return h, nil
		}
	case 0:
		return 0, errs.New(errs.NotFound, "secrets allow --file: no "+rule+" finding with fingerprint sha256:"+fingerprint+" in "+path).
			WithHint("stage the file and run lore check leaks --staged: it prints each finding's rule and fingerprint")
	}
	return 0, errs.New(errs.InvalidInput, "secrets allow --file: fingerprint sha256:"+fingerprint+" names more than one "+rule+" finding in "+path).WithHint("give more of the fingerprint")
}
