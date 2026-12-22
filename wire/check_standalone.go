package wire

// check_standalone.go — `lore check leaks` and `lore check pr-body` on
// cmd/lore (ops/check.Checker, Options.Local.Leaks; P3-CMDLORE-8), ported
// from the old binary's check_port.go / check_cmd.go onto the core's F16
// check (App.LeakCheckDocs) and logic/leakcheck.CheckCI.
//
//	pr-body ─▶ HookSecrets (every repo), then LeakCheckDocs("PR body", {file: body})
//	leaks   ─▶ --ci: key loosening since the default branch, then every
//	           .lore/data row file must belong to this project (no store)
//	        ─▶ --as-client: CheckAsClient (check_asclient_standalone.go)
//	        ─▶ --history: CheckHistory (check_history.go, D-870): secrets and
//	           (D-994) internal notes of every version; with --as-client
//	           read as the client would
//	        ─▶ default: staged files (+ --commit-msg) ─▶ LeakCheckDocs
//	           ("commit"); silent when clean
//
// The check is a Local operation, so the process's App has opened nothing:
// the checker opens its own App from the same Options on first use.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/logic/leakcheck"
	"github.com/thesatellite-ai/lore/model/errs"
	opscheck "github.com/thesatellite-ai/lore/ops/check"
)

// check output and names (v0.1.17's).
const (
	checkCIClean = "✓ lore check leaks --ci: every row in .lore/data belongs to this project"
	// checkCINoLore is --ci's clean line in a repo with no .lore/ at all
	// (a linked client repo, as the docs require): no row file can leak
	// through it; ids in staged files and commit messages are the commit
	// hook's check (it reads the org store, which CI has not got).
	checkCINoLore       = "✓ lore check leaks --ci: this repo has no .lore folder, so it holds no lore rows (ids in commits are checked by the commit hook, lore check leaks)"
	checkWhereCommit    = "commit"
	checkWhereCommitMsg = "commit message"
	checkDataPrefix     = ".lore/data/"
)

// standaloneLeaks implements opscheck.Checker for cmd/lore.
type standaloneLeaks struct {
	opts Options
	res  *OrgResolution
	once sync.Once
	app  *App
	err  error
}

var _ opscheck.Checker = (*standaloneLeaks)(nil)

// appOf is the checker's own App (built once from the process's Options).
func (l *standaloneLeaks) appOf() (*App, error) {
	l.once.Do(func() { l.app, l.err = New(l.opts) })
	return l.app, l.err
}

// CheckText implements opscheck.Checker (check.pr_body).
func (l *standaloneLeaks) CheckText(ctx context.Context, in opscheck.TextIn) error {
	ctx = withGitReads(ctx) // one answer per git question in the check (H-401)
	a, err := l.appOf()
	if err != nil {
		return err
	}
	docs := map[string][]byte{in.Where: in.Body}
	// Secrets first, in every repo (own, client, no link), with the same
	// rules and refusal check leaks uses; then F16, which checks only
	// client repos (LeakCheckDocsExplain returns early for an own repo).
	root, err := os.Getwd()
	if err != nil {
		return errs.Wrap(errs.Internal, "getwd", err)
	}
	return a.withLeakExtras(ctx, l.res, func() error { // one open for both (hookreadonly.go)
		if serr := a.HookSecrets(ctx, root, in.Where, docs); serr != nil {
			return serr
		}
		return a.LeakCheckDocsExplain(ctx, l.res, in.Where, docs, in.Explain)
	})
}

