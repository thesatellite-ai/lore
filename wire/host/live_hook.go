package host

// live_hook.go — LiveHook: v0.1.17 live rows (refs/lore/live) around every
// operation of a binary built from the root module (LORE_TEAM_SPEC F1-F3,
// F8; STORE_SERVER_SPEC phase D: cmd/lore as the release binary).
//
// Flow:
//
//	Options ─▶ WrapBackend: the repo store's backend gets liveBackend
//	        └▶ LiveRef: `lore live …` (ops/live) gets liveRefAdapter
//	Around  ─▶ a liveRun on ctx (sessions keyed by git top level)
//	        ─▶ prepare (lock, fetch when due, integrate) for the cwd repo
//	        ─▶ refuse a write when the remote ref was rewritten (E_READ_ONLY)
//	           or this binary is below min_lore_version (E_OLD_LORE)
//	        ─▶ the operation ─▶ finish every session (push, status line)
//
// No package state: the sessions live on the run's context, so `lore api`
// serves each request with its own fetch and push, as v0.1.17's api runner
// did (finishLive per request).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/adapters/live"
	"github.com/thesatellite-ai/lore/adapters/lorehome"
	"github.com/thesatellite-ai/lore/adapters/scanner/gitleaks"
	"github.com/thesatellite-ai/lore/logic/clock"
	"github.com/thesatellite-ai/lore/logic/orgconf"
	"github.com/thesatellite-ai/lore/logic/repourl"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/op"
	opscoord "github.com/thesatellite-ai/lore/ops/coord"
	opsdoctor "github.com/thesatellite-ai/lore/ops/doctor"
	opsfix "github.com/thesatellite-ai/lore/ops/fix"
	opslive "github.com/thesatellite-ai/lore/ops/live"
	opsorg "github.com/thesatellite-ai/lore/ops/orgcmd"
	opsrender "github.com/thesatellite-ai/lore/ops/render"
	opsrepoinit "github.com/thesatellite-ai/lore/ops/repoinit"
	opsstores "github.com/thesatellite-ai/lore/ops/stores"
	opssync "github.com/thesatellite-ai/lore/ops/sync"
	opstask "github.com/thesatellite-ai/lore/ops/task"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/wire"
)

// HookLive is LiveHook's name.
const HookLive = "live"

// LiveConfig configures LiveHook.
type LiveConfig struct {
	// BranchIsolated reports whether the checkout is on an isolated code
	// branch (branch layers, code-repo mode: BRANCH_LAYERS 4): new rows of
	// live kinds then stay with the code. cmd/lore passes
	// wire.App.RepoBranchIsolated; nil keeps every branch shared.
	BranchIsolated func(ctx context.Context) bool
	// Home is the lore home (~/.lore), where config.yaml lives.
	Home string
	// WorkDir is the folder commands run in (the project is found from it).
	WorkDir string
	// Version is the binary's version (min_lore_version floor, live meta).
	Version string
	// PinVersion is the release the lore-sync-merge workflow pins: Version,
	// or a loretest build's LORE_TEST_PIN_VERSION, so stories can see a
	// stale pin (doctor's warning, install-action's update; devco:D-742).
	// Empty means Version.
	PinVersion string
	// Stderr receives the live status lines; nil is os.Stderr.
	Stderr io.Writer
	// HoldFinishLines keeps the lines a CLI operation's end-of-run push and
	// landing print (`lore live: (live, pushed)`, "landed on main …") until
	// Live.FlushHeld, so they follow the command's own result as in
	// v0.1.17 (the run finishes inside the operation, before the surface
	// prints). A `lore api` request never holds. cmd/lore sets it and
	// flushes after the command; false prints at once.
	HoldFinishLines bool
	// Clock stamps live versions and fetch ages; nil is the wall clock.
	// Test builds pass a fixed clock (LORE_NOW).
	Clock clock.Clock
	// Git runs git; nil is gitref.Exec (git from PATH).
	Git gitref.Git
	// LeakCheck is the F16 check of rows about to reach the live ref or the
	// default branch, both readable by the repo's client (where: "live
	// write" or "landing"; docs: live path → row body). cmd/lore passes
	// wire.App.LeakCheckDocs; nil checks nothing.
	LeakCheck func(ctx context.Context, where string, docs map[string][]byte) error
	// RepoAddresses is the repo identity half of `lore sync` (PROV2, Q2:
	// address notices and the ask-once question), run at the start of
	// every sync; cmd/lore passes wire.App.SyncRepoAddresses. nil skips it.
	RepoAddresses func(ctx context.Context)
	// PersonalStore is the personal store the active setup configures (the
	// url `lore whoami` shows on its personal line), "" when none is set
	// up (devco:D-654): the "not set up: run lore store init --name me"
	// hint is only true then; with one configured but not attached to the
	// command, following it made a second personal store. cmd/lore passes
	// wire.App.PersonalStoreURL; nil keeps the not-set-up hint.
	PersonalStore func(ctx context.Context) string
	// Signer is the lore identity (`lore whoami`) that signs live commits
	// when the repo's git has no user.name/user.email (FLAG4: an existing
	// git identity always wins, git config is never changed); cmd/lore
	// passes wire.App.LoreSignature, the signer of every core store commit
	// (r3-sign). nil, or ok=false, signs as liveSignatureFallback.
	Signer func(ctx context.Context) (name, email string, ok bool)
	// OrgLive is the `live:` block of the org entry this repo resolves to
	// (orgs[].live in config.yaml; nil when no org or no block): its keys
	// override the top-level live: ones for this command (P3-MODEB-2,
	// CONFIG_GUIDE "overridden per org entry"). cmd/lore passes the org
	// resolution's entry; nil reads only the top level.
	OrgLive func(ctx context.Context) *orgconf.Live
	// OrgFloor is the min_lore_version of the org entry this repo resolves
	// to ("" none; copied from lore-org.yaml): every live commit raises
	// _live/meta.json to at least it, so an older lore cannot write a live
	// ref made after the org declared its floor (devco:D-735). nil = none.
	OrgFloor func(ctx context.Context) string
	// PushHold is asked right before refs/lore/live is pushed: ok true
	// with commits on the local ref made after `after` keeps the push from
	// running and prints reason once (F-9: a person the org removed must
	// not publish writes made after the removal with the sync that brings
	// it). cmd/lore passes wire.App.LivePushHold; nil holds nothing.
	PushHold func(ctx context.Context) (after time.Time, reason string, ok bool)
	// MetaStatus gives the metadata lines of `lore sync status`
	// (quarantined rows, registries past their key cap; FA-META-11);
	// cmd/lore passes wire.App.MetaStatusLines. nil prints none.
	MetaStatus func(ctx context.Context) (quarantined, overCap []string)
	// StoreFetches starts a read's due fetches of the store clones no org
	// lookup fetches (stores.yaml, the personal store) before the repo's
	// fetch and the org lookup, so they overlap (devco:D-1029): it returns
	// ctx carrying them for the stores' syncs and a wait run when the
	// operation ends. root is the project folder ("" = none). cmd/lore
	// passes wire.App.StartStoreFetches; nil starts none (each store then
	// fetches at its first read).
	StoreFetches func(ctx context.Context, root string, now time.Time) (context.Context, func())
	// ClientRepo reports whether the repo of WorkDir resolves as a client
	// repo of an org (J-11: a link of a repo with no .lore/ installs the
	// leak guard there, clientguard.go; devco:D-754: the git wiring and
	// lore sync change none of its tracked files, clientwiring.go);
	// cmd/lore passes the org resolution's role. nil installs nothing and
	// treats every repo as an own repo.
	ClientRepo func(ctx context.Context) bool
	// RepoLinked reports whether the repo of WorkDir is linked to a store
	// folder (an org link names it), so its rows live in the store and
	// nothing its ignored .lore/data holds blocks `lore sync` or warns in
	// the git wiring (devco:D-1083, dataignore.IgnoredRowFiles). cmd/lore
	// passes the org resolution's link; nil treats every repo as unlinked.
	RepoLinked func(ctx context.Context) bool
	// LinkedMove is the command that moves a linked repo's live rows to
	// the store folder it is linked to (live_linkheld.go, devco:D-1095):
	// a linked repo never lands them on its branch, and the landing line,
	// doctor and `lore sync status` name it. cmd/lore passes the D-729
	// adopt --move command; nil (or "") prints a generic one.
	LinkedMove func(ctx context.Context) string
	// LandAsk asks the person at the terminal whether a landing onto a
	// shared main (a client repo, or a remote at a network address) may
	// push straight to it (live_landpr.go, devco:D-1046, devco:D-1096);
	// without a yes it goes to LandPRBranch. cmd/lore passes
	// a stdin prompt that answers false without a terminal; nil never asks.
	LandAsk LandAskFunc
}

