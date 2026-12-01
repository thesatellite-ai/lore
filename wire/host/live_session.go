package host

// live_session.go — one repository's live ref for one operation
// (LORE_TEAM_SPEC F2, F3, F8; ported from saas/cmd/cli live_wire.go).
//
// Flow of one run (LiveHook.Around):
//
//	prepare ── live lock (L) ── tracking refspec ── fetch when due (F3)
//	        └─ integrate the tracking ref into refs/lore/live
//	operation ── liveBackend writes live rows to the local ref (F2 1-5)
//	finish ── flush held companions ── push (F2 step 6) ── "(live, …)" line
//	       └─ automatic compaction (F8) ── release the lock

import (
	"context"
	crand "crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/adapters/fsreason"
	"github.com/thesatellite-ai/lore/adapters/gitcommit"
	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/adapters/gitremote"
	"github.com/thesatellite-ai/lore/adapters/live"
	"github.com/thesatellite-ai/lore/logic/clock"
	"github.com/thesatellite-ai/lore/logic/gitfault"
	"github.com/thesatellite-ai/lore/logic/orgconf"
	"github.com/thesatellite-ai/lore/logic/repourl"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
)

// Environment switches of live rows (§1 "Environment variables").
// ds:def id=sync-env-pe9vvf3f owner=@khanakia stability=stable desc="LORE_LIVE, LORE_SYNC, LORE_SYNC_GIT, LORE_LIVE_AUTOPUSH, LORE_LIVE_REMOTE, LORE_SYNC_QUIET"
const (
	// EnvLive = "0" turns live rows off: every row stays in .lore/data.
	EnvLive = "LORE_LIVE"
	// EnvSync = "0" turns live rows off (as EnvLive does) and keeps the
	// workflow pin where it is (NeedsPinRefresh). It no longer means
	// "cache only" as in v0.1.17: the row files are the store since 0.1.18,
	// so every write still lands in .lore/data (BUGFIX-05). Git wiring is
	// EnvSyncGit's switch, not this one.
	EnvSync = "LORE_SYNC"
	// EnvSyncGit = "0" keeps lore from touching git config (refspec).
	EnvSyncGit = "LORE_SYNC_GIT"
	// EnvLiveAutopush = "0" keeps lore off the network on its own.
	EnvLiveAutopush = "LORE_LIVE_AUTOPUSH"
	// EnvLiveRemote points refs/lore/* at another remote.
	EnvLiveRemote = "LORE_LIVE_REMOTE"
	// EnvSyncQuiet = "1" hides the one-time `lore sync:` notices of the git
	// wiring (configured git, re-included .gitignore rule), as in v0.1.17
	// (sync_wire.go reportGitWiring). README, docs/reference/environment.md
	// and docs/sync/how-notes-travel-with-git.md promise it; warnings and
	// errors (git still ignores row files, a wiring failure) always print.
	EnvSyncQuiet = "LORE_SYNC_QUIET"
	envOff       = "0"
)

// Live state and log constants (v0.1.17 live_wire.go).
const (
	liveStateDirName = "lore"
	liveLogPrefix    = "lore live: "
	liveNoteRefused  = "live-refused"
	// liveNoteSaid holds the last "(live, not pushed yet …)" line printed,
	// so the same line is said once, not on every command and every git
	// hook while it stays true (B3-13); a new write changes the count and
	// so the line, a delivered push removes it.
	liveNoteSaid = "live-waiting-said"
	// liveNoteAutopush holds which live.autopush line this repo was last
	// told (liveAutopushOn or liveAutopushOff), so each is said once per
	// repo, and again only after the person flips the setting.
	liveNoteAutopush = "live-autopush-said"
	// liveNoteFault holds why the last push did not reach the remote when
	// waiting cannot fix it (no repository at the address, credentials
	// refused): `lore live doctor` and `lore doctor` warn with it (B3-14).
	liveNoteFault         = "live-remote-fault"
	liveNoteMode          = 0o600
	updatedAtKey          = "updated_at"
	defaultBranchFallback = "main"
	liveBackoffBase       = 40 * time.Millisecond
	liveBackoffJitter     = 80 * time.Millisecond
)

// liveSignatureFallback signs live commits when git has no identity.
var liveSignatureFallback = gitref.Signature{Name: "lore", Email: "lore@localhost"}

// liveDisabled reports LORE_LIVE=0 or LORE_SYNC=0 (rows then stay in
// .lore/data; nothing is read from or written to the live ref).
func liveDisabled() bool {
	return os.Getenv(EnvLive) == envOff || os.Getenv(EnvSync) == envOff
}