// CheckLeaks implements opscheck.Checker.
func (l *standaloneLeaks) CheckLeaks(ctx context.Context, in opscheck.LeaksIn) (opscheck.LeaksOut, error) {
	// the check only reads the repo: each git question is asked once in
	// it, however many of its parts ask (bug hunt H-401)
	ctx = withGitReads(ctx)
	root, err := os.Getwd()
	if err != nil {
		return opscheck.LeaksOut{}, errs.Wrap(errs.Internal, "getwd", err)
	}
	switch {
	case in.CI:
		// devco R-12: secrets in what the checkout carries, in every repo
		// (a client repo with no .lore folder above all: its CI is the
		// backstop for a push that skipped the hooks), then the structure.
		serr := checkCISecrets(ctx, root, in.Since, os.Getenv)
		if UntouchedRepo(ctx, root) != "" {
			// F-3: a client repo holds no lore files by design, so --ci
			// (run from its root or any subfolder) has no rows to check:
			// clean, never "run from the project root".
			if serr != nil {
				return opscheck.LeaksOut{}, serr
			}
			return opscheck.LeaksOut{Message: checkCINoLore}, nil
		}
		if cerr := joinLeakErrors(serr, checkCI(ctx, root)); cerr != nil {
			return opscheck.LeaksOut{}, cerr
		}
		return opscheck.LeaksOut{Message: checkCIClean}, nil
	case in.History: // devco D-870 (check_history.go)
		a, aerr := l.appOf()
		if aerr != nil {
			return opscheck.LeaksOut{}, aerr
		}
		msg, herr := a.CheckHistory(ctx, l.res, root, in.Since, in.AsClient, in.Explain)
		return opscheck.LeaksOut{Message: msg}, herr
	case in.AsClient: // later 515 (check_asclient_standalone.go)
		a, aerr := l.appOf()
		if aerr != nil {
			return opscheck.LeaksOut{}, aerr
		}
		if cerr := a.CheckAsClient(ctx, l.res, root, in.Explain); cerr != nil {
			return opscheck.LeaksOut{}, cerr
		}
		return opscheck.LeaksOut{Message: AsClientClean}, nil
	}
	// the commit hooks' check: its reads never replay a store's whole
	// history, so the first commit after an upgrade does not pay for it
	// (hookread.go in the git backend, devco:D-1122)
	ctx = gitbackend.WithHookRead(ctx)
	defer func() {
		leakTrace(os.Stderr)(fmt.Sprintf("store history: %d whole-history replays", gitbackend.FullReplays()))
	}()
	docs := map[string][]byte{}
	if in.CommitMsg != "" {
		b, rerr := os.ReadFile(filepath.Clean(commitMsgFile(ctx, root, in.CommitMsg)))
		if rerr != nil {
			return opscheck.LeaksOut{}, opscheck.ReadFileError("check leaks --commit-msg: cannot read "+in.CommitMsg, rerr).
				WithHint("give the commit message file (the commit-msg hook passes it as $1, usually .git/COMMIT_EDITMSG)")
		}
		docs[checkWhereCommitMsg] = stripGitComments(b)
	}
	if in.Staged || in.CommitMsg == "" {
		if serr := stagedFiles(ctx, root, docs); serr != nil {
			return opscheck.LeaksOut{}, serr
		}
	}
	a, err := l.appOf()
	if err != nil {
		return opscheck.LeaksOut{}, err
	}
	// The hook fails closed in a client repo when lore is gone (clientmark.go).
	markClientRepo(ctx, root, l.res)
	// A Local operation skips the registry's v0.1.17 gate (oldRowsGate):
	// someone who only commits would never learn the repo still waits
	// for `lore fix`, so the commit hook says it in the gate's one line.
	if hasV017Rows(gitTopLevel(ctx, root)) {
		a.notice(OldRowsReadLine)
	}
	// mac:firstcommit-staged-binary: a compiled program the commit adds
	// is named in the check's own output (the hook prints it), never
	// refused (compiledstaged.go)
	compiled := compiledProgramsLine(ctx, gitTop(ctx, root), docs)
	// Secrets first, in every repo (hooksecrets.go), then F16 (client repos).
	var old []historyHit
	var allowed []leakcheck.Finding // #129: text findings a text allow covered, named below
	// hookreadonly.go (devco:D-1173): the secret rules and the leak index
	// read one open, with the org folders the index reads attached first
	serr := a.withLeakExtras(ctx, l.res, func() error {
		var serr error
		old, serr = a.hookSecrets(ctx, root, checkWhereCommit, docs)
		if serr != nil {
			return serr
		}
		// devco:D-720: F16 reads only the lines this commit adds, so an
		// edit to an already-committed file is not refused for its old text.
		leakDocs := docs
		var was map[string]map[int][]string
		if in.Staged || in.CommitMsg == "" {
			ch, aerr := stagedChanges(ctx, root)
			if aerr != nil {
				serr = aerr
			}
			leakDocs, was = addedLinesOnly(docs, ch.added), ch.was
		}
		if serr == nil {
			// #267: a passage already in a commit the remote has is not new;
			// #268: in the changed file itself, only on the line it was on
			top := gitTop(ctx, root)
			known := WithKnownText(WithReplacedLines(ctx, was), top, func() []string { return commitKnownCommits(ctx, top) })
			allowed, serr = a.leakCheckDocsAllowed(known, l.res, checkWhereCommit, leakDocs, in.Explain)
		}
		return serr
	})
	if serr != nil {
		// D3: a refused commit leaves the index as the person staged it,
		// without the files the pre-commit hook added (hookindex.go).
		HookIndexRestore(ctx, root)
		return opscheck.LeaksOut{}, serr
	}
	var lines []string
	// values already in history (the same row at HEAD, the same file on
	// the remote): let through, named once
	lines = append(lines, historyLines(old, checkWhereCommit)...)
	lines = append(lines, textAllowedLines(allowed)...)
	if in.Explain {
		if _, here := a.leakStaysHere(ctx, l.res, checkWhereCommit); here {
			lines = append(lines, leakStaysHereLine) // devco:D-1180
		}
	}
	if compiled != "" {
		lines = append(lines, "lore: "+compiled)
	}
	return opscheck.LeaksOut{Message: strings.Join(lines, "\n")}, nil // silent when clean
}

