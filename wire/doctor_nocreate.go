package wire

// doctor_nocreate.go — a READ never sets a repo up (decided 2026-11-08):
// an operation that only reads (Spec.OnlyReads: list, show, search,
// status, whoami, store list, sync status, doctor, …) run in a git repo
// with no .lore/ creates nothing in it: no .lore/, no cache db, no
// .gitattributes, no merge-driver config, no hooks. It answers from what
// exists, or says lore is not set up there (lore init). Only a write keeps
// the implicit setup of the repo open (open.go creates .lore/ and its
// cache on first use, and the live hook then wires git). Before, a
// `lore memory list` or `lore sync status` in any clone left
// .lore/lore-cache.db, .gitattributes and seven hooks behind, and the next
// command saw a half-made project.
//
//	host.Runner.Run / App.runLocal (Spec.OnlyReads) ─▶ ctx carries noCreate
//	open(ctx) in a git repo with no .lore/ ─▶ E_NOT_A_STORE, nothing written
//	App.state / configState ─▶ the refusal is not memoised on the App (a
//	                           later command on the same App, e.g. `lore
//	                           api`, opens normally), only for the rest of
//	                           this run (noCreateRun): doctor's ~25 checks
//	                           each asked the App, and each failed open ran
//	                           git rev-parse, the setup resolution and the
//	                           bare-repo probe again (doctor --all in ~ ran
//	                           git 100 times for one answer)
//	DoctorChecks ─▶ one note instead of one "could not run" per check

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/model/errs"
)

// noCreateKey marks a context whose repo open must not create .lore/.
type noCreateKey struct{}

// noCreateRun is one read run's memory of the App's refused opens. A read
// creates nothing, so within one run a refused open stays refused: the
// next ask gets the same error without running git again. It lives in the
// run's ctx, not on the App, so the next run (a long-lived `lore api`)
// opens afresh. Its fields are read and written under App.mu.
type noCreateRun struct {
	// write marks a run that may write, but not set a repo up
	// (WithNoSetUp): open refuses in a git repo with no .lore/ as for a
	// read, while the run is not a read anywhere else (push reports,
	// the roster fallback of a read outside a project).
	write bool

	stateErr  error // App.state's refusal in this run
	configErr error // App.configState's refusal in this run

	// tops memoises gitTopLevel per folder for the run: the setup
	// resolution, the read-only notice and doctor's checks each asked git
	// for the same folder's top. A read creates no repo, so the answer
	// cannot change within the run.
	topsMu sync.Mutex
	tops   map[string]string
}

// topLevel is gitTopLevel(dir) asked once per read run (ask runs git).
func (r *noCreateRun) topLevel(dir string, ask func() string) string {
	r.topsMu.Lock()
	defer r.topsMu.Unlock()
	if top, ok := r.tops[dir]; ok {
		return top
	}
	top := ask()
	if r.tops == nil {
		r.tops = map[string]string{}
	}
	r.tops[dir] = top
	return top
}

// WithNoCreate is ctx for a run that only reads (Spec.OnlyReads). The host's
// Runner applies it to every read before its hooks run, so the hooks that
// read the project after the op (the Context section) are covered too.
// A ctx that is already a read run keeps its memory (one run, one answer).
func WithNoCreate(ctx context.Context) context.Context {
	if readOnlyRun(ctx) {
		return ctx
	}
	return context.WithValue(ctx, noCreateKey{}, &noCreateRun{})
}

// WithNoSetUp is ctx for a run that may write but must not set a repo up
// (S-2, the untouched-repo rule): every command but the ones that set a
// repo up on purpose (init, setup, link: host.setsUpRepo). In a git repo
// with no .lore/ its open refuses like a read's, with the write's line
// (noProjectErr), so nothing is created there: no .lore/, no cache, no
// live lock in .git/lore, no hooks or merge driver. Before, a write there
// (lore vars set, lore task add) made .lore/ and wired git by itself, or
// refused with E_NOT_FOUND only after taking the live lock. A ctx that is
// already a read run stays one.
func WithNoSetUp(ctx context.Context) context.Context {
	if NoCreate(ctx) {
		return ctx
	}
	return context.WithValue(ctx, noCreateKey{}, &noCreateRun{write: true})
}

