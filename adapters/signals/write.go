package signals

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/adapters/gitref"
	"github.com/thesatellite-ai/lore/adapters/gitremote"
	"github.com/thesatellite-ai/lore/logic/clock"
)

// Companion is another ref that must change together with a signals write:
// the task row on a live ref (claim, release, holder done, revoke …; F7
// "Writes" column). The signals lease and the companion are pushed in ONE
// `git push --atomic`, so a holder that lost its claim cannot change the row.
//
// Prepare is called once per attempt, after the signals decision, and must
// build the companion commit on the freshest state it can see without
// pushing it or moving any local ref; it is called again after a lost race.
// Finalize runs only after the push was confirmed (move local refs, refresh
// caches, start landing).
type Companion interface {
	Prepare(ctx context.Context) (gitremote.RefUpdate, error)
	Finalize(ctx context.Context) error
}

// RemoteCompanion is a companion on ANOTHER remote than the signals ref —
// a client repo's live ref when its claims live in a store (D8). It cannot
// join the atomic push, so the executor pushes it right after the signals
// push was confirmed (the decision was fenced by the lease already) and
// reports ErrPartial if that second push fails: the documented window of
// TEAM-036, the same as the ordered fallback. PushSelf must push exactly
// what Prepare built.
type RemoteCompanion interface {
	Companion
	PushSelf(ctx context.Context) error
}

// Change is what one decision wants written.
type Change struct {
	// Put adds or replaces signal files (path → signal).
	Put map[string]Signal
	// Delete removes signal files. Expired and malformed files are dropped
	// by the executor on every write anyway (fixed rule 10).
	Delete []string
	// Companions are pushed atomically with the signals ref.
	Companions []Companion
}

// Decide is one decision run against a fresh view. It is re-run from a new
// fetch after every lost race, so it must not have side effects beyond
// capturing its result in the caller's variables.
type Decide func(v View) (Change, error)

// Tokens makes claim tokens.
type Tokens interface {
	// New returns a fresh, unique token ("ct_" + 32 hex characters).
	New() (string, error)
}

// CryptoTokens draws tokens from crypto/rand.
type CryptoTokens struct{}

// tokenPrefix marks claim tokens; tokenBytes of randomness make a collision
// between two claims practically impossible.
const (
	tokenPrefix = "ct_"
	tokenBytes  = 16
)

// New implements Tokens.
func (CryptoTokens) New() (string, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("signals: claim token: %w", err)
	}
	return tokenPrefix + hex.EncodeToString(b), nil
}

// Jitter draws retry delays. Production uses a random source; tests pass a
// fixed one.
type Jitter interface {
	// Int63n returns a number in [0, n).
	Int63n(n int64) int64
}

// CryptoJitter draws retry jitter from crypto/rand, so agents started at
// the same instant on one machine never share a sequence.
type CryptoJitter struct{}

// Int63n implements Jitter.
func (CryptoJitter) Int63n(n int64) int64 {
	if n <= 0 {
		return 0
	}
	v, err := rand.Int(rand.Reader, big.NewInt(n))
	if err != nil {
		return n / 2
	}
	return v.Int64()
}

// Errors of the executor. Callers map them to error codes: ErrOffline →
// E_OFFLINE (exit 15); ErrRejected is a generic failure naming the reason.
var (
	// ErrOffline means the write could not be confirmed: the remote was
	// unreachable, autopush is off, or the retries ran out. Nothing is
	// queued (fixed rule 11).
	ErrOffline = errors.New("signals: coordination write not confirmed")
	// ErrRejected means the remote refused the write for a reason a retry
	// cannot fix (protected ref, hook, permission).
	ErrRejected = errors.New("signals: remote refused the signals write")
	// ErrPartial means the remote cannot push atomically, the signals write
	// was applied and the companion write failed (the documented window of
	// TEAM-036). The caller reports it; a re-run converges.
	ErrPartial = errors.New("signals: signals written but the companion write failed")
)

// OfflineError explains an ErrOffline.
type OfflineError struct {
	// Reason is "autopush is off", "remote unreachable", "gave up after N
	// lost races".
	Reason string
	Err    error
	// RacesLost is true when every attempt reached the remote and another
	// writer won each time (the retries ran out, nothing was unreachable):
	// a caller may report that as contention rather than as offline.
	RacesLost bool
}