// liveSession is one repository's live state for one run.
type liveSession struct {
	h        *liveHost
	top      string
	repo     *gitref.Repo
	ref      *live.Ref
	cfg      liveSettings
	clk      clock.Clock
	stateDir string
	// autopush: live.autopush on (and LORE_LIVE_AUTOPUSH not "0"): each
	// write pushes at once. It gates pushes only (D18 amended): reads and
	// writes still fetch teammates' rows when the fetch is due (a write at
	// orgconf.WriteFetchTTL, devco D-233).
	autopush bool
	// offline: LORE_LIVE_AUTOPUSH=0 keeps lore off the network on its own,
	// fetches included (only `lore sync` reaches the remote).
	offline bool
	kind    live.FetchKind
	// agent: an agent runs the operation (D8: never named in a live hlc).
	agent bool
	// read: the command is a read (liveRun.read): it writes no git config.
	read bool
	// readUnlocked: a read let the live lock go after prepare (its fetch
	// and integration); relock takes it back for a refetch or a write.
	readUnlocked bool
	// asked: the command is a push the person asked for (liveRun.asked):
	// it pushes waiting live writes even with live.autopush off.
	asked bool
	// landLive: this sync's landing pass carries the waiting live writes in
	// its own push (canCarryLive, live.LandRequest.Live; devco L-12-land).
	landLive bool
	// landAnswer is a client repo's answer to the landing question
	// (landTarget), nil until asked: one question per session.
	landAnswer *bool
	// still: the run leaves .git as it was (liveRun.still): prepare takes
	// no lock, fetches and integrates nothing; finish writes nothing.
	still bool
	// ci: a CI-form run (liveRun.ci): readWiring says no wiring note.
	ci bool
	// fetchErr is the last fetch failure (offline).
	fetchErr error
	// netCause is the last unanswered push's cause ("" when none): the
	// remote and git's reason, for sync's report (devco L-10).
	netCause string
	// remoteURL is remote.<RemoteName>.url as configured ("" without a
	// remote); shown masked (repourl.Mask) in the not-pushed lines.
	remoteURL string
	// syncReport: `lore sync` prints its own line for writes that did not
	// go out (syncLiveWaiting), so push records the waiting line as said
	// without printing it.
	syncReport bool
	// waitWhy is the reason of the last push that left writes waiting
	// ("" none): offline, or the remote's fault (gitfault).
	waitWhy string
	// branchRefused is set by the pre-push hook when the person's branch
	// push may not go through: git sends no branch because it refused it
	// (non-fast-forward), or the branch is no fast-forward as far as this
	// clone can tell (remote tip unknown here: "fetch first"; or a forced
	// push). The live ref waits too, with this line (devco:Q-10).
	branchRefused string
	// neverPushed is liveNeverPushedLine for this remote, held until the
	// run's push: said only when the live rows did stay on this clone (a
	// push that then sent them says that instead, devco:Q-10).
	neverPushed string
	// undelivered is the local live ref commit a push of this run could
	// not deliver (offline, refused, a remote fault); "" when none. A
	// later push of the same commit in the run (sync's own, then finish)
	// would only reach the same answer again, a slow network round trip
	// each on a real remote, so push skips it.
	undelivered string
	// refusedDetail is the remote's own words when it refused the last
	// push of this run ("" otherwise), for sync's line.
	refusedDetail string
	// fetched: this run fetched the remote successfully (refetch).
	fetched bool
	// blocked is set when the remote live ref was rewritten: no writes.
	blocked  error
	prepared bool
	finished bool
	// wrote counts rows this run committed to the local live ref.
	wrote int
	notes []live.MergeNote
	lock  *liveLock
	// cache is the read cache repo runs git through (nil when the session
	// was built without one); prepare invalidates it once the lock is held.
	cache *gitref.ReadCache
	// companions are new supporting rows held until a content row of the
	// run carries them (FLAG6); companionInner writes any left over.
	companions     map[live.RowKey]store.Change
	companionInner store.Backend
	// targets caches refTargets (F-MOVE-2b): the tables a carried
	// companion may belong to.
	targets map[row.Table]bool
	// atomicMark is the local live ref before a coordination write put its
	// rows there for the atomic signals push (live_stage.go); atomicOpen
	// while that push is not confirmed.
	atomicMark string
	atomicOpen bool
	// listings holds dataPaths' parsed tree listings by commit id and
	// folder: immutable, so they live as long as the session.
	listings map[string]map[string]string
	// decoded holds the live folders' rows decoded from the last live ref
	// commit read (liveFiles), so a run that Gets thousands of rows decodes
	// the tree once per commit, not once per Get.
	decoded liveDecoded
	// prefetch is a read's live lock and fetch started before the org's
	// live settings were known (openLiveSession early); prepare takes it.
	prefetch *livePrefetch
}