// readOnlyRun reports whether ctx is a read run (WithNoCreate), not a
// write that only may not set a repo up (WithNoSetUp).
func readOnlyRun(ctx context.Context) bool {
	r := noCreateOf(ctx)
	return r != nil && !r.write
}

// NoCreate reports whether ctx forbids creating .lore/ (WithNoCreate,
// WithNoSetUp).
func NoCreate(ctx context.Context) bool {
	return noCreateOf(ctx) != nil
}

// noCreateOf is ctx's read-run memory, nil outside a read run.
func noCreateOf(ctx context.Context) *noCreateRun {
	v, _ := ctx.Value(noCreateKey{}).(*noCreateRun)
	return v
}

// loreFolderName is the project folder a repo open creates (rows, lock
// and local state live in it; the cache is under the lore home).
const loreFolderName = ".lore"

// loreFolderAt reports whether top already holds a .lore/ folder with
// something in it. Any such .lore/ counts (an older lore's layout, a
// half-run init): doctor then checks it, and only a repo with none at all
// is left alone. An empty .lore/ does not count: git never carries an
// empty folder, so only a lore run made it, and nobody set the repo up
// (D-20: `lore setup --agent-hooks` used to leave one, and every later
// command then treated the repo as set up and wired git into it).
func loreFolderAt(top string) bool {
	entries, err := os.ReadDir(filepath.Join(top, loreFolderName))
	return err == nil && len(entries) > 0
}

// settingUpHere reports a command that sets the repo up (no noCreate on
// ctx: lore init and the other host.setsUpRepo commands) whose .lore/
// already exists, even empty: `lore init` makes it (rootInitAt) before
// it opens the repo, and that open must set the project up, taking the id
// a store link gives the repo (LinkedRemoteProject), instead of reading
// the repo as a client repo linked by its remote. An empty .lore/ stopped
// counting as a project (loreFolderAt, D-20), so init in a second clone
// of a linked repo failed "that folder is not attached". A repo with no
// .lore/ at all (org link, sync in a client repo) is unaffected.
func settingUpHere(ctx context.Context, top string) bool {
	if NoCreate(ctx) {
		return false
	}
	fi, err := os.Stat(filepath.Join(top, loreFolderName))
	return err == nil && fi.IsDir()
}

// noProjectErr is open's refusal under noCreate: top is a git repo with no
// .lore/. A write run (WithNoSetUp) says so with its own line.
func noProjectErr(ctx context.Context, top string) error {
	if r := noCreateOf(ctx); r != nil && r.write {
		return UntouchedError(ctx, top)
	}
	return orBeforeLore(ctx, top, errs.New(errs.NotAStore, "lore isn't set up in "+top+" (no .lore folder); a read creates nothing there").
		WithHint(noProjectHintAt(ctx, top)))
}

// noProjectHint is the next step of a command refused in a git repo
// with no lore data. `lore init` adds .lore/ and an agent-file pointer,
// which a repo that must stay free of lore files (a docs or skills repo
// published as is) cannot take; linking it to an org store folder keeps
// it clean, and personal notes read there with neither (devco P-4).
const noProjectHint = "lore init sets this repo up (or the This folder step of `lore setup`); to keep it free of lore files, link it to an org store folder instead: lore org link --org <org> --project <folder> (personal notes, --to me, are listed and searched here without either)"

// noRemoteHint is noProjectHint for a repo with no hosted remote (devco
// D-1069, issue #256): an org link names the repo by its remote, so the
// `lore org link` that noProjectHint names is refused there; this hint
// names only steps that run in such a repo (a local-only repo, or one made
// by git init in a folder that reads an org store folder), the store
// render into a file among them (devco D-1073).
const noRemoteHint = "lore init sets this repo up (or the This folder step of `lore setup`); this repo has no hosted remote, so it cannot be linked to an org store folder (a link names the repo by its remote): add one first (git remote add origin <url>), or read a store folder here with --store <org>/<folder> (lore store folder list --store <org> lists the folders; lore render --store <org>/<folder> --out <file> renders one into a file; personal notes, --to me, are listed and searched here without either)"

// noProjectHintAt is the next step of a command refused in the git repo
// top with no lore data: noRemoteHint when top has no hosted remote,
// noProjectHint otherwise.
func noProjectHintAt(ctx context.Context, top string) string {
	if norm, _ := orgcfg.Remotes(ctx, top); len(norm) == 0 {
		return noRemoteHint
	}
	return noProjectHint
}