func (e *OfflineError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("could not confirm the coordination write (%s): %s", e.Reason, ShortCause(e.Err))
	}
	return "could not confirm the coordination write (" + e.Reason + ")"
}

// AutopushOff reports whether the write failed only because autopush is
// off (no network was tried).
func (e *OfflineError) AutopushOff() bool {
	return e.Err == nil && strings.HasPrefix(e.Reason, "autopush is off")
}

// maxCause bounds the git message a ShortCause repeats.
const maxCause = 200

// ShortCause is one line naming why a remote call failed: for a transport
// error the git operation and git's first meaningful line ("git fetch:
// '<url>' does not appear to be a git repository"), never git's whole
// multi-line advice; else the error's first line.
func ShortCause(err error) string {
	var te *gitremote.TransportError
	if errors.As(err, &te) {
		line := firstLine(te.Stderr)
		if line == "" {
			line = "no answer from the remote"
		}
		return "git " + te.Op + ": " + line
	}
	return firstLine(err.Error())
}

// remoteMissingText is git's answer for a remote repository that does not
// exist (lower case, matched in the stderr of a failed fetch or push): a
// hosting service's "Repository not found", https's "repository '<url>'
// not found", and a path or ssh url with no repository behind it.
var remoteMissingText = []string{"repository not found", "does not appear to be a git repository"}

// remoteMissingHTTPS matches https's "fatal: repository '<url>' not found".
var remoteMissingHTTPS = regexp.MustCompile(`repository '[^']*' not found`)

// remoteRefusedText is an answer that means the remote exists but refused
// these credentials or could not be reached at all; it wins over a
// "not found" in the same stderr (git prints both for some failures).
var remoteRefusedText = []string{"permission denied", "authentication failed", "could not read username", "returned error: 401", "returned error: 403",
	"could not resolve host", "could not resolve hostname", "connection refused", "connection timed out", "operation timed out", "network is unreachable", "no route to host", "host key verification failed"}

// RemoteMissing reports whether err (any wrap of a signals write or a git
// transport error) failed because the remote repository does not exist
// (owner Mac run 2, item 34: a repo whose origin was deleted, or never
// ours, answers "ERROR: Repository not found."), as opposed to a remote
// that could not be reached or refused this machine's credentials. Only
// git's own message decides: a remote that never answered is not missing.
func RemoteMissing(err error) bool {
	var off *OfflineError
	if errors.As(err, &off) && off.Err != nil {
		err = off.Err // OfflineError unwraps to ErrOffline only; its cause is Err
	}
	var te *gitremote.TransportError
	if !errors.As(err, &te) {
		return false
	}
	low := strings.ToLower(te.Stderr)
	for _, w := range remoteRefusedText {
		if strings.Contains(low, w) {
			return false
		}
	}
	for _, w := range remoteMissingText {
		if strings.Contains(low, w) {
			return true
		}
	}
	return remoteMissingHTTPS.MatchString(low)
}

// firstLine is the first non-empty line of s, without git's "fatal: " or
// "error: " prefix, cut at maxCause.
func firstLine(s string) string {
	for l := range strings.SplitSeq(s, "\n") {
		l = strings.TrimSpace(l)
		for _, p := range []string{"fatal: ", "error: "} {
			l = strings.TrimPrefix(l, p)
		}
		if l == "" {
			continue
		}
		if len(l) > maxCause {
			l = l[:maxCause] + "…"
		}
		return l
	}
	return ""
}

// Unwrap lets errors.Is(err, ErrOffline) match.
func (e *OfflineError) Unwrap() error { return ErrOffline }

// transientError is a fetch or push of the signals ref that git could not
// confirm while the remote still answered an ls-remote of that ref right
// after (devco:D-1109). The remote is reachable, so the failure is not
// "offline": under contention git can fail a transfer that raced another
// writer's update of the same ref (the v0.1.95 gate saw a racing
// `lore migrate run --team-lock` print E_OFFLINE "remote unreachable"
// against a local bare remote, H-373). Write treats it like a lost race:
// fetch again and decide again, under the lease, a few times
// (maxTransient); Read falls back to the last fetched copy.
type transientError struct {
	// Op is "fetch" or "push".
	Op  string
	Err error
}