// openLiveSession opens the live session of the repository at top.
//
// early (a read's session, liveRun.session) starts the read's live lock
// and fetch at once, before the org's live settings are resolved
// (livePrefetch, devco:D-1026): resolving them can fetch the org store
// clone (its link index), so the two network round trips of a session's
// first read overlap instead of adding up.
func openLiveSession(ctx context.Context, h *liveHost, repo *gitref.Repo, top string, kind live.FetchKind, early bool) (*liveSession, error) {
	out, err := repo.Run(ctx, gitref.Invocation{Args: []string{"rev-parse", "--path-format=absolute", "--git-common-dir"}})
	if err != nil {
		return nil, fmt.Errorf("locate .git: %w", err)
	}
	cfg := loadLiveSettings(h.cfg.Home)
	s := &liveSession{
		h: h, top: top, repo: repo, cfg: cfg, clk: h.clock(), kind: kind,
		stateDir: filepath.Join(strings.TrimSpace(string(out)), liveStateDirName),
		offline:  os.Getenv(EnvLiveAutopush) == envOff,
	}
	remote, remoteName := s.liveRemote(ctx)
	sig, ok := repo.GitIdentity(ctx)
	if !ok {
		sig = h.loreSignature(ctx)
	}
	s.ref = s.newRef(remote, remoteName, sig)
	if early {
		s.prefetch = startLivePrefetch(ctx, s)
	}
	if h.cfg.OrgLive != nil {
		s.cfg.override(h.cfg.OrgLive(ctx)) // P3-MODEB-2: the repo's org entry wins per key
		if s.liveRemoteName() != remoteName {
			// the org names another remote: a new ref (the early fetch kept
			// the first one, and prepare does not take its fetch)
			remote, remoteName = s.liveRemote(ctx)
			s.ref = s.newRef(remote, remoteName, sig)
		}
	}
	s.autopush = s.cfg.Autopush && os.Getenv(EnvLiveAutopush) != envOff
	if h.cfg.OrgFloor != nil {
		s.ref.Floor = h.cfg.OrgFloor(ctx) // devco:D-735
	}
	return s, nil
}

// liveRemote is the remote s.cfg names (or LORE_LIVE_REMOTE) and its name;
// a nil remote when the repo has none by that name. It sets s.remoteURL.
func (s *liveSession) liveRemote(ctx context.Context) (gitremote.Remote, string) {
	remoteName := s.liveRemoteName()
	s.remoteURL = ""
	u, err := s.repo.Run(ctx, gitref.Invocation{Args: []string{"config", "--get", "remote." + remoteName + ".url"}})
	if err != nil {
		return nil, remoteName
	}
	s.remoteURL = strings.TrimSpace(string(u))
	return &gitremote.Git{Repo: s.repo, Name: remoteName}, remoteName
}

// liveRemoteName is the live remote's name: LORE_LIVE_REMOTE, else the
// settings' live.remote.
func (s *liveSession) liveRemoteName() string {
	if v := os.Getenv(EnvLiveRemote); v != "" {
		return v
	}
	return s.cfg.Remote
}

// newRef is the session's live ref on remote (named remoteName), signed
// by sig.
func (s *liveSession) newRef(remote gitremote.Remote, remoteName string, sig gitref.Signature) *live.Ref {
	return &live.Ref{
		Repo: s.repo, Name: live.RefLive, Remote: remote, RemoteName: remoteName, RemoteURL: s.remoteURL,
		StateDir: s.stateDir, Clock: s.clk, Signature: sig,
		IgnoreKeys: []string{updatedAtKey}, PushRetries: s.cfg.PushRetries, Backoff: liveBackoff,
	}
}

// loreSignature signs live commits when git has no identity (FLAG4): the
// lore identity from LiveConfig.Signer, else liveSignatureFallback (no
// Signer, an unresolved identity, an agent's signature, or a name/e-mail
// git would refuse or mis-parse in an author line).
func (h *liveHost) loreSignature(ctx context.Context) gitref.Signature {
	if h.cfg.Signer == nil {
		return liveSignatureFallback
	}
	name, email, ok := h.cfg.Signer(ctx)
	name, email = strings.TrimSpace(name), strings.TrimSpace(email)
	if !ok || name == "" || email == "" || strings.ContainsAny(name+email, "\n\r<>") || gitcommit.IsAgentSignature(name, email) {
		return liveSignatureFallback // devco:D-983: never an agent's
	}
	return gitref.Signature{Name: name, Email: email}
}

// liveBackoff is the pause before push retry n: base × n plus jitter, so
// two writers that lost to each other do not collide again in lock-step.
func liveBackoff(n int) time.Duration {
	j, err := crand.Int(crand.Reader, big.NewInt(int64(liveBackoffJitter)))
	if err != nil {
		return time.Duration(n) * liveBackoffBase
	}
	return time.Duration(n)*liveBackoffBase + time.Duration(j.Int64())
}

// warn prints one live line on the host's stderr.
func (s *liveSession) warn(line string) { s.h.line(liveLogPrefix + line) }

// syncQuiet reports LORE_SYNC_QUIET=1 (exact value, like every switch).
func syncQuiet() bool { return os.Getenv(EnvSyncQuiet) == envOn }