// Leak check actions (the refusal names them).
const (
	leakWhereLive    = "live write"
	leakWhereLanding = "landing"
	leakWhereRepo    = "repo write"
)

// leakCheck runs cfg.LeakCheck over rows of folder (tombstones carry no
// content and are skipped). Each row is named by the path it gets in the
// checkout once landed (.lore/data/<table>/<id>.json, as leakCheckBranch
// names a branch row), not by its live-tree path (<folder>/<table>/<id>.json):
// the leak checker applies its row-file rules (the client projection of
// the actors a row names) only to paths it knows as row files, and on the
// live-tree path it read the row as free text, so its created_by, an id on
// the org roster, blocked a live task in a linked client repo that the
// same write on the branch passed.
func (h *liveHost) leakCheck(ctx context.Context, where, folder string, rows map[live.RowKey]live.File) error {
	if h.cfg.LeakCheck == nil {
		return nil
	}
	docs := make(map[string][]byte, len(rows))
	for k, f := range rows {
		if f.Deleted() {
			continue
		}
		b, err := f.EncodeBody()
		if err != nil {
			return errs.Wrap(errs.LeakBlocked, "cannot check: encode "+k.String(), err)
		}
		docs[mainDataPath(folder, k.Table+"/"+k.ID+rowFileExt)] = b
	}
	return h.cfg.LeakCheck(ctx, where, docs)
}

// leakCheckBranch runs cfg.LeakCheck over the branch rows of a write (the
// repo store's .lore/data, which the client reads once committed); the
// documents are the rows' own bytes, tombstones skipped.
func (h *liveHost) leakCheckBranch(ctx context.Context, folder string, changes []store.Change) error {
	if h.cfg.LeakCheck == nil || len(changes) == 0 {
		return nil
	}
	docs := make(map[string][]byte, len(changes))
	for _, ch := range changes {
		if ch.Row.Deleted || len(ch.Row.Doc) == 0 {
			continue
		}
		docs[mainDataPath(folder, string(ch.Row.Table)+"/"+ch.Row.ID.String()+rowFileExt)] = ch.Row.Doc
	}
	return h.cfg.LeakCheck(ctx, leakWhereRepo, docs)
}

// liveHost is LiveHook's shared configuration.
type liveHost struct {
	cfg LiveConfig
	mu  sync.Mutex // serialises status lines of concurrent `lore api` runs
	// holding sends line() to held (a CLI run's finish, live_holdlines.go).
	holding bool
	held    []string
	// remap moves commit links to rewritten shas (OnRewrite; nil: none).
	remap RewriteRemap
}

func (h *liveHost) clock() clock.Clock {
	if h.cfg.Clock != nil {
		return h.cfg.Clock
	}
	return clock.Real{}
}

func (h *liveHost) git() gitref.Git {
	if h.cfg.Git != nil {
		return h.cfg.Git
	}
	return gitref.Exec{}
}