// ownOrgOf is the org whose own repo the checkout is (the org's stores
// attach to it and it is no client repo of that org), "" otherwise.
func ownOrgOf(ctx context.Context, opts Options) string {
	if opts.ClientRepo != nil {
		if c := opts.ClientRepo(ctx); c.Org != "" || c.Unlisted != "" {
			return ""
		}
	}
	for _, s := range rawOrgStores(ctx, opts) {
		if base, _, _ := strings.Cut(string(s.Name), targetSep); base != "" {
			return base
		}
	}
	return ""
}

// withOwnOrgLink is err with the noProjectHint's org link filled in for
// an own repo of org (devco D-551: the refusal in an own repo not linked
// to a folder left the org and --own for the reader to guess); err as it
// is when org is "" or err carries another hint.
func withOwnOrgLink(err error, org string) error {
	e, ok := err.(*errs.Error) //nolint:errorlint // only the refusal itself, never one wrapped in another error
	if org == "" || !ok || e.Hint != noProjectHint {
		return err
	}
	return e.WithHint("lore init sets this repo up (or the This folder step of `lore setup`); to keep it free of lore files, link it to a folder of " + org + "'s store as its own repo: lore org link --org " + org + " --project <folder> --own (lore store folder list --store " + org + " lists the folders); a row read by --id, and every read with --store " + org + ", works here without either")
}

// doctorNoProjectNote is DoctorChecks' one line for a git repo with no
// lore project (instead of every store check failing to run).
const doctorNoProjectNote = doctorNoProjectPrefix + " (lore init sets one up)"

// doctorNoProjectPrefix starts doctorNoProjectNote; a client repo's note
// ends with the org link instead of lore init (I-13).
const doctorNoProjectPrefix = "no lore project in this repo, so the store checks were skipped"

// gitRepoWithoutLore reports whether the command's folder is in a git work
// tree whose top has no .lore/ (the case doctor must leave untouched).
func (a *App) gitRepoWithoutLore(ctx context.Context) bool {
	top := gitTopLevel(ctx, a.projectDir())
	if top == "" {
		return false
	}
	return !loreFolderAt(a.loreRootFrom(top))
}

// loreRootFrom is the folder whose .lore/ counts for the command's folder:
// the nearest folder from projectDir up to top holding .lore/ (a monorepo
// subproject), else top.
func (a *App) loreRootFrom(top string) string {
	dir, err := filepath.Abs(a.projectDir())
	if err != nil {
		return top
	}
	if r, rerr := filepath.EvalSymlinks(dir); rerr == nil {
		dir = r
	}
	for d := dir; len(d) >= len(top); d = filepath.Dir(d) {
		if loreFolderAt(d) {
			return d
		}
		if d == top || filepath.Dir(d) == d {
			break
		}
	}
	return top
}

// UntouchedRepo is the top of the git repo dir is in when that repo holds
// no lore data (no .lore/ from dir up to its top, as loreRootFrom looks),
// "" otherwise (a lore project, or not a git repo). S-2: such a repo, one
// a store only links included, is left byte-identical by every command but
// init, setup and org link, so the commands that write files of the work tree
// outside the repo store (render, sync install-action) ask this first.
func UntouchedRepo(ctx context.Context, dir string) string {
	top := gitTopLevel(ctx, dir)
	if top == "" {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	if r, rerr := filepath.EvalSymlinks(abs); rerr == nil {
		abs = r
	}
	for d := abs; len(d) >= len(top); d = filepath.Dir(d) {
		if loreFolderAt(d) {
			return ""
		}
		if d == top || filepath.Dir(d) == d {
			break
		}
	}
	if loreFolderAt(top) {
		return ""
	}
	return top
}

// UntouchedError is the refusal of a write in an UntouchedRepo (top). A
// checkout of a lore repo that only lacks .lore/ here (a commit from before
// lore, a sparse cone) gets beforeLoreErr's line instead of "lore init".
func UntouchedError(ctx context.Context, top string) error {
	return orBeforeLore(ctx, top, errs.New(errs.NotAStore, "lore isn't set up in "+top+" (no .lore folder); lore changes nothing in a repo it isn't set up in").
		WithHint(noProjectHintAt(ctx, top)))
}