// prepare runs F3 once per run: the live lock, the tracking refspec, a
// fetch when due and the integration of the tracking ref.
func (s *liveSession) prepare(ctx context.Context) {
	if s.prepared {
		return
	}
	s.prepared = true
	if s.still {
		return // live_still.go: the refs the clone has, as they are
	}
	early := s.takePrefetch()
	var l *liveLock
	var err error
	if early != nil {
		l, err = early.lock, early.lockErr
	} else {
		l, err = acquireLiveLock(ctx, s.stateDir)
	}
	if err != nil {
		s.warn(err.Error())
		return
	}
	s.lock = l
	if s.cache != nil {
		// Another process may have moved refs while we waited for the
		// lock; nothing read before it may be answered from the cache.
		s.cache.Invalidate()
	}
	if s.ref.Remote != nil && os.Getenv(EnvSyncGit) != envOff && !s.read {
		// a read writes no git config (owner bug 6): lore's own fetch
		// names its refspecs, the configured one only serves a plain
		// `git fetch`, so the next write or sync adds it
		if _, err = gitremote.EnsureTrackingRefspec(ctx, s.repo, s.ref.RemoteName); err != nil {
			s.warn("tracking refspec: " + err.Error())
		}
	}
	if early.fetchedFor(s.ref) {
		s.fetchDone(early.at, early.err) // the early fetch is this run's fetch (devco:D-1026)
	} else if now := s.clk.Now(); live.ShouldFetch(s.fetchInputs(now)) {
		s.fetch(ctx, now)
	}
	s.integrate(ctx)
	if s.read {
		// A read moves no ref after the fetch and the integration: it lets
		// the lock go now instead of after the whole command (its search,
		// its stores' fetches, its rendering), so the commands queued behind
		// it in a busy clone wait for a fetch, not for a read (devco:D-1043).
		// What it reads from here on is the live ref as integrated, or a
		// newer one a writer moved meanwhile: each is a whole commit.
		s.release()
		s.readUnlocked = true
	}
}

// relock takes the live lock again for a session that let it go after
// prepare (a read, readUnlocked) and now has to move a ref: a refetch, or
// a write a read run makes after all. A session that holds it, or never
// took it (still), is left as it is.
func (s *liveSession) relock(ctx context.Context) error {
	if s.lock != nil || !s.readUnlocked {
		return nil
	}
	l, err := acquireLiveLock(ctx, s.stateDir)
	if err != nil {
		return err
	}
	s.lock, s.readUnlocked = l, false
	if s.cache != nil {
		s.cache.Invalidate() // another process may have moved refs while it was free
	}
	return nil
}

// fetchInputs is the fetch decision's inputs at now: the session's TTL (a
// write's shorter one, M-4), stamps and kind.
func (s *liveSession) fetchInputs(now time.Time) live.FetchInputs {
	ttl := s.cfg.FetchTTL
	if !s.read {
		ttl = orgconf.ForWrite(ttl) // M-4: only reads reuse a fetch for the whole TTL
	}
	return live.FetchInputs{
		Now: now, LastFetch: live.FetchStamp(s.stateDir), TTL: ttl,
		Kind: s.kind, Autopush: !s.offline, HasRemote: s.ref.Remote != nil,
		LastFailure: live.FetchFailed(s.stateDir), Backoff: s.cfg.FetchTTL, // devco:U-6
	}
}

// liveNeverPushedLine is said when the remote (%s) has no live ref and
// this clone saw one on another remote url (A-6): nothing was deleted, the
// rows stay here, and no write is stopped.
const liveNeverPushedLine = "the remote %s has no live ref: never pushed here (this clone saw it on another remote url); your live rows stay on this clone's refs/lore/live and writes go on"

// integrate is F3 step 3: the tracking ref into the local live ref.
func (s *liveSession) integrate(ctx context.Context) {
	res, err := s.ref.Integrate(ctx)
	switch {
	case errors.Is(err, live.ErrRemoteRewritten):
		s.blocked = err
	case err != nil:
		s.warn("integrate: " + err.Error())
	case res.Action == live.IntegrateNeverPushed:
		s.neverPushed = fmt.Sprintf(liveNeverPushedLine, s.ref.RemoteName) // said by finish unless the push sends them
	default:
		s.notes = append(s.notes, res.Notes...)
	}
}

// fetch is F3 step 2: refs/lore/* and the default branch, then the stamp.
func (s *liveSession) fetch(ctx context.Context, now time.Time) {
	s.fetchDone(now, fetchLiveRefs(ctx, s.ref, s.defaultBranch(ctx)))
}

// fetchLiveRefs fetches ref's refs/lore/* and branch from its remote (all
// of refs/lore/* alone when the remote has no such branch yet).
func fetchLiveRefs(ctx context.Context, ref *live.Ref, branch string) error {
	err := ref.Fetch(ctx, branch)
	if errors.Is(err, gitremote.ErrRemoteRefMissing) {
		err = ref.Fetch(ctx) // a remote without the default branch yet
	}
	return err
}