// checkCI is F16's CI mode over the checked-out tree's .lore/data.
func checkCI(ctx context.Context, root string) error {
	if found, err := KeyLooseningsSince(ctx, root, ""); err == nil && len(found) > 0 {
		return keyLoosening(found)
	}
	pid := orgcfg.ProjectID(root)
	if pid == "" {
		return errs.New(errs.InvalidInput, "a .lore folder without .lore/data/_meta.json in "+root+": rows cannot be checked against this project").
			WithHint("lore doctor names what the .lore folder is missing; a client repo must hold no .lore folder at all")
	}
	dataDir := filepath.Join(root, rowfs.LoreDir, rowfs.DataDir)
	tree, err := readDataTree(dataDir)
	if err != nil {
		return errs.Wrap(errs.Internal, "read .lore/data", err)
	}
	fs := leakcheck.CheckCIMode(tree, pid, leakcheck.CIOwnCopiesKept)
	if len(fs) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "lore check leaks --ci: %d row file(s) must not be in this repo:\n", len(fs))
	fixes := map[string]bool{}
	var hint []string
	byHand := 0 // findings no command repairs
	for _, f := range fs {
		where := f.Where
		if f.Path != "" {
			where = f.Path + " (" + f.Where + ")"
		}
		fmt.Fprintf(&b, "  %s: %s\n", where, f.Detail)
		if f.Fix == "" {
			byHand++
		} else if !fixes[f.Fix] {
			fixes[f.Fix] = true
			hint = append(hint, "run `"+f.Fix+"` in a checkout of this repo, then commit and push the rewritten files")
		}
	}
	// A finding with no command (a row of another project, a team
	// profile) is the author's to remove; `lore check leaks` without --ci
	// checks staged files only, so it is never named as the way to list
	// them (user report: it exits 0 in the same clone).
	if byHand > 0 {
		hint = append(hint, "ask the author to remove the files listed above that name no command")
	}
	return errs.New(errs.LeakBlocked, strings.TrimSuffix(b.String(), "\n")).WithHint(strings.Join(hint, "; "))
}