func (e *transientError) Error() string {
	return "signals: the " + e.Op + " of the signals ref failed although the remote answers: " + ShortCause(e.Err)
}

func (e *transientError) Unwrap() error { return e.Err }

// asTransient returns the *transientError err is, unless err is an
// ErrPartial: a companion that failed after the signals write landed is
// that partial write, never a reason to decide again.
func asTransient(err error) (*transientError, bool) {
	var tr *transientError
	if errors.Is(err, ErrPartial) || !errors.As(err, &tr) {
		return nil, false
	}
	return tr, true
}

// maxTransient is how many fetches or pushes in a row a write lets fail
// while the remote still answers before it gives up with E_OFFLINE naming
// git's line: enough to outlast a raced transfer, few enough that a remote
// that answers ls-remote but fails every transfer is reported quickly.
// Lost races (stale lease, non-fast-forward) do not count here; they have
// their own budget (Retry).
const maxTransient = 3

// remoteDown reports whether git's stderr already says the remote could
// not be reached or refused this machine (remoteRefusedText), so no
// ls-remote is spent to find out.
func remoteDown(err error) bool {
	var te *gitremote.TransportError
	if !errors.As(err, &te) {
		return false
	}
	low := strings.ToLower(te.Stderr)
	for _, w := range remoteRefusedText {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

// unconfirmed classifies a fetch or push (op) of the signals ref that git
// could not confirm: a *transientError when the remote still answers an
// ls-remote of the ref, else the *OfflineError ("remote unreachable") it
// always was. Never a guess (fixed rule 11): the push is retried under a
// lease on the value fetched again, so a push that did land is seen by the
// next decide and never applied twice.
func (s *Store) unconfirmed(ctx context.Context, op string, err error) error {
	if !remoteDown(err) && !RemoteMissing(err) {
		if _, lerr := s.Remote.List(ctx, s.Ref); lerr == nil {
			s.trace(fmt.Sprintf("signals: %s of %s failed but the remote answers ls-remote, retrying: %s", op, s.Ref, ShortCause(err)))
			return &transientError{Op: op, Err: err}
		}
	}
	return &OfflineError{Reason: "remote unreachable", Err: err}
}

// Store is one signals ref of one repository plus everything a write needs.
//
// Invariant: every write is one parentless commit holding the full state,
// pushed with a lease on the value read in the same attempt; the local copy
// lives only in the tracking ref (refs/lore-remote/<remote>/…), so there is
// never local signals state that could be pushed later.
type Store struct {
	Repo   *gitref.Repo
	Remote gitremote.Remote
	// RemoteName names the tracking namespace ("origin").
	RemoteName string
	// Ref is the signals ref (CodeRepoRef or StoreRef(branch)).
	Ref   string
	Seen  SeenStore
	Clock clock.Clock
	Lease Lease
	// Signature returns the commit author for a write at t.
	Signature func(t time.Time) gitref.Signature
	// Trailers are git trailer lines appended to every signals commit
	// message; nil = the bare message. They never name an agent: a signals
	// commit is the person's in author, committer and message (devco:D-983).
	Trailers []string
	// Autopush false makes every write fail closed without network.
	Autopush bool
	Tokens   Tokens
	Jitter   Jitter
	// Retry is the lost-race policy (zero fields = DefaultRetry).
	Retry Retry
	// Sleep waits between retries (nil = real sleep honouring ctx).
	Sleep func(ctx context.Context, d time.Duration) error
	// NoAtomic forces the ordered fallback (signals first, then the
	// companions). Set it when doctor found the host lacks atomic push;
	// the executor also switches by itself on ErrAtomicUnsupported.
	NoAtomic bool
	// Trace, when set, receives one line per fetch, push and retry, already
	// formatted (a plain string rather than v0.1.17's printf pair, so the
	// field holds no `any`: P3-PORT-LIVE).
	Trace func(line string)
	// Gate, when set, runs before every write and refuses it (E_OLD_LORE)
	// when this lore may not write the project the signals belong to
	// (FORMAT_EVOLUTION rule 2 "read-only on every path": no claim, renew
	// or release; reading the board still works). nil = not gated.
	Gate func(ctx context.Context) error
}

// Result reports a finished write.
type Result struct {
	// Old and New are the signals commits before and after ("" = none).
	Old, New string
	// Pushed is false when nothing changed and nothing was pushed.
	Pushed bool
	// Attempts is the number of decide+push rounds (1 = no lost race).
	Attempts int
	// Atomic tells whether the companions went in one atomic push.
	Atomic bool
}

// message is the signals commit message: CommitMessage, then Trailers
// (blank line between, as git trailers need) when there are any.
func (s *Store) message() string {
	var keep []string
	for _, t := range s.Trailers {
		if t = strings.TrimSpace(t); t != "" {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		return CommitMessage
	}
	return CommitMessage + "\n\n" + strings.Join(keep, "\n")
}

// trace sends one line to Trace when it is set.
func (s *Store) trace(line string) {
	if s.Trace != nil {
		s.Trace(line)
	}
}

func (s *Store) tracking() (string, error) {
	t, ok := gitremote.TrackingRef(s.RemoteName, s.Ref)
	if !ok {
		return "", fmt.Errorf("signals: %s is not under refs/lore/", s.Ref)
	}
	return t, nil
}

// fetchState fetches the signals ref into its tracking ref and returns the
// commit ("" when the remote has none) and its tree.
func (s *Store) fetchState(ctx context.Context) (string, map[string][]byte, error) {
	track, err := s.tracking()
	if err != nil {
		return "", nil, err
	}
	s.trace(fmt.Sprintf("signals: fetch %s", s.Ref))
	err = s.Remote.Fetch(ctx, gitremote.FetchRequest{Refspecs: []string{"+" + s.Ref + ":" + track}})
	switch {
	case errors.Is(err, gitremote.ErrRemoteRefMissing):
		if old, ok, rerr := s.Repo.ResolveRef(ctx, track); rerr == nil && ok {
			// Best effort: a stale tracking ref left behind is deleted again
			// by the next fetch that finds the remote ref missing.
			_ = s.Repo.DeleteRef(ctx, track, old)
		}
		return "", map[string][]byte{}, nil
	case errors.Is(err, gitremote.ErrUnconfirmed):
		return "", nil, s.unconfirmed(ctx, "fetch", err)
	case err != nil:
		return "", nil, fmt.Errorf("signals: fetch %s: %w", s.Ref, err)
	}
	return s.readTracking(ctx)
}

func (s *Store) readTracking(ctx context.Context) (string, map[string][]byte, error) {
	track, err := s.tracking()
	if err != nil {
		return "", nil, err
	}
	oid, ok, err := s.Repo.ResolveRef(ctx, track)
	if err != nil {
		return "", nil, fmt.Errorf("signals: resolve %s: %w", track, err)
	}
	if !ok {
		return "", map[string][]byte{}, nil
	}
	tree, err := s.Repo.ReadTree(ctx, oid, "")
	if err != nil {
		return "", nil, fmt.Errorf("signals: read %s: %w", track, err)
	}
	return oid, tree, nil
}

// view builds this reader's view of tree and records the observations.
func (s *Store) view(ctx context.Context, tree map[string][]byte) (View, []string) {
	b, bad := ParseBoard(tree)
	now := s.Clock.Now()
	loaded := s.Seen.Load(ctx, s.Ref)
	seen := loaded.Observe(b, now)
	// Saved only when it changed: a read that saw what the file already
	// holds writes nothing, and a clone with no claims at all (a repo with
	// no lore data, S-2) gets no .git/lore/signals-seen.json from a
	// `lore task list`.
	if !seen.Same(loaded) {
		if err := s.Seen.Save(ctx, s.Ref, seen); err != nil {
			s.trace(fmt.Sprintf("signals: %v", err))
		}
	}
	return View{Board: b, Seen: seen, Now: now, Lease: s.Lease}, bad
}

// Read fetches the signals ref (when online) and returns this reader's view.
// Offline it falls back to the last fetched copy: reads never fail closed,
// a stale view only costs a lost race later (§7.3 step 1).
func (s *Store) Read(ctx context.Context) (View, error) {
	var tree map[string][]byte
	var err error
	if s.Autopush {
		_, tree, err = s.fetchState(ctx)
	}
	if _, raced := asTransient(err); !s.Autopush || raced || errors.Is(err, ErrOffline) {
		_, tree, err = s.readTracking(ctx)
	}
	if err != nil {
		return View{}, err
	}
	v, _ := s.view(ctx, tree) // unparsable signal paths matter only to a writer, which cleans them up
	return v, nil
}

// Local returns the view of the last fetched copy without any network.
func (s *Store) Local(ctx context.Context) (View, error) {
	_, tree, err := s.readTracking(ctx)
	if err != nil {
		return View{}, err
	}
	v, _ := s.view(ctx, tree) // unparsable signal paths matter only to a writer, which cleans them up
	return v, nil
}

// Write runs decide against a fresh view and pushes the outcome; on a lost
// lease (another writer was first) it fetches again and re-runs decide —
// never merging — at least Lease.PushRetries times, then until the Retry
// budget is spent (F7 contract, steps 1–4; devco:D-529), with jittered
// exponential waits between attempts and none before the first.
//
// Errors from decide are returned unchanged. Offline, autopush off or
// retries used up return an *OfflineError (fixed rule 11).
func (s *Store) Write(ctx context.Context, decide Decide) (Result, error) {
	if s.Gate != nil {
		if err := s.Gate(ctx); err != nil {
			return Result{}, err // refused before any fetch or push (format gate)
		}
	}
	if !s.Autopush {
		return Result{}, &OfflineError{Reason: "autopush is off (live.autopush / LORE_LIVE_AUTOPUSH=0)"}
	}
	retries := s.Lease.PushRetries
	if retries <= 0 {
		retries = 1
	}
	budget := s.NewBudget()
	var last string
	transient := 0 // fetches or pushes in a row that failed while the remote answered
	for attempt := 1; ; attempt++ {
		res, again, err := s.attempt(ctx, decide)
		res.Attempts = attempt
		if tr, ok := asTransient(err); ok {
			transient++
			if transient >= maxTransient {
				return res, &OfflineError{Reason: fmt.Sprintf("the remote answers, but %d %ses of %s in a row failed", transient, tr.Op, s.Ref), Err: tr.Err}
			}
			again, err = true, nil
		} else if again {
			transient = 0
		}
		if err != nil || !again {
			return res, err
		}
		last = res.Old
		if budget.Spent(retries) {
			return res, &OfflineError{Reason: fmt.Sprintf("gave up after %d lost races over %s on %s (last seen %s)", attempt, budget.Elapsed().Round(time.Millisecond), s.Ref, short(last)), RacesLost: true}
		}
		s.trace(fmt.Sprintf("signals: lost race on %s (attempt %d), re-deciding", s.Ref, attempt))
		if err := budget.Wait(ctx); err != nil {
			return res, err
		}
	}
}

// shortOIDLen is how many hex digits of an oid trace lines show.
const shortOIDLen = 8

func short(oid string) string {
	if len(oid) > shortOIDLen {
		return oid[:shortOIDLen]
	}
	if oid == "" {
		return "none"
	}
	return oid
}

// attempt is one fetch → decide → commit → push round. again is true when a
// race was lost and the caller should retry.
func (s *Store) attempt(ctx context.Context, decide Decide) (Result, bool, error) {
	old, tree, err := s.fetchState(ctx)
	if err != nil {
		return Result{}, false, err
	}
	v, bad := s.view(ctx, tree)
	ch, err := decide(v)
	if err != nil {
		return Result{Old: old}, false, err
	}
	changes, err := s.changes(v, bad, ch)
	if err != nil {
		return Result{Old: old}, false, err
	}
	commit, err := s.Repo.MakeCommit(ctx, gitref.CommitRequest{
		Base: old, History: gitref.HistoryReplace, Changes: changes,
		Message: s.message(), Signature: s.Signature(s.Clock.Now()),
	})
	if err != nil {
		return Result{Old: old}, false, fmt.Errorf("signals: build commit: %w", err)
	}
	if old == "" && !commit.Changed {
		// No ref and nothing to write: an empty parentless commit would be
		// a pointless push. A companion still needs a lease on "absent".
		commit.OID = ""
	}
	res := Result{Old: old, New: commit.OID}
	if !commit.Changed && len(ch.Companions) == 0 {
		return res, false, nil
	}
	sigUpdate := gitremote.RefUpdate{Src: commit.OID, Dst: s.Ref, Mode: gitremote.ModeLease, Expect: old}
	if commit.OID == "" {
		// Lease on absence: deleting a missing ref is how git expresses
		// "must still not exist" without writing anything.
		sigUpdate = gitremote.RefUpdate{}
	}
	updates := []gitremote.RefUpdate{}
	if sigUpdate.Dst != "" {
		updates = append(updates, sigUpdate)
	}
	var local, remote []Companion
	for _, c := range ch.Companions {
		if _, ok := c.(RemoteCompanion); ok {
			remote = append(remote, c)
		} else {
			local = append(local, c)
		}
	}
	for _, c := range remote {
		if _, err := c.Prepare(ctx); err != nil {
			return res, false, fmt.Errorf("signals: prepare companion: %w", err)
		}
	}
	for _, c := range local {
		u, err := c.Prepare(ctx)
		if err != nil {
			return res, false, fmt.Errorf("signals: prepare companion: %w", err)
		}
		if u.Dst == "" {
			continue // nothing of its own to push this time; Finalize still runs
		}
		updates = append(updates, u)
	}
	ch.Companions = slices.Concat(local, remote)
	if len(updates) == 0 {
		// Only other-remote companions and no ref to lease on: nothing to
		// fence with here, push them as they are.
		return s.finish(ctx, res, sigUpdate, ch)
	}
	atomic := len(updates) > 1 && !s.NoAtomic
	res.Atomic = atomic
	if atomic || len(updates) == 1 {
		again, err := s.push(ctx, updates, atomic)
		if errors.Is(err, gitremote.ErrAtomicUnsupported) {
			s.NoAtomic = true
			res.Atomic = false
			return s.ordered(ctx, res, sigUpdate, ch, updates)
		}
		if err != nil || again {
			return res, again, err
		}
	} else {
		return s.ordered(ctx, res, sigUpdate, ch, updates)
	}
	return s.finish(ctx, res, sigUpdate, ch)
}

// ordered is the fallback for hosts without atomic push (TEAM-036): the
// signals ref first (so a fenced-out holder still fails), then each
// companion. A companion failing after the signals write is ErrPartial.
func (s *Store) ordered(ctx context.Context, res Result, sigUpdate gitremote.RefUpdate, ch Change, updates []gitremote.RefUpdate) (Result, bool, error) {
	rest := updates
	if sigUpdate.Dst != "" {
		again, err := s.push(ctx, updates[:1], false)
		if err != nil || again {
			return res, again, err
		}
		rest = updates[1:]
	}
	for i, u := range rest {
		again, err := s.push(ctx, []gitremote.RefUpdate{u}, false)
		if err != nil || again {
			// %v, not %w, on purpose: the CLI classifies with errors.As, and a
			// wrapped inner *OfflineError would turn this partial push into
			// E_OFFLINE. Only ErrPartial is part of the error's identity.
			return res, false, fmt.Errorf("%w: companion %d: %w", ErrPartial, i+1, errors.Join(err, errAgain(again)))
		}
	}
	return s.finish(ctx, res, sigUpdate, ch)
}

func errAgain(again bool) error {
	if again {
		return errors.New("lost a race")
	}
	return nil
}

// finish records the pushed signals commit locally and finalizes companions.
func (s *Store) finish(ctx context.Context, res Result, sigUpdate gitremote.RefUpdate, ch Change) (Result, bool, error) {
	res.Pushed = true
	for i, c := range ch.Companions {
		if rc, ok := c.(RemoteCompanion); ok {
			if err := rc.PushSelf(ctx); err != nil {
				s.recordTracking(ctx, sigUpdate)
				// %v on purpose: see the companion push error above.
				return res, false, fmt.Errorf("%w: companion %d on its own remote: %w", ErrPartial, i+1, err)
			}
		}
	}
	s.recordTracking(ctx, sigUpdate)
	for _, c := range ch.Companions {
		if err := c.Finalize(ctx); err != nil {
			return res, false, fmt.Errorf("signals: finalize companion (the remote has the write): %w", err)
		}
	}
	return res, false, nil
}

// recordTracking moves the local tracking copy of the signals ref to the
// pushed commit.
func (s *Store) recordTracking(ctx context.Context, sigUpdate gitremote.RefUpdate) {
	if sigUpdate.Dst != "" && sigUpdate.Src != sigUpdate.Expect {
		track, err := s.tracking()
		if err == nil {
			if uerr := s.Repo.UpdateRef(ctx, track, sigUpdate.Src, sigUpdate.Expect); uerr != nil {
				s.trace(fmt.Sprintf("signals: tracking ref not moved: %v", uerr))
			}
		}
	}
}

// push sends updates and classifies the outcome: again=true for a lost
// race (stale lease, non-fast-forward, or an atomic sibling failing for one
// of those), an error for anything a retry cannot fix.
func (s *Store) push(ctx context.Context, updates []gitremote.RefUpdate, atomic bool) (bool, error) {
	s.trace(fmt.Sprintf("signals: push %d ref(s) atomic=%v", len(updates), atomic))
	res, err := s.Remote.Push(ctx, gitremote.PushRequest{Updates: updates, Atomic: atomic})
	switch {
	case errors.Is(err, gitremote.ErrAtomicUnsupported):
		return false, err
	case errors.Is(err, gitremote.ErrUnconfirmed):
		return false, s.unconfirmed(ctx, "push", err)
	case err != nil:
		return false, fmt.Errorf("signals: push: %w", err)
	}
	if res.OK() {
		return false, nil
	}
	again := false
	for _, r := range res.Refs {
		switch r.Status {
		case gitremote.StatusOK, gitremote.StatusUpToDate, gitremote.StatusAtomicFailed:
		case gitremote.StatusStale, gitremote.StatusNonFastForward:
			again = true
		default:
			return false, fmt.Errorf("%w: %s %s: %s", ErrRejected, r.Dst, r.Status, r.Message)
		}
	}
	if !again {
		return false, fmt.Errorf("%w: atomic push failed without a reason", ErrRejected)
	}
	return true, nil
}

// changes turns a decision into tree changes: its puts and deletes, plus
// every expired or malformed file this reader sees (fixed rule 10).
func (s *Store) changes(v View, bad []string, ch Change) (gitref.Changes, error) {
	out := gitref.Changes{Put: map[string][]byte{}}
	for p, sig := range ch.Put {
		b, err := Encode(sig)
		if err != nil {
			return gitref.Changes{}, err
		}
		out.Put[p] = b
	}
	drop := map[string]bool{}
	for _, p := range ch.Delete {
		drop[p] = true
	}
	for _, p := range v.Expired() {
		drop[p] = true
	}
	for _, p := range bad {
		drop[p] = true
	}
	for p := range drop {
		if _, put := out.Put[p]; !put {
			out.Delete = append(out.Delete, p)
		}
	}
	return out, nil
}

// DropIfEmpty deletes the signals ref on the remote when its board holds
// no signal at all (the last hold was just removed), so a short-lived hold such
// as the migration team lock leaves the remote as it found it (C-4: the
// ref stayed on origin after "team lock released"). The delete is leased
// on the commit just read: a teammate who wrote a signal meanwhile wins
// and the ref stays. dropped is false when the board is not empty, the
// ref is absent, or the race was lost (a fetch or push that failed while
// the remote still answered counts as one, devco:D-1109); offline or autopush off is an
// *OfflineError like Write.
func (s *Store) DropIfEmpty(ctx context.Context) (dropped bool, err error) {
	if !s.Autopush {
		return false, &OfflineError{Reason: "autopush is off (live.autopush / LORE_LIVE_AUTOPUSH=0)"}
	}
	old, tree, err := s.fetchState(ctx)
	if _, raced := asTransient(err); raced {
		return false, nil // the remote answers: the ref stays, as after a lost race (the next release drops it)
	}
	if err != nil || old == "" {
		return false, err
	}
	v, bad := s.view(ctx, tree)
	if len(bad) > 0 || len(v.Board) > 0 {
		return false, nil // a signal (even an expired or unreadable one) is still there: leave it to its owner
	}
	again, err := s.push(ctx, []gitremote.RefUpdate{{Dst: s.Ref, Mode: gitremote.ModeLease, Expect: old}}, false)
	if _, raced := asTransient(err); raced {
		return false, nil // unconfirmed delete, remote reachable: treated as a lost race, the ref may stay
	}
	if err != nil || again {
		return false, err
	}
	if track, terr := s.tracking(); terr == nil {
		if derr := s.Repo.DeleteRef(ctx, track, old); derr != nil {
			s.trace(fmt.Sprintf("signals: tracking ref not dropped: %v", derr)) // the next fetch drops it
		}
	}
	return true, nil
}