// fetchDone records the fetch made at now with outcome err: the stamp, or
// the failure stamp of an unreached remote (the next commands back off).
func (s *liveSession) fetchDone(now time.Time, err error) {
	if err != nil {
		s.fetchErr = err
		if errors.Is(err, gitremote.ErrUnconfirmed) {
			// the remote was not reached (offline, a connect timeout): the
			// next commands back off for live.fetch_ttl instead of waiting
			// for the network again (devco:U-6)
			if werr := live.WriteFetchFailed(s.stateDir, now); werr != nil {
				s.warn(werr.Error())
			}
		}
		return
	}
	s.fetched = true
	if err := live.WriteFetchStamp(s.stateDir, now); err != nil {
		s.warn(err.Error())
	}
}

// refetch fetches and integrates once more for a run that did not fetch
// (the last fetch was younger than live.fetch_ttl, or LORE_LIVE_AUTOPUSH=0),
// and reports whether it did. A coordination op whose claim was fenced
// explains the fence from the task row (coord classify: E_CANCELLED for a
// task a person cancelled meanwhile, E_REASSIGNED), and one that did not
// find its task may name a task a teammate added since, so that row must be
// the remote's, not the one of the last command that fetched (TEAM F7,
// §7.4; staleRowsAnswer in live_hook.go, B-ERRS2-1).
// It fetches like a rejected push does (FetchAlways): the coordination op
// already reached the remote for the signals ref.
func (s *liveSession) refetch(ctx context.Context) bool {
	// a fetch of this run that failed is not tried again: offline, the
	// second try only waited for the network's timeout once more (devco:U-6)
	if (s.lock == nil && !s.readUnlocked) || s.fetched || s.fetchErr != nil || s.blocked != nil || s.ref.Remote == nil {
		return false
	}
	if s.readUnlocked {
		// a read let the lock go after prepare: it takes it back for the
		// fetch and the integration only (devco:D-1043)
		if err := s.relock(ctx); err != nil {
			s.warn(err.Error())
			return false
		}
		defer s.unlockRead()
	}
	s.fetch(ctx, s.clk.Now())
	if !s.fetched {
		return false
	}
	s.integrate(ctx)
	return true
}

// fetchAge is how old the last successful fetch is ("" when never).
func (s *liveSession) fetchAge() string {
	at := live.FetchStamp(s.stateDir)
	if at.IsZero() {
		return ""
	}
	return s.clk.Now().Sub(at).Round(time.Second).String()
}

// defaultBranch is config's default_branch, else <remote>/HEAD, else main.
func (s *liveSession) defaultBranch(ctx context.Context) string {
	return liveDefaultBranch(ctx, s.repo, s.cfg.DefaultBranch, s.ref.RemoteName)
}

// liveDefaultBranch is configured (config's default_branch) when set,
// else <remote>/HEAD, else main.
func liveDefaultBranch(ctx context.Context, repo *gitref.Repo, configured, remote string) string {
	if configured != "" {
		return configured
	}
	out, err := repo.Run(ctx, gitref.Invocation{Args: []string{"symbolic-ref", "--quiet", "--short", "refs/remotes/" + remote + "/HEAD"}})
	if err == nil {
		if b := strings.TrimPrefix(strings.TrimSpace(string(out)), remote+"/"); b != "" {
			return b
		}
	}
	return defaultBranchFallback
}

// finish ends the run's live work: held companions, the push and its
// status line, then automatic compaction; the lock is released last.
// Landing finished rows onto the default branch never happens here: it is
// `lore sync` / `lore land` (live_sync.go) or the person's own `git push`
// (the pre-push hook, live_ride.go), so the default branch never moves on
// the remote behind the person's back (owner rule U-2).
func (s *liveSession) finish(ctx context.Context) {
	defer s.release()
	if !s.prepared || s.finished || s.still {
		return
	}
	s.finished = true
	// A coordination write whose atomic push never succeeded leaves its
	// rows on the local ref: they were never fenced, so they never go out.
	if err := s.atomicReset(ctx); err != nil {
		s.warn("undo an unconfirmed coordination write: " + err.Error())
	}
	if err := s.flushCompanions(ctx); err != nil {
		s.warn("supporting rows (actors, metadata keys) were not written: " + err.Error())
	}
	if s.push(ctx) {
		s.autoCompact(ctx)
	}
	if s.neverPushed != "" {
		s.warn(s.neverPushed)
		s.neverPushed = ""
	}
}

// unlockRead lets a read's lock go again after relock (readUnlocked).
func (s *liveSession) unlockRead() {
	if s.read && s.lock != nil {
		s.release()
		s.readUnlocked = true
	}
}

// release drops the live lock.
func (s *liveSession) release() {
	if s.lock != nil {
		_ = s.lock.release() // the run is over; a failed unlock ends with the process
		s.lock = nil
	}
}