// line writes one status line (no trailing newline) to the host's stderr.
func (h *liveHost) line(text string) {
	w := h.cfg.Stderr
	if w == nil {
		w = os.Stderr
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.holding {
		h.held = append(h.held, text)
		return
	}
	_, _ = io.WriteString(w, text+"\n") // a status line that cannot be printed is lost, the write is not
}

// lockNotice prints a lock wait's line (lockholder.Wait) on the host's
// stderr.
func (h *liveHost) lockNotice(line string) { h.line("lore: " + line) }

// liveRun is one operation's live sessions, keyed by git top level.
type liveRun struct {
	h     *liveHost
	kind  live.FetchKind
	agent bool
	// read: the run is a read command (readRun) or a dry run (dryRun),
	// which writes no git config (owner bug 6): no tracking refspec, no
	// wiring, and it never pushes (S-1).
	read bool
	// asked: the run is a push the person asked for (pushAsked).
	asked bool
	// doctor: the run is `lore doctor`, whose report carries the
	// leak-guard warning itself (doctorGuard): the wiring's notice of it
	// would print it twice.
	doctor bool
	// still: a dry run or a CI-form run (stillRun): its sessions take no
	// lock, fetch nothing and integrate nothing, so .git stays as it was.
	still bool
	// ci: a CI-form run (ciRun): no "lore sync sets up …" wiring note.
	ci       bool
	sessions map[string]*liveSession
	// queued is every context withRun marked with the run's store lock
	// arrivals (rowfs.WithArrivals): finish and release give up the places
	// the run still keeps in those queues (rowfs.LeaveQueues, devco:D-1066).
	queued []context.Context
	// storeWrites counts the store writes this run asked a liveBackend for
	// (Write, WriteAudited, WritePurge with at least one change or purged
	// id), counted before any routing or check: staleRowsAnswer reruns an
	// operation only while it is 0, so an operation that wrote anything
	// before its E_NOT_FOUND is never run twice (B-ERRS2-4).
	storeWrites int
	// cachesMu guards caches, the read cache of every session opened in
	// this run: dropCaches empties them all when any git under the run's
	// context writes outside them (withRun's gitref.WriteObserver), and
	// that may happen on any goroutine the operation runs git on.
	cachesMu sync.Mutex
	caches   []*gitref.ReadCache
}

// addCache records a session's read cache for dropCaches.
func (r *liveRun) addCache(c *gitref.ReadCache) {
	r.cachesMu.Lock()
	defer r.cachesMu.Unlock()
	r.caches = append(r.caches, c)
}

// dropCaches forgets every cached git answer of the run's sessions.
func (r *liveRun) dropCaches() {
	r.cachesMu.Lock()
	defer r.cachesMu.Unlock()
	for _, c := range r.caches {
		c.Invalidate()
	}
}

// noteStoreWrite records a store write of the run on ctx (no-op outside a
// hooked run).
func noteStoreWrite(ctx context.Context, n int) {
	if r := runFrom(ctx); r != nil && n > 0 {
		r.storeWrites++
	}
}

type liveRunKey struct{}

// runFrom is the run on ctx (nil outside a hooked run: no live overlay).
func runFrom(ctx context.Context) *liveRun {
	r, _ := ctx.Value(liveRunKey{}).(*liveRun)
	return r
}

// session is the prepared session of the repo at top (nil when live rows
// do not apply there).
func (r *liveRun) session(ctx context.Context, top string) *liveSession {
	if s, ok := r.sessions[top]; ok {
		if s != nil {
			s.prepare(ctx)
		}
		return s
	}
	var s *liveSession
	// One read cache per session (one repository, one operation): the
	// row-by-row reads of an operation ask git the same questions about
	// refs/lore/live, HEAD and origin/<default> over and over, and every
	// write the session makes goes through this same cache, which drops
	// those answers (gitref.ReadCache). prepare drops them again once the
	// live lock is held, for writes other processes made meanwhile.
	cache := gitref.NewReadCache(r.h.git())
	repo, err := gitref.Open(ctx, top, cache)
	if err == nil && !repo.Bare() {
		// a read starts its live lock and fetch before the org's live
		// settings resolve (live_prefetch.go, devco:D-1026)
		s, err = openLiveSession(ctx, r.h, repo, top, r.kind, r.read && !r.still)
		if s != nil {
			s.agent = r.agent
			s.read = r.read
			s.asked = r.asked
			s.still = r.still
			s.ci = r.ci
			s.cache = cache
			r.addCache(cache)
		}
		if err != nil {
			r.h.line(liveLogPrefix + err.Error())
		}
	}
	r.sessions[top] = s
	if s != nil {
		s.prepare(ctx)
	}
	return s
}

// refetch refetches every session of the run that did not fetch (see
// liveSession.refetch) and reports whether any did.
func (r *liveRun) refetch(ctx context.Context) bool {
	did := false
	for _, s := range r.sessions {
		if s != nil && s.refetch(ctx) {
			did = true
		}
	}
	return did
}

// dropHeld forgets every session's held companion rows (dropCompanions of
// all of them): they were held for writes that did not happen.
func (r *liveRun) dropHeld() {
	for _, s := range r.sessions {
		if s != nil && len(s.companions) > 0 {
			s.companions = nil
		}
	}
}

// finish ends every session of the run, in top-level order.
func (r *liveRun) finish(ctx context.Context) {
	defer r.leaveQueues() // last: finish's own pushes take the store locks in the run's place
	defer r.h.holdLines(ctx)()
	tops := make([]string, 0, len(r.sessions))
	for t := range r.sessions {
		tops = append(tops, t)
	}
	sort.Strings(tops)
	for _, t := range tops {
		if s := r.sessions[t]; s != nil {
			s.finish(ctx)
		}
	}
}

// release drops every session's live lock without finishing the run
// (nothing is pushed or landed): a git hook that refuses (a pre-push leak
// refusal) stops here.
func (r *liveRun) release() {
	for _, s := range r.sessions {
		if s != nil {
			s.release()
		}
	}
	r.leaveQueues()
}

// leaveQueues gives up the places the run keeps in store lock queues
// between its takes (rowfs.LeaveQueues): the writers behind it go on the
// moment it ends, and its tickets are not left behind.
func (r *liveRun) leaveQueues() {
	for _, ctx := range r.queued {
		rowfs.LeaveQueues(ctx)
	}
	r.queued = nil
}

// LiveHook is the live-rows hook (see the file comment). The old binary
// keeps its own live wiring until it is deleted, so this hook is not in
// Default: cmd/lore adds it.
func LiveHook(cfg LiveConfig) Hook { return NewLive(cfg).Hook() }

// Hook is the live-rows operation hook (LiveHook).
func (l *Live) Hook() Hook {
	h := l.h
	return Hook{
		Name: HookLive,
		Options: func(o *wire.Options) {
			prev := o.WrapBackend
			o.WrapBackend = func(ctx context.Context, name store.Source, folder string, b store.Backend) store.Backend {
				if prev != nil {
					b = prev(ctx, name, folder, b)
				}
				return h.wrap(name, b)
			}
			o.LiveRef = h.liveRef
			if o.Sync == nil {
				o.Sync = liveSync{h: h} // live-only lore sync / lore land (P3-MODEB-3)
			}
			o.Context.Doctor = liveDoctor{h: h, inner: o.Context.Doctor} // live rows in `lore doctor` (live_doctor.go)
		},
		Around:  h.around,
		OnError: h.explainNotFound,
	}
}

// dirBackend is a backend that knows its repository folder.
type dirBackend interface {
	store.Backend
	Dir() string
}

// wrap puts liveBackend in front of the repo store (live mode on, a
// folder backend).
func (h *liveHost) wrap(name store.Source, b store.Backend) store.Backend {
	if name != store.SourceRepo {
		return b
	}
	d, ok := b.(dirBackend)
	if !ok {
		return b
	}
	top, folder := livePlace(d.Dir())
	return &liveBackend{inner: d, top: top, folder: folder, h: h, off: liveDisabled()}
}

// livePlace is the git top level holding dir and the live folder of the
// project there (`_root`, or the repo-relative path of a monorepo
// subproject; v0.1.17 liveRepoPlace).
func livePlace(dir string) (top, folder string) {
	real := dir
	if abs, err := filepath.Abs(dir); err == nil {
		real = abs
	}
	if r, err := filepath.EvalSymlinks(real); err == nil {
		real = r
	}
	for d := real; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			rel, err := filepath.Rel(d, real)
			if err != nil {
				return dir, live.RootFolder
			}
			return d, live.FolderFor(filepath.ToSlash(rel))
		}
		if filepath.Dir(d) == d {
			return dir, live.RootFolder
		}
	}
}