// joinLeakErrors is one error for the CI check's two halves (secrets,
// structure), so a structure finding never hides a secret (devco R-12: the
// secret was never named because the check failed for another reason).
// Either may be nil; two E_LEAK_BLOCKED join their messages and hints.
func joinLeakErrors(a, b error) error {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	var ea, eb *errs.Error
	if !errors.As(a, &ea) || !errors.As(b, &eb) || ea.Code != errs.LeakBlocked || eb.Code != errs.LeakBlocked {
		return a
	}
	return errs.New(errs.LeakBlocked, ea.Message+"\n"+eb.Message).WithHint(ea.Hint + "; " + eb.Hint)
}

// keyLoosening joins KeyLooseningsSince findings into one E_LEAK_BLOCKED.
func keyLoosening(found []error) error {
	lines := make([]string, 0, len(found))
	hints := make([]string, 0, len(found))
	for _, f := range found {
		var e *errs.Error
		if errors.As(f, &e) {
			lines, hints = append(lines, e.Message), append(hints, e.Hint)
			continue
		}
		lines = append(lines, f.Error())
	}
	return errs.New(errs.LeakBlocked, strings.Join(lines, "; ")).WithHint(strings.Join(hints, "; "))
}

// gitTop is the repo top of dir ("" when not a git checkout).
func gitTop(ctx context.Context, dir string) string {
	out, err := gitRun{dir: dir, args: []string{"rev-parse", "--show-toplevel"}}.output(ctx)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// stagedFiles adds every staged file (added, copied, modified, renamed),
// read from the index: what is checked is what is committed.
func stagedFiles(ctx context.Context, root string, docs map[string][]byte) error {
	top := gitTop(ctx, root)
	if top == "" {
		return nil // not a git checkout: nothing is staged
	}
	env := hookIndexEnv(top) // `git commit -a` / `<paths>`: the hook's temporary index
	// Staged against the commits the check counts as history (bug L-1):
	// HEAD when it is pushed; else the pushed commits under it, so an
	// amend checks every file of the commit it replaces, not only what
	// the amend changes.
	against := historyBases(ctx, top)
	if len(against) == 0 || (len(against) == 1 && against[0] == "HEAD") {
		against = []string{""} // HEAD (none yet: everything staged)
	}
	seen := map[string]bool{}
	var paths []string
	for _, base := range against {
		args := []string{"diff", "--cached", "--name-only", "-z", "--diff-filter=ACMR"}
		if base != "" {
			args = append(args, base)
		}
		out, err := gitRun{dir: top, env: env, args: args}.output(ctx)
		if err != nil {
			return errs.Wrap(errs.Internal, "list staged files", err)
		}
		for _, p := range strings.Split(string(out), "\x00") {
			if p != "" && !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
		}
	}
	// One `git cat-file --batch` for every path (indexblobs.go), not one
	// `git show` each; a submodule or a missing path is left out as before.
	blobs, err := indexBlobs(ctx, top, env, paths)
	if err != nil {
		return err
	}
	for p, content := range blobs {
		docs[p] = content
	}
	return nil
}

// commitMsgFile resolves the commit-msg hook's $1 (relative to the repo
// top; a monorepo project's hook runs from the project folder).
func commitMsgFile(ctx context.Context, root, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	if _, err := os.Stat(filepath.Join(root, p)); err == nil {
		return filepath.Join(root, p)
	}
	if top := gitTop(ctx, root); top != "" {
		return filepath.Join(top, p)
	}
	return p
}

// stripGitComments drops git's "#" comment lines; every other line,
// trailers included, is checked (coordinator Q13).
func stripGitComments(b []byte) []byte {
	var out []string
	for _, ln := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(ln, "#") {
			out = append(out, ln)
		}
	}
	return []byte(strings.Join(out, "\n"))
}

// readDataTree reads every regular file under dataDir through an os.Root
// (no symlink leaves the folder), keyed ".lore/data/<rel>".
func readDataTree(dataDir string) (map[string][]byte, error) {
	r, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }() // read-only: nothing to lose
	tree := map[string][]byte{}
	err = fs.WalkDir(r.FS(), ".", func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() || !d.Type().IsRegular() {
			return werr
		}
		b, rerr := r.ReadFile(p)
		if rerr != nil {
			return rerr
		}
		tree[checkDataPrefix+p] = b
		return nil
	})
	return tree, err
}