// push sends the local live ref when it is ahead (F2 step 6) and prints
// the run's status line. False: blocked, offline, autopush off, refused.
func (s *liveSession) push(ctx context.Context) bool {
	if s.blocked != nil {
		s.printNotes()
		return false
	}
	snap, err := s.ref.Snapshot(ctx)
	if err != nil {
		return false
	}
	if !snap.Ahead() {
		s.printNotes()
		s.clearWaitNotes()
		return true
	}
	// A read or a dry run never pushes (S-1, docs/sync/store-clones.md),
	// not even one that fetches like sync (sync status, live compact
	// --dry-run: FetchAlways): what waits goes out on `lore sync`, the next
	// write, or the person's git push.
	if s.read {
		s.waitWhy = "a read never pushes"
		return false
	}
	if s.branchRefused != "" {
		s.printNotes()
		s.waitWhy = s.branchRefused
		s.h.line(s.branchRefused) // the line carries its own "lore:" prefix
		s.neverPushed = ""        // one line says where the rows are
		return false
	}
	if !s.mayPushWaiting() {
		if s.wrote > 0 {
			s.sayAutopushOnce(liveAutopushOff)
		}
		s.waitWhy = "autopush is off"
		return false
	}
	if s.undelivered != "" && s.undelivered == snap.Local {
		return false // this run already tried this commit; waitWhy still says why
	}
	if why, held := s.leftHeld(ctx, snap); held {
		s.printNotes()
		s.waitWhy = why
		s.warn(why)
		return false
	}
	out, err := s.ref.Push(ctx)
	return s.pushed(snap, out, err)
}

// pushed reports a push of the live ref whose local tip was snap.Local
// (push, or the landing push that carried it: reportCarried) and whether
// it went out.
func (s *liveSession) pushed(snap live.Snapshot, out live.PushOutcome, err error) bool {
	s.notes = append(s.notes, out.Notes...)
	s.printNotes()
	if err != nil {
		if errors.Is(err, live.ErrRemoteRewritten) {
			s.blocked = err
		}
		s.warn("push: " + err.Error())
		return false
	}
	s.reportPush(out)
	if out.Status == live.PushOffline || out.Status == live.PushRefused {
		s.undelivered = snap.Local
	}
	return out.Pushed()
}

// canCarryLive reports whether lore sync's landing push may carry the
// waiting live writes (devco L-12-land): the same conditions under which
// push would send them now (a remote, not blocked, not a read, autopush or
// a push the person asked for, ahead, not held back, not already tried).
func (s *liveSession) canCarryLive(ctx context.Context) bool {
	if s.ref.Remote == nil || s.blocked != nil || s.read || !s.mayPushWaiting() {
		return false
	}
	snap, err := s.ref.Snapshot(ctx)
	if err != nil || !snap.Ahead() || (s.undelivered != "" && s.undelivered == snap.Local) {
		return false
	}
	_, held := s.leftHeld(ctx, snap)
	return !held
}

// reportCarried reports the live ref's outcome of a landing push that
// carried it (live.LandResult.Live) as push reports its own; local is the
// live ref's tip the landing pass started from.
func (s *liveSession) reportCarried(local string, out *live.PushOutcome) {
	if out == nil {
		return
	}
	s.pushed(live.Snapshot{Local: local}, *out, nil)
}

// leftHeld reports a push LiveConfig.PushHold keeps from running: the
// local live ref holds a commit made after the time the hold names (the
// caller was removed from the org). The commits stay on the local ref.
func (s *liveSession) leftHeld(ctx context.Context, snap live.Snapshot) (string, bool) {
	if s.h.cfg.PushHold == nil {
		return "", false
	}
	after, reason, ok := s.h.cfg.PushHold(ctx)
	if !ok {
		return "", false
	}
	args := []string{"log", "--format=%ct", snap.Local}
	if snap.Tracking != "" {
		args = append(args, "^"+snap.Tracking)
	}
	out, err := s.repo.Run(ctx, gitref.Invocation{Args: args})
	if err != nil {
		return reason + "; live writes kept on this machine (their dates could not be read)", true // fail closed
	}
	n := 0
	for _, line := range strings.Fields(string(out)) {
		if sec, perr := strconv.ParseInt(line, 10, 64); perr == nil && time.Unix(sec, 0).After(after) {
			n++
		}
	}
	if n == 0 {
		return "", false
	}
	return fmt.Sprintf("%s; %d live write commit(s) kept on this machine, not pushed to refs/lore/live", reason, n), true
}

// liveRefusedWhy is waitWhy after the remote refused refs/lore/live.
const liveRefusedWhy = "the remote refused refs/lore/live"