// liveProjectRoot is the nearest folder holding .lore/ from dir up to the repo
// top level ("" when none, and inside a lore store's checkout, which is
// never a code repo: STORE layout 1.5). Two .lore folders are no project
// (devco:D-876, the walk orgcfg.ProjectRoot does): the lore home's own
// (~/.lore, or LORE_HOME: the read server's run/ in it made every plain
// folder under the person's home look like a project), and one with no git
// work tree around it (lore asked git questions where git has no repository
// and failed with E_INTERNAL "not a git repository").
func liveProjectRoot(dir string) string {
	if _, _, inStore := rowfs.StoreTop(dir); inStore {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	home := loreHomeInfo()
	found := ""
	for d := abs; ; d = filepath.Dir(d) {
		if found == "" && isProjectLoreDir(filepath.Join(d, ".lore"), home) {
			found = d
		}
		if _, err := os.Stat(filepath.Join(d, ".git")); err == nil {
			return found // the work tree top: the project found below it, or none
		}
		if filepath.Dir(d) == d {
			return "" // no git work tree around dir: no project
		}
	}
}

// isProjectLoreDir reports whether lore is a project's .lore folder: a
// folder with something in it (an empty .lore/ is no project: only an
// earlier lore run left it, D-20) that is not the lore home (home, nil
// when it cannot be read).
func isProjectLoreDir(lore string, home os.FileInfo) bool {
	entries, err := os.ReadDir(lore)
	if err != nil || len(entries) == 0 {
		return false
	}
	if home == nil {
		return true
	}
	fi, err := os.Stat(lore)
	return err != nil || !os.SameFile(fi, home)
}

// loreHomeInfo is the lore home folder of this process (LORE_HOME, else
// ~/.lore) as os.Stat gives it, compared with os.SameFile so a symlinked
// or differently spelled home still matches; nil when it does not exist.
func loreHomeInfo() os.FileInfo {
	h, err := lorehome.Resolve()
	if err != nil {
		return nil
	}
	fi, err := os.Stat(h.Dir)
	if err != nil {
		return nil
	}
	return fi
}

// liveSkip are operations that never touch the live ref (v0.1.17
// liveSkipPrefixes): they run before a project exists, edit machine files
// only, or hold their own locks (migrate takes M, ranked before L).
// The store operations that leave the repo alone (opsstores.LeavesRepo)
// skip too: they write a store through its own clone and push it
// themselves (skipLive).
//
// upgrade (B4-4): it replaces the binary and then runs `lore fix` in its
// own process for this project; holding the live lock around it made that
// child wait on its parent's lock until it timed out.
var liveSkip = []string{"init", "config", "identity", "whoami", "org", "migrate", "version", "spec", "setup", "upgrade"}

// liveSkipOps are single operations that never touch the live ref although
// their noun does. None today: see skipLiveRun for task heartbeat.
var liveSkipOps = map[string]bool{}

// daemonFlag is the --daemon flag / "daemon" body key of task heartbeat
// (ops/coord HeartbeatIn.Daemon).
const daemonFlag = "daemon"

// skipLiveRun is skipLive plus the one input-dependent skip: task heartbeat
// --daemon runs for the whole agent session, so holding the live lock for
// it would block every other lore command in the checkout until the
// session ends. A one-shot heartbeat runs under the live session like any
// other command: coord.Renew stages no row (nothing is pushed), but a
// fencing failure is explained from the task row (E_CANCELLED for a task a
// person cancelled meanwhile, §7.4), so that row must be as fresh as the
// fetch rules make it, not the one of the last command that fetched.
func skipLiveRun(run *Run) bool {
	name := run.Entry.Spec().Name
	if name == opsorg.OpLink && !orgLinkDryRun(run) {
		// org link is a write: in a repo with lore data it wires the clone
		// (hook blocks with the leak guard, merge driver) like any write,
		// announced, since a read never does (owner item 6); its noun is
		// otherwise skipped (liveSkip "org"). A repo with no lore data
		// opens no live session, so it stays untouched.
		return false
	}
	if skipLive(name) {
		return true
	}
	return (name == opscoord.OpTaskHeartbeat && daemonRun(run)) || fixAllRun(run)
}

// orgLinkDryRunFlag is org link's --dry-run.
const orgLinkDryRunFlag = "dry-run"

// orgLinkDryRun reports whether run is `lore org link --dry-run` (CLI flag
// or REST body); an input it cannot read counts as a dry run, the side
// that changes less.
func orgLinkDryRun(run *Run) bool {
	if run.Cmd != nil {
		if f, err := run.Cmd.Flags().GetBool(orgLinkDryRunFlag); err == nil {
			return f
		}
		// the command may not carry the flag by that name: the command
		// line says it
		return slices.Contains(run.Args, "--"+orgLinkDryRunFlag)
	}
	if d, ok := run.Decoder.(op.JSONDecoder); ok && len(strings.TrimSpace(string(d.Body))) > 0 {
		var in opsorg.LinkIn
		return json.Unmarshal(d.Body, &in) != nil || in.DryRun
	}
	return false
}

// fixAllFlag is lore fix's --all.
const fixAllFlag = "all"

// fixAllRun reports whether run is `lore fix --all` (owner bug 14): the
// parent only starts one lore fix per repo, so it holds no live lock; held,
// the child in the repo the parent ran in waited the whole live lock
// timeout (30 s) for it.
func fixAllRun(run *Run) bool {
	if run.Entry.Spec().Name != opsfix.OpRun {
		return false
	}
	if run.Cmd != nil {
		if f, err := run.Cmd.Flags().GetBool(fixAllFlag); err == nil {
			return f
		}
		return slices.Contains(run.Args, "--"+fixAllFlag)
	}
	if d, ok := run.Decoder.(op.JSONDecoder); ok && len(strings.TrimSpace(string(d.Body))) > 0 {
		var in opsfix.RunIn
		return json.Unmarshal(d.Body, &in) == nil && in.All
	}
	return false
}

// daemonRun reports whether a task heartbeat run asks for --daemon. An
// input it cannot read counts as the daemon form, the side that never holds
// the live lock for a session's lifetime.
func daemonRun(run *Run) bool {
	if run.Cmd != nil {
		f := run.Cmd.Flags().Lookup(daemonFlag)
		return f == nil || f.Value.String() == "true"
	}
	d, ok := run.Decoder.(op.JSONDecoder)
	if !ok {
		return true
	}
	if len(strings.TrimSpace(string(d.Body))) == 0 {
		return false
	}
	var in struct {
		Daemon bool `json:"daemon"`
	}
	if err := json.Unmarshal(d.Body, &in); err != nil {
		return true
	}
	return in.Daemon
}

// fetchAlways are the operations that always fetch (TEAM-025).
var fetchAlways = map[string]bool{
	"sync.run": true, "sync.status": true, "land.run": true,
	opslive.OpRestore: true, opslive.OpCompact: true,
}

// pushAsked are the operations that are a push the person asked for
// (lore sync, lore land): their run's finish pushes waiting live writes
// even with live.autopush off. Fetching like sync is not asking for a
// push: sync status, live compact and live restore push only their own
// rewrite (S-1: no push without asking).
var pushAsked = map[string]bool{"sync.run": true, "land.run": true}

// leakExemptOps are the nouns whose branch writes skip the write-time F16
// check (noSessionLeakCheck): migrate rewrites the rows a repo already
// holds into the 0.1.18 format and adds no text of its own.
var leakExemptOps = map[string]bool{"migrate": true}

// leakExemptKey marks a run of a leakExemptOps operation on its context.
type leakExemptKey struct{}

// leakExempt reports whether ctx is a run of a leakExemptOps operation.
func leakExempt(ctx context.Context) bool {
	v, _ := ctx.Value(leakExemptKey{}).(bool)
	return v
}

// noun is the first word of an operation name ("memory" of "memory.add").
func noun(name string) string {
	n, _, _ := strings.Cut(name, ".")
	return n
}

func skipLive(name string) bool {
	if liveSkipOps[name] || opsstores.LeavesRepo(name) {
		return true
	}
	noun, _, _ := strings.Cut(name, ".")
	for _, s := range liveSkip {
		if noun == s {
			return true
		}
	}
	return false
}

// doctorFixFlag is the flag of `lore doctor --fix` (ops/doctor RunIn.Fix),
// the one repair step of an existing project: it wires
// the clone as an install step (wireInstall).
const doctorFixFlag = "fix"

// runWireMode is the wiring mode of the command run is: wireInstall for
// `lore doctor --fix` (CLI flag or REST body), wireRead for a read (plain
// `lore doctor` and readSpec), else wireAuto (init wires through
// Live.Prime and the repo.init path in around, both wireInstall). An input
// it cannot read is wireRead, the side that changes less.
func runWireMode(run *Run) wireMode {
	if run.OldRows {
		return wireRead // D7: a sync in an unmigrated 0.1.17 repo wires nothing
	}
	if dryRun(run) || renderReads(run) {
		return wireRead // C-8: --dry-run, render --check/--report/--trend write nothing, .git included
	}
	if changesOnlyLoreData(run.Entry.Spec().Name) {
		return wireRead // M-6: a migration edits no tracked file but .lore/data (.gitattributes, hooks in a tracked folder)
	}
	if run.Entry.Spec().Name == opsfix.OpRun { // lore fix wires like doctor --fix; --dry-run reads
		if fixDryRun(run) {
			return wireRead
		}
		return wireInstall
	}
	if run.Entry.Spec().Name != opsdoctor.OpRun {
		if readSpec(run.Entry.Spec()) {
			return wireRead
		}
		return wireAuto
	}
	if DoctorFixes(run) {
		return wireInstall
	}
	return wireRead // doctor without --fix reads
}

// DoctorFixes reports whether run is `lore doctor --fix` (CLI flag or
// REST body). It is false for any other command and for an input it
// cannot read. Why exported (bug hunt H-395, devco:D-1133): doctor's
// context hook shares the plain doctor's read snapshot and needs the same
// answer the wiring mode uses.
func DoctorFixes(run *Run) bool {
	if run.Entry.Spec().Name != opsdoctor.OpRun {
		return false
	}
	if run.Cmd != nil {
		f, err := run.Cmd.Flags().GetBool(doctorFixFlag)
		return err == nil && f
	}
	if d, ok := run.Decoder.(op.JSONDecoder); ok && len(strings.TrimSpace(string(d.Body))) > 0 {
		var in opsdoctor.RunIn
		return json.Unmarshal(d.Body, &in) == nil && in.Fix
	}
	return false
}

// renderReadFlags are the flags of `lore render` that write nothing: the
// CI check, the budget report and trend, and the dry run.
var renderReadFlags = []string{"check", "report", "trend", "dry-run"}

// renderReads reports whether run is `lore render` with one of
// renderReadFlags (CLI flag or REST body). render.run carries write
// permission for a plain render, so its read-only forms are told apart
// here: a CI clone's `lore render --check` wired the merge driver and seven
// hook blocks into .git before it checked (C-8). An input it cannot read
// is a read, the side that changes less.
func renderReads(run *Run) bool {
	if run.Entry == nil || run.Entry.Spec().Name != opsrender.OpRun {
		return false
	}
	if run.Cmd != nil {
		for _, f := range renderReadFlags {
			v, err := run.Cmd.Flags().GetBool(f)
			if (err == nil && v) || (err != nil && slices.Contains(run.Args, "--"+f)) {
				return true
			}
		}
		return false
	}
	if d, ok := run.Decoder.(op.JSONDecoder); ok && len(strings.TrimSpace(string(d.Body))) > 0 {
		var in opsrender.RunIn
		if json.Unmarshal(d.Body, &in) != nil {
			return true
		}
		return in.Check || in.Report || in.Trend || in.DryRun
	}
	return false
}

// fixDryRunFlag is lore fix's --dry-run.
const fixDryRunFlag = "dry-run"

// dryRun reports whether run is a dry run of any command (`--dry-run` on
// the command line, "dry_run": true in a REST body; lore fix as
// fixDryRun): it changes nothing, not even the clone's .git/info/exclude
// (docs bug B5: `lore migrate run --dry-run` wrote it).
func dryRun(run *Run) bool {
	if run.Entry == nil {
		return false
	}
	return nextReads(run) || dryRunFlag(run)
}

// dryRunFlag reports whether run carries --dry-run itself (CLI flag or REST
// dry_run; lore fix's through fixDryRun): the Run.DryRun every writing hook
// honours (Run.WritesNothing). Unlike dryRun it leaves out a plain
// `lore task next`, which is a read, not a dry run, and still runs the
// merged check and pin refresh it always ran (devco:D-708).
func dryRunFlag(run *Run) bool {
	if run.Entry == nil {
		return false
	}
	if fixDryRun(run) {
		return true
	}
	if run.Cmd != nil {
		if f, err := run.Cmd.Flags().GetBool(fixDryRunFlag); err == nil {
			return f
		}
		return slices.Contains(run.Args, "--"+fixDryRunFlag)
	}
	if d, ok := run.Decoder.(op.JSONDecoder); ok && len(strings.TrimSpace(string(d.Body))) > 0 {
		var in struct {
			DryRun bool `json:"dry_run"`
		}
		return json.Unmarshal(d.Body, &in) == nil && in.DryRun
	}
	return false
}

// nextClaimFlag is task next's --claim (opscoord.NextIn.Claim).
const nextClaimFlag = "claim"

// nextReads reports whether run is a `lore task next` without --claim
// (devco:D-426): it only shows the next task, so the host runs it as the
// dry run it is (a read's live session and wiring, nothing written in
// .git). An input it cannot read is a read, the side that changes less.
func nextReads(run *Run) bool {
	if run.Entry.Spec().Name != opscoord.OpTaskNext {
		return false
	}
	if run.Cmd != nil {
		if f, err := run.Cmd.Flags().GetBool(nextClaimFlag); err == nil {
			return !f
		}
		return !slices.Contains(run.Args, "--"+nextClaimFlag)
	}
	if d, ok := run.Decoder.(op.JSONDecoder); ok && len(strings.TrimSpace(string(d.Body))) > 0 {
		var in opscoord.NextIn
		return json.Unmarshal(d.Body, &in) != nil || !in.Claim
	}
	return true
}

// fixDryRun reports whether run is `lore fix --dry-run` (CLI flag or REST
// body); an input it cannot read is a dry run, the side that changes less.
func fixDryRun(run *Run) bool {
	return fixBoolFlag(run, fixDryRunFlag, func(in opsfix.RunIn) bool { return in.DryRun }, true)
}

// fixMigrateFlag is lore fix's --migrate (opsfix.RunIn.Migrate).
const fixMigrateFlag = "migrate"

// fixMigrate reports whether run is `lore fix --migrate` (D15); an input it
// cannot read is not (the side that changes less).
func fixMigrate(run *Run) bool {
	return fixBoolFlag(run, fixMigrateFlag, func(in opsfix.RunIn) bool { return in.Migrate }, false)
}

// fixTrackedHooks reports whether run is `lore fix --tracked-hooks`, the
// explicit yes to write lore's blocks into a hooks folder committed with
// the repo (D-501); an input it cannot read is not.
func fixTrackedHooks(run *Run) bool {
	return fixBoolFlag(run, fixTrackedHooksFlag, func(in opsfix.RunIn) bool { return in.TrackedHooks }, false)
}

// pinHooksRun reports whether run is lore fix, doctor or sync with
// --pin-hooks (CLI flag or REST body, devco D-795); an input it cannot
// read is not (the side that pins nothing).
func pinHooksRun(run *Run) bool {
	switch run.Entry.Spec().Name {
	case opsfix.OpRun, opsdoctor.OpRun, opssync.OpRun:
	default:
		return false
	}
	if run.Cmd != nil {
		if f, err := run.Cmd.Flags().GetBool(pinHooksFlag); err == nil {
			return f
		}
		return slices.Contains(run.Args, "--"+pinHooksFlag)
	}
	if d, ok := run.Decoder.(op.JSONDecoder); ok && len(strings.TrimSpace(string(d.Body))) > 0 {
		var in struct {
			PinHooks bool `json:"pin_hooks"`
		}
		return json.Unmarshal(d.Body, &in) == nil && in.PinHooks
	}
	return false
}

// repairFlag is the flag of lore sync that repairs each store clone first.
const repairFlag = "repair"

// repairRun reports whether run is lore sync with --repair (CLI flag or
// REST body, devco:D-1056); an input it cannot read is not (the side that
// rewrites nothing). gitbackend.WithRepair then rides its context.
func repairRun(run *Run) bool {
	if run.Entry == nil || run.Entry.Spec().Name != opssync.OpRun {
		return false
	}
	if run.Cmd != nil {
		if f, err := run.Cmd.Flags().GetBool(repairFlag); err == nil {
			return f
		}
		return slices.Contains(run.Args, "--"+repairFlag)
	}
	if d, ok := run.Decoder.(op.JSONDecoder); ok && len(strings.TrimSpace(string(d.Body))) > 0 {
		var in opssync.RunIn
		return json.Unmarshal(d.Body, &in) == nil && in.Repair
	}
	return false
}

// Flags of lore sync that settle the hand changes the pick-up holds.
const (
	acceptHandFlag = "accept-hand"
	dropHandFlag   = "drop-hand"
)

// handAskRun reads what a lore sync run asked for the held hand changes
// (CLI flags or REST body, devco:D-1062); ok false: run is not lore sync.
// An input it cannot read asks for neither (the side that adopts and
// drops nothing). wire.WithHandAsk then rides the run's context.
func handAskRun(run *Run) (accept, drop, ok bool) {
	if run.Entry == nil || run.Entry.Spec().Name != opssync.OpRun {
		return false, false, false
	}
	if run.Cmd != nil {
		flag := func(name string) bool {
			if f, err := run.Cmd.Flags().GetBool(name); err == nil {
				return f
			}
			return slices.Contains(run.Args, "--"+name)
		}
		return flag(acceptHandFlag), flag(dropHandFlag), true
	}
	if d, isJSON := run.Decoder.(op.JSONDecoder); isJSON && len(strings.TrimSpace(string(d.Body))) > 0 {
		var in opssync.RunIn
		if json.Unmarshal(d.Body, &in) == nil {
			return in.AcceptHand, in.DropHand, true
		}
	}
	return false, false, true
}

// fixBoolFlag reads one boolean flag of a lore fix run from the command
// line or the REST body; unreadable answers onBad.
func fixBoolFlag(run *Run, flag string, field func(opsfix.RunIn) bool, onBad bool) bool {
	if run.Entry.Spec().Name != opsfix.OpRun {
		return false
	}
	if run.Cmd != nil {
		if f, err := run.Cmd.Flags().GetBool(flag); err == nil {
			return f
		}
		// the bare-noun shortcut's command may not carry the flag: the
		// command line says it
		return slices.Contains(run.Args, "--"+flag)
	}
	if d, ok := run.Decoder.(op.JSONDecoder); ok && len(strings.TrimSpace(string(d.Body))) > 0 {
		var in opsfix.RunIn
		if json.Unmarshal(d.Body, &in) != nil {
			return onBad
		}
		return field(in)
	}
	return false
}

// readSpec reports whether an operation only reads: read permission and
// read access (list, show, search, status, whoami, …). AccessRead alone is
// not a read: render, the store and setup commands write files or stores
// outside the engine and carry write permission. `lore sync` is the one
// read-permission command that is an explicit action on the repo's git
// state (it wires the clone after its pass, as v0.1.17 did), so it is not
// a read here.
func readSpec(s op.Spec) bool {
	return s.Permission == op.PermRead && s.Access == op.AccessRead && s.Name != opssync.OpRun
}

// setUpOps are the explicit setup and sync commands that may set a store
// clone up for plain git when they open it (owner bug 6: a read never
// does; a write does on its first commit to the clone, handgit.go).
var setUpOps = map[string]bool{
	opssync.OpRun:          true,
	opsrepoinit.OpRepoInit: true,
	opsstores.OpInit:       true,
	opsstores.OpAdd:        true,
	opsstores.OpUse:        true,
	opsstores.OpFolderAdd:  true,
}

// setUpRun reports whether run is an explicit setup or sync (setUpOps, or
// `lore doctor --fix`): gitbackend.WithGitSetUp then rides its context.
func setUpRun(run *Run) bool {
	if run.Entry == nil {
		return false
	}
	if useDefaultRun(run) {
		return false
	}
	return setUpOps[run.Entry.Spec().Name] || runWireMode(run) == wireInstall
}

// useDefaultRun reports whether run is `lore store use --default <store>`:
// it goes back to lore's own clone and only drops a record, so it sets no
// clone up. Every store it opens on the way (the caller lookup opens them
// all) still includes the person's own clone it is leaving, which must be
// left as it is (docs bug B4: identity, merge driver, hook and attributes
// were written into it).
func useDefaultRun(run *Run) bool {
	if run.Entry.Spec().Name != opsstores.OpUse {
		return false
	}
	if run.Cmd != nil {
		if f, err := run.Cmd.Flags().GetString(useDefaultFlag); err == nil {
			return strings.TrimSpace(f) != ""
		}
		return slices.ContainsFunc(run.Args, func(a string) bool {
			return a == "--"+useDefaultFlag || strings.HasPrefix(a, "--"+useDefaultFlag+"=")
		})
	}
	if d, ok := run.Decoder.(op.JSONDecoder); ok && len(strings.TrimSpace(string(d.Body))) > 0 {
		var in opsstores.UseIn
		return json.Unmarshal(d.Body, &in) == nil && strings.TrimSpace(in.Default) != ""
	}
	return false
}

// useDefaultFlag is store use's --default flag (opsstores.UseIn.Default).
const useDefaultFlag = "default"

// runCommandName is the name of the command run is, as the person typed
// it ("lore member list"): the CLI command's path, else the operation's
// CLI spelling (a REST call).
func runCommandName(run *Run) string {
	if run.Cmd != nil {
		// `lore sync` runs the sync.run operation: name it as typed most
		// often, without the "run" verb
		return strings.TrimSuffix(run.Cmd.CommandPath(), " run")
	}
	if run.Entry == nil {
		return ""
	}
	return wire.OpCommandName(run.Entry.Spec().Name)
}

// readRun reports whether run is a read (runWireMode wireRead): it never
// writes a tracked file of the work tree (wireRead, GitignoreHook).
func readRun(run *Run) bool {
	return run.Entry != nil && runWireMode(run) == wireRead
}

// liveStill reports whether run's live session leaves the clone's .git as
// it is (no live lock, fetch or integrate; live_still.go): a still run
// (stillRun), or a roster command that writes only the org store
// (storeOnlyOps), which reads the repo's live rows as they are and so
// never waits on a task import in the same clone (T-13: 6-7 s idle, 33 s
// and an E_STORE_LOCKED line behind an import).
func liveStill(run *Run) bool {
	return stillRun(run) || (run.Entry != nil && storeOnly(run.Entry.Spec().Name))
}

// around is LiveHook's Around (see the file comment).
func (h *liveHost) around(ctx context.Context, run *Run, next Next) (op.Result, error) {
	spec := run.Entry.Spec()
	if leakExemptOps[noun(spec.Name)] {
		ctx = context.WithValue(ctx, leakExemptKey{}, true)
	}
	if liveDisabled() || skipLiveRun(run) {
		if liveDisabled() && !skipLiveRun(run) {
			h.wireWithoutLive(ctx, run) // devco D-224: rows are branch files git merges
		}
		return h.guardSetup(ctx, run, next) // the setup noun skips the live session (liveSkip)
	}
	r := &liveRun{h: h, sessions: map[string]*liveSession{}, agent: run.Caller.Agent != "", read: readRun(run) || dryRun(run), asked: pushAsked[spec.Name], doctor: spec.Name == opsdoctor.OpRun, still: liveStill(run), ci: ciRun(run)}
	if fetchAlways[spec.Name] {
		r.kind = live.FetchAlways
	}
	if r.still {
		stillGit(run)
	}
	if !r.read {
		// A write fetches when the fetch is due (orgconf.WriteFetchTTL, M-4):
		// its refusals (a teammate's claim, gate, closed tasklist, newer
		// edit, roster change) must see the remote (devco D-233).
		ctx = wire.WithWriteFetch(ctx)
		gitleaks.Warm() // the write's secret scan rules load while it queues for the live lock (D-159)
	}
	ctx = withRun(ctx, r)
	if fixTrackedHooks(run) {
		ctx = withTrackedHooksYes(ctx) // D-501: the one explicit yes to a tracked hooks folder
	}
	if pinHooksRun(run) {
		ctx = withPinHooks(ctx) // D-795: the one explicit ask to pin the hooks to this build
	}
	defer r.finish(ctx)
	root := liveProjectRoot(h.cfg.WorkDir)
	if (r.read || spec.Name == opssync.OpRun) && !r.still && h.cfg.StoreFetches != nil {
		// the stores' fetches overlap the repo's and the org lookup's
		// (storefetch_early.go, devco:D-1029); none outlives the run.
		// devco:D-1149 (bug hunt H-410): lore sync too, so each store's
		// sync takes the org lookup's fetch of its clone (one round trip
		// per store, not two): without the set the lookup's fetch was
		// recorded nowhere and every org store was fetched twice
		var wait func()
		if spec.Name == opssync.OpRun {
			ctx = wire.WithSyncFetches(ctx) // every store clone at once, due or not
		}
		ctx, wait = h.cfg.StoreFetches(ctx, root, h.clock().Now())
		defer wait()
	}
	wired := false
	if root != "" {
		top, _ := livePlace(root)
		if s := r.session(ctx, top); s != nil {
			if !leavesWorkRepo(spec.Name) { // repoleave.go: a store-only command leaves the repo's git alone
				s.ensureGitWiring(ctx, root, runWireMode(run)) // merge driver, attributes, hook blocks (gitwire.go)
			}
			wired = true
			if err := h.refuse(ctx, s, spec); err != nil {
				return op.Result{}, err
			}
		}
	}
	res, err := next(ctx)
	if !wired && err == nil {
		h.installClientGuard(ctx, spec.Name) // clientguard.go: a linked client repo with no .lore/ (J-11)
	}
	if !wired {
		h.clientGuardPasteOnDoctor(ctx, spec.Name) // trackedhooks.go: its committed hooks folder takes pasted lines (D-732)
	}
	if !wired && err == nil && !leavesWorkRepo(spec.Name) {
		// The operation made the project (repo.init from the setup page or
		// `lore repo init`): wire the clone now, as `lore init` does through
		// Live.Prime, so .gitattributes exists before the first commit.
		// Nothing else opens a repo with no .lore/ before the op any more
		// (wire/doctor_nocreate.go, ReadOnlyNotice reads git only). Only a
		// project that now holds lore data counts: a .lore/ holding just
		// state (an audit line, a lock) left in a linked client repo is not
		// a project, and wiring there put hooks and merge drivers into the
		// client's clone (F-14).
		if root := liveProjectRoot(h.cfg.WorkDir); root != "" && wire.HoldsLoreData(root) {
			top, _ := livePlace(root)
			if s := r.session(ctx, top); s != nil {
				s.ensureGitWiring(ctx, root, wireInstall)
			}
		}
	}
	if staleRowsAnswer(run.Entry, err, r.storeWrites) && r.refetch(ctx) {
		// The answer came from rows older than the remote's: run the
		// operation once more on fresh rows. Nothing was written (see
		// staleRowsAnswer), so the second run answers with what the fresh
		// rows give.
		res, err = next(ctx)
	}
	if err != nil {
		// A refused operation (after any rerun) writes nothing more:
		// supporting rows held for its writes (the caller's first actor
		// row, FLAG6 companions) that no written row carried are dropped,
		// not flushed at finish, so a refusal never leaves an actor row
		// file behind.
		r.dropHeld()
	}
	return res, err
}

// refetchNouns are the nouns whose operations on one id refetch on
// E_NOT_FOUND: task (with its sub-nouns task.checklist, task.time,
// task.recur, ...) and gate, whose id is a task id.
var refetchNouns = map[string]bool{opstask.Noun: true, opscoord.NounGate: true}

// idArg is the input field of an operation's id positional.
const idArg = "id"

// refetchesOnNotFound reports whether e is an operation on one task id: its
// noun is in refetchNouns and its first positional input is named id. The
// rule is read from the registry entry, not from a list of names, so a new
// task-id operation is covered without anyone adding it
// (TestTaskIDOpsRefetchOnNotFound walks the registry; B-ERRS2-4).
func refetchesOnNotFound(e op.Entry) bool {
	if !refetchNouns[noun(e.Spec().Name)] {
		return false
	}
	for _, f := range e.InputFields() {
		if f.Arg == 0 {
			return f.Name == idArg
		}
	}
	return false
}

// staleRowsAnswer reports whether err may only reflect live rows older
// than the remote's, so a run that did not fetch should refetch and run
// the operation again (B-ERRS2-1 .. B-ERRS2-4):
//   - E_LOST_CLAIM: a claim fence is explained from the task row
//     (E_CANCELLED for a task a person cancelled meanwhile, E_REASSIGNED,
//     TEAM F7 §7.4); a fenced op wrote nothing (the signals decision
//     refused before any write), so the rerun gives the fresh row's code
//     (or E_LOST_CLAIM again after a revoke);
//   - E_NOT_FOUND of an operation on one task id (refetchesOnNotFound)
//     that asked the store for no write (storeWrites 0): a task a teammate
//     added after this clone's last fetch is not in the local rows yet.
//     The coordination ops' signals writes do not go through the store;
//     each of them looks its task up before writing the signals ref
//     (B-ERRS2-2), as task done/cancel's held close does (B-ERRS2-3).
func staleRowsAnswer(e op.Entry, err error, storeWrites int) bool {
	if errs.Has(err, errs.LostClaim) {
		return true
	}
	return storeWrites == 0 && refetchesOnNotFound(e) && errs.Has(err, errs.NotFound)
}

// refuse is the pre-run part of v0.1.17 livePreRun: the offline note, and
// for a write the version-floor refusal (a stopped live ref refuses only
// live writes, in the live backend).
func (h *liveHost) refuse(ctx context.Context, s *liveSession, spec op.Spec) error {
	if s.fetchErr != nil {
		if age := s.fetchAge(); age != "" {
			if gitbackend.NoClone(ctx) {
				// `lore fix --dry-run` fetches nothing on purpose: not offline (B4-14)
				h.line(liveLogPrefix + "dry run: using live rows as fetched " + age + " ago (a real run fetches first)")
			} else {
				line := liveLogPrefix + s.fetchFault() + ": using live rows as fetched " + age + " ago"
				if s.fetchMissing() {
					// G-18: the address answers "no repository": the repo
					// most likely moved; say how to follow it
					line += movedRemoteHint(s.ref.RemoteName, s.remoteURL)
				}
				h.line(line)
			}
		}
	}
	if spec.Access != op.AccessWrite || opslive.IsOp(spec.Name) {
		return nil // reads, and `lore live …` (restore is the repair), always run
	}
	// A stopped live ref (s.blocked: the remote's live ref deleted, a new
	// repository at the same url, or the ref replaced by other history) is
	// no refusal here: only live writes stop, in the live backend, before
	// any row of their batch is written (#136 devco D-913; H-387 devco
	// D-1125: a rewritten ref used to stop every write, `--to me` and
	// `--to <store>` included). Rows bound for a store or the branch never
	// touch the live ref, so they go on.
	if err := s.ref.CheckFloor(ctx, h.cfg.Version); errors.Is(err, live.ErrBelowFloor) {
		return errs.Wrap(errs.OldLore, "this lore is too old to write live rows here (read-only)", err).
			WithHint("run `lore upgrade`; reading still works")
	}
	return nil
}

// movedRemoteHint is the "the repo moved" step of a live fetch that found
// no repository at the remote. A hosted remote also needs lore repo
// set-url (the repo's recorded address follows the move); a path on this
// machine is no recorded address, so git remote set-url is the whole move
// (O-13: lore repo set-url was named for one, and refused it).
func movedRemoteHint(remote, url string) string {
	if repourl.IsLocalRemote(url) {
		return "; if the repo moved: git remote set-url " + remote + " <new-path>, then lore sync"
	}
	return "; if the repo moved: git remote set-url " + remote + " <new-url>, then lore repo set-url --url <new-url>"
}