// reportPush is the run's "(live, …)" line (v0.1.17 text).
func (s *liveSession) reportPush(out live.PushOutcome) {
	switch out.Status {
	case live.PushNothing:
	case live.PushDone:
		where := livePushWhere(out) // no hidden network writes: the commit, the remote, the ref
		if s.wrote > 0 {
			s.warn("(live, pushed)" + where)
			if s.autopush && s.kind != live.FetchAlways {
				s.sayAutopushOnce(liveAutopushOn)
			}
		} else {
			s.warn("pushed waiting live writes" + where)
		}
		s.neverPushed = ""                   // they did not stay: the line above says where they went
		_ = s.writeNote(liveNoteRefused, "") // best effort: clears a stale doctor note
		s.clearWaitNotes()
	case live.PushNoRemote:
		if s.wrote > 0 {
			s.warn("(live, local: no remote)")
		}
	case live.PushOffline:
		s.reportOffline(out.Detail)
	case live.PushRefused:
		s.waitWhy = liveRefusedWhy
		s.refusedDetail = out.Detail
		// said once per state, as the offline line, and not during sync's
		// report (its own line says it, with the next step)
		s.sayOnce(fmt.Sprintf("(live, not pushed yet: %d waiting; the remote refused refs/lore/live: %s)", s.waiting(), out.Detail))
		_ = s.writeNote(liveNoteRefused, out.Detail) // best effort: feeds `lore live doctor` only
	case live.PushRetriesOut:
		s.warn(fmt.Sprintf(liveRacesLost, s.waiting(), out.Attempts))
	}
}

// reportOffline is the line for writes a push could not deliver, by why
// (gitfault reads git's stderr): no answer says what happens next; no
// repository at the address, or refused credentials, names the remote
// and the fix, and is kept for `lore doctor` (liveNoteFault). The line is
// said once per state (sayOnce), never on every read or git hook.
func (s *liveSession) reportOffline(stderr string) {
	where := s.remoteLabel()
	kind := gitfault.ClassifyAt(stderr, fsreason.GitPathState)
	var why string
	switch kind {
	case gitfault.Unreadable:
		why = gitfault.Summary(kind, where) + ": the address is right; check the folder's permissions (`ls -ld`); the writes wait here"
	case gitfault.Missing:
		why = gitfault.Summary(kind, where) + ": fix the address with `git remote set-url " + s.ref.RemoteName + " <url>`; the writes wait here"
	case gitfault.Denied:
		why = gitfault.Summary(kind, where) + ": check the key or token git uses for it; the writes wait here"
	default:
		why = "offline: the next lore command sends them once " + where + " answers, or run `lore sync`"
	}
	if kind == gitfault.Unreachable {
		s.waitWhy = "offline"
		s.netCause = s.causeOf("git push to", stderr)
		_ = s.writeNote(liveNoteFault, "") // best effort: a no-answer is not a fault to fix
	} else {
		s.waitWhy = gitfault.Summary(kind, where)
		_ = s.writeNote(liveNoteFault, gitfault.Describe(stderr, where, fsreason.GitPathState)) // best effort: feeds `lore doctor`
	}
	s.sayOnce(fmt.Sprintf("(live, not pushed yet: %d waiting; %s)", s.waiting(), why))
}

// fetchFault is why the run's fetch failed, for the "using live rows as
// fetched" line: "offline" when the remote did not answer, else what is
// wrong with it, naming it (B3-14: a deleted or mistyped remote is not
// "offline" forever).
func (s *liveSession) fetchFault() string {
	var te *gitremote.TransportError
	if !errors.As(s.fetchErr, &te) {
		return "offline"
	}
	if k := gitfault.ClassifyAt(te.Stderr, fsreason.GitPathState); k != gitfault.Unreachable {
		return gitfault.Summary(k, s.remoteLabel())
	}
	return "offline (" + s.causeOf("git fetch from", te.Stderr) + ")"
}

// fetchCause is the failed fetch's cause for sync's report: the step,
// the remote and git's reason ("" when the run's fetch did not fail).
func (s *liveSession) fetchCause() string {
	if s.fetchErr == nil {
		return ""
	}
	var te *gitremote.TransportError
	if !errors.As(s.fetchErr, &te) {
		return "git fetch from " + s.remoteLabel() + ": " + s.fetchErr.Error()
	}
	return s.causeOf("git fetch from", te.Stderr)
}

// causeOf is "<step> <remote>: <git's reason>" (devco L-10: "offline"
// alone named neither the remote nor the ssh error).
func (s *liveSession) causeOf(step, stderr string) string {
	why := gitfault.Reason(stderr)
	if why == "" {
		why = "no answer"
	}
	return step + " " + s.remoteLabel() + ": " + why
}

// fetchMissing reports whether the failed fetch's remote answered that
// there is no repository at its address (gitfault.Missing).
func (s *liveSession) fetchMissing() bool {
	var te *gitremote.TransportError
	return errors.As(s.fetchErr, &te) && gitfault.ClassifyAt(te.Stderr, fsreason.GitPathState) == gitfault.Missing
}

// remoteLabel names the live remote for a person: "origin (<url>)", the
// url with its credentials masked.
func (s *liveSession) remoteLabel() string {
	if s.remoteURL == "" {
		return s.ref.RemoteName
	}
	return s.ref.RemoteName + " (" + repourl.Mask(s.remoteURL) + ")"
}

// sayOnce prints line unless it is the line printed last (liveNoteSaid):
// a run that pushes twice (sync, then finish), the post-commit and
// pre-push hooks, and every read in between stay quiet while nothing
// changed. Under syncReport it only records the line.
func (s *liveSession) sayOnce(line string) {
	if s.noteText(liveNoteSaid) == line {
		return
	}
	if !s.syncReport {
		s.warn(line)
	}
	_ = s.writeNote(liveNoteSaid, line) // best effort: a lost note only repeats the line once
}

// clearWaitNotes forgets the said line and the remote fault once nothing
// waits: the next time writes wait, it is said again.
func (s *liveSession) clearWaitNotes() {
	s.waitWhy = ""
	_ = s.writeNote(liveNoteSaid, "")  // best effort, as sayOnce
	_ = s.writeNote(liveNoteFault, "") // best effort: clears a stale doctor note
}

// printNotes prints the merge decisions once.
func (s *liveSession) printNotes() {
	for _, n := range s.notes {
		s.warn(n.Describe())
	}
	s.notes = nil
}

// waiting counts pending live writes (display only).
func (s *liveSession) waiting() int {
	p, _ := s.ref.Pending() // an unreadable list still shows one waiting
	if len(p) == 0 {
		return 1
	}
	return len(p)
}

// writeNote writes (or clears, text "") a one-line machine note in
// .git/lore for `lore live doctor`.
func (s *liveSession) writeNote(name, text string) error {
	p := filepath.Join(s.stateDir, name)
	if text == "" {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(s.stateDir, liveStateMode); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(text+"\n"), liveNoteMode)
}

// autoCompact is F8's automatic compaction after a run that wrote live
// rows, past live.compact_after commits and not within a day.
func (s *liveSession) autoCompact(ctx context.Context) {
	// An automatic compaction force-pushes the rewritten ref: only a run
	// whose live writes may go out (autopush, or lore sync) starts one; a
	// run under live.autopush off leaves it to the next such run (S-1,
	// devco D-881).
	if s.wrote == 0 || s.ref.Remote == nil || !s.mayPushWaiting() {
		return
	}
	n, err := s.ref.CommitCount(ctx)
	if err != nil {
		return
	}
	_, tree, err := s.ref.LocalTree(ctx)
	if err != nil {
		return
	}
	if !live.ShouldCompact(live.CompactInputs{Commits: n, Threshold: s.cfg.CompactAfter, LastCompact: tree.CompactedAt(), Now: s.clk.Now()}) {
		return
	}
	res, err := s.ref.Compact(ctx, live.CompactRequest{PushWaiting: true})
	if err != nil || res.Status != live.PushDone {
		return // a later write tries again; nothing is lost
	}
	s.warn(fmt.Sprintf("compacted %s (%d commits → 1, epoch %d)", s.ref.Name, res.Plan.Commits, res.Plan.ToEpoch))
}

// mayPushWaiting reports whether this run may push live writes that wait
// for lore sync: live.autopush on (and not LORE_LIVE_AUTOPUSH=0), or a push
// the person asked for (lore sync, lore land, their own git push). The
// same gate as push's; a compaction that would carry waiting writes asks
// it too (devco D-881).
func (s *liveSession) mayPushWaiting() bool {
	return s.autopush || s.asked
}

// mainDataPath is a row file's path in .lore/data on a branch for a live
// folder (the root folder is the repo top level).
func mainDataPath(folder, rel string) string {
	p := ".lore/data/" + rel
	if folder == live.RootFolder {
		return p
	}
	return folder + "/" + p
}

// livePushWhere is " commit <sha> to <remote> <ref>" for a push that sent
// a commit, "" when the outcome names none.
func livePushWhere(out live.PushOutcome) string {
	if out.Commit == "" {
		return ""
	}
	return " commit " + shortCommit(out.Commit) + " to " + out.Remote + " " + out.Ref
}

// liveRacesLost is the line of a write whose push lost every race to
// teammates' pushes (live.PushRetriesOut): the write is committed on this
// clone's live ref and exits 0, but no teammate sees it yet. A read never
// pushes (S-1), so it names what does: the next write or `lore sync`
// (devco:D-498; "the next command retries" left a note unsent when every
// later command was a read or a claim on the signals ref).
const liveRacesLost = "(live, not pushed yet: %d waiting; lost %d races to teammates' pushes: your next live write or `lore sync` sends them)"

// The once-per-repo live.autopush lines (owner rule U-2: nothing pushes
// without the person saying so, and a person who turned pushing on is
// told once how to turn it off).
const (
	liveAutopushOff = "(live, kept here: `lore sync` or your next `git push` sends live writes; `lore config set --key live.autopush --value true` sends each write at once)"
	liveAutopushOn  = "live.autopush is on: each live write is pushed at once; `lore config set --key live.autopush --value false` turns that off"
)

// sayAutopushOnce prints line once per repo (liveNoteAutopush): every
// later write with the same setting stays quiet. Under syncReport it only
// records the line, as sayOnce does.
func (s *liveSession) sayAutopushOnce(line string) {
	if s.noteText(liveNoteAutopush) == line {
		return
	}
	if !s.syncReport {
		s.warn(line)
	}
	_ = s.writeNote(liveNoteAutopush, line) // best effort: a lost note only repeats the line once
}
