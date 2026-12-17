package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/model/canon"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
)

// MaxPushAttempts bounds how often Sync pushes after losing a race to
// another writer (fetch, merge, push again; spec 6.1 Sync, commit 52049f3).
const MaxPushAttempts = 3

// mergeSubject is the subject of the commit that merges the remote in.
const mergeSubject = "lore: merge " + RemoteName

// pushVerdict is what one push attempt came to.
type pushVerdict int

const (
	pushApplied  pushVerdict = iota // the remote now holds our commit
	pushLostRace                    // another writer moved the branch first: fetch, merge, retry
	pushOffline                     // no verdict: the remote was not reached
	pushRefused                     // the remote refused for good (hook, protection, permission)
	pushKept                        // not sent: a local commit made a change every reader holds back (authorityHold)
)

// Porcelain flags of `git push --porcelain` (git-push(1) "Output").
const (
	flagFastForward = ' '
	flagForced      = '+'
	flagDeleted     = '-'
	flagNew         = '*'
	flagRejected    = '!'
	flagUpToDate    = '='
)

// porcelainFields is the field count of a ref line:
// "<flag>\t<from>:<to>\t<summary>".
const porcelainFields = 3

// lostRaceReasons are rejection reasons that mean another push moved the
// branch first (saas/pkg/aicoder/gitremote/git.go, including the ref-lock
// wordings of commit 52049f3): the plain "fetch first" / "non-fast-forward"
// and the server-side compare-and-swap losses, which are the same race
// detected one step later. Hook declines and protection never match.
var lostRaceReasons = []string{
	"non-fast-forward", "fetch first",
	"incorrect old value provided", "cannot lock ref", "failed to lock", "reference already exists",
	"atomic transaction failed", "failed to update ref", "unable to update local ref",
}

// syncClone is clone-mode Sync, under the store lock: fetch; merge the
// remote into the local branch (rows both sides changed go through the
// Merger); push; on a lost race fetch and try again, up to MaxPushAttempts.
// Offline at any step is reported, never an error, and loses nothing: the
// local commits stay as the outbox.
//
// o (SyncWith, pushmodes.go): NoPush stops after the merge; Squash folds
// the unpushed commits into one batch commit before each push attempt. A
// remote whose epoch is higher (its history was compacted) is adopted
// before any merge (adoptEpoch).
func (b *Backend) syncClone(ctx context.Context, o SyncOptions) (rep store.SyncReport, err error) {
	if b.unwritable {
		return store.SyncReport{}, b.refusedWrite() // devco:U-4: it names the folder and the fix
	}
	// a read's early fetch of this clone (prefetch.go) holds the clone lock
	// until it ends: wait for it first, then take the lock
	early := prefetched(ctx, b.work)
	lock, err := b.root.Lock(ctx)
	if err != nil {
		return store.SyncReport{}, err
	}
	defer func() { err = releaseKeep(err, lock) }()
	if b.settledClone(ctx, o) {
		// another folder of this clone synced it earlier in this run and
		// left nothing waiting; the clone is as that sync left it, so this
		// folder has nothing to merge, send or count (devco:D-1128)
		return store.SyncReport{Folder: b.folder.Name(), Clone: b.work}, nil
	}
	defer func() {
		if err == nil {
			b.keepSettled(ctx, o, rep)
		}
	}()
	if err = b.recoverMerge(ctx); err != nil {
		return store.SyncReport{}, err
	}
	// Hand edits still in the files (refused by the pick-up, or made while
	// lore ran) are set aside for the merge and put back after it: a sync
	// never clobbers them and never stops on them (brief 2.2).
	putBack, err := b.setAsideHandEdits(ctx)
	if err != nil {
		return store.SyncReport{}, err
	}
	defer func() { err = errors.Join(err, putBack()) }()
	before, err := b.head(ctx)
	if err != nil {
		return store.SyncReport{}, err
	}
	pushedOver, pushed := "", false
	// arrived is the remote tip the last merge took in: the commits that
	// came from the remote are the ones it holds and before does not
	// (devco D-684: counted as before..after, the merge commit this clone
	// made was counted as received and as sent)
	arrived := ""
	// B3-29: the tracking tip before the fetch, to tell a remote that was
	// deleted and made again from one that never had the branch.
	tracked, err := b.resolve(ctx, b.work, trackingRefNS+b.branch)
	if err != nil {
		return store.SyncReport{}, err
	}
	if early != nil {
		tracked = early.trackedBefore(trackingRefNS + b.branch) // the early fetch moved it already
	}
	reuse := fetchedClone(ctx) == b.work // fetched earlier in this run (WithFetchedClone)
	for attempt := 0; ; attempt++ {
		// a reused fetch (attempt 0 only) is this run's earlier upload-pack
		if attempt == 0 && early != nil && !reuse {
			b.fetchSucceeded(ctx, b.work) // the read's early fetch is this fetch (devco:D-1029)
		} else if attempt > 0 || !reuse {
			if ferr := b.fetch(ctx, b.work); ferr != nil {
				if !isOffline(ferr) {
					return rep, ferr
				}
				rep.Offline, rep.OfflineDetail = true, stderrOf(ferr)
				break
			}
		}
		remote, rerr := b.resolve(ctx, b.work, trackingRefNS+b.branch)
		if rerr != nil {
			return rep, rerr
		}
		if attempt == 0 && RepairAsked(ctx) {
			// devco:D-1056: commits of this clone that hold rows of the
			// remote are made again as only its own, then merged as usual
			if rep.Repair, err = b.repairSwallowed(ctx, remote); err != nil {
				return rep, err
			}
			if before, err = b.head(ctx); err != nil {
				return rep, err
			}
		}
		adopted, refusedEpoch, aerr := b.adoptEpoch(ctx, remote)
		if aerr != nil {
			return rep, aerr
		} else if len(refusedEpoch) > 0 {
			rep.Refused = append(rep.Refused, refusedEpoch...)
			break
		}
		if attempt == 0 {
			h0, herr := b.head(ctx)
			if herr != nil {
				return rep, herr
			}
			if rerr := b.checkRemoteReset(ctx, tracked, remote, h0); rerr != nil {
				return rep, rerr // remotereset.go: never push the old store into a reset remote
			}
			if !adopted { // a compaction's rewrite was adopted: not someone's rewind
				if rerr := b.checkRewound(ctx, tracked, remote, h0); rerr != nil {
					return rep, rerr // H-9: never push back what someone's force-push dropped
				}
			}
		}
		merged, refused, partial, merr := b.mergeRemote(ctx, remote)
		if merr != nil {
			return rep, merr
		}
		arrived = remote
		rep.Merged = appendNew(rep.Merged, merged)
		if len(refused) > 0 {
			rep.Refused = append(rep.Refused, refused...)
			if !o.NoPush && !b.pushHeld(ctx, remote) {
				// devco O-5: the rows that did not clash go out now; the
				// clashing ones stay held and named (sendPartial)
				sentTip, kept, perr := b.sendPartial(ctx, remote, partial)
				if perr != nil {
					return rep, perr
				}
				rep.Held = kept // devco D-694: the partial send carried a held change
				if sentTip != "" {
					b.markHeld(rep.Refused)
					return b.countSent(ctx, rep, before, remote, sentTip)
				}
			}
			break
		}
		h, herr := b.head(ctx)
		if herr != nil {
			return rep, herr
		}
		if h == "" || h == remote {
			break // nothing of ours to send
		}
		if o.NoPush {
			break // the local commits wait for a push (batch, manual)
		}
		if holdOf := pushHoldOf(ctx); holdOf != nil {
			if hold, ok := holdOf(ctx); ok {
				n, cerr := b.commitsAfter(ctx, remote, h, hold.After)
				if cerr != nil {
					return rep, cerr
				}
				if n > 0 {
					rep.Held = fmt.Sprintf("%s; %d local commit(s) kept on this machine, not pushed", hold.Reason, n)
					break
				}
			}
		}
		// devco:D-1057: a row never goes out without the actor that wrote
		// it; its actors row, when this clone's history holds it, rides
		// in this push (authorcarry.go)
		carried, cerr := "", error(nil)
		if h, carried, cerr = b.carryAuthors(ctx, remote, h); cerr != nil {
			return rep, cerr
		}
		// devco:D-1063: a writer lore could not find here. A person's or
		// an agent's own rows stay on this machine with the fix; a system
		// writer's rows go out, named. Asked before the squash: a batch
		// commit no longer says what wrote its rows (systemWrite).
		kept, note, aerr := b.authorVerdict(ctx, remote, h, h)
		if aerr != nil {
			return rep, aerr
		}
		if carried == "" {
			carried = note
		}
		if carried != "" {
			rep.Repair = strings.TrimPrefix(rep.Repair+"; "+carried, "; ")
		}
		if kept != "" {
			rep.Held = kept
			break
		}
		if o.Squash && remote != "" {
			if h, herr = b.squashOnto(ctx, remote, h); herr != nil {
				return rep, herr
			}
		}
		if b.beforePush != nil {
			b.beforePush(attempt)
		}
		verdict, msg, perr := b.push(ctx, h)
		if perr != nil {
			return rep, perr
		}
		switch verdict {
		case pushApplied:
			pushedOver, pushed = remote, true
			b.keepBaseAt(h) // h is the remote tip now: a later squash builds on it (authorityBaseSuffix)
		case pushOffline:
			rep.Offline, rep.OfflineDetail = true, msg
		case pushRefused:
			rep.Refused = append(rep.Refused, b.refusedRows(ctx, remote, h, "the remote refused the push: "+msg)...)
		case pushKept:
			rep.Held = msg
		case pushLostRace:
			if attempt+1 < MaxPushAttempts {
				continue
			}
			return rep, errs.New(errs.Contended, "git: lost the push race "+strconv.Itoa(MaxPushAttempts)+" times; the local commits are kept").
				WithHint("run `lore sync` again")
		}
		break
	}
	b.markHeld(rep.Refused)
	var layers LayerPushReport
	if !rep.Offline && !o.NoPush && len(rep.Refused) == 0 {
		// BRANCH_LAYERS 16: lore sync also sends this clone's branch
		// layers (every folder of the store branch): one sync of a clone
		// carries every folder, its layers included.
		lr, lerr := b.layerPushLocked(ctx, b.branch+"/")
		if lerr != nil {
			return rep, lerr
		}
		layers = lr
		rep.Offline = rep.Offline || lr.Offline
		for _, r := range lr.Refused {
			rep.Refused = append(rep.Refused, store.Refusal{Code: errs.Refused, Reason: "branch notes not pushed: " + r})
		}
		if len(lr.Held) > 0 {
			more := ""
			if len(lr.Held) > 1 {
				more = " and " + strconv.Itoa(len(lr.Held)-1) + " more"
			}
			rep.Waiting = strconv.Itoa(len(lr.Held)) + " branch layer(s) wait (" + layerName(lr.Held[0]) + more + "): the store's history was rewritten and the remote still holds them on the old history; a later lore sync pushes them once the rewrite has moved them"
		}
	}
	// the store branch's own push is counted over the remote tip it went
	// onto; a push of branch layers alone adds the rows those layers
	// carried, never every row of the folder (devco:V-13: pushedOver stays
	// "" when only layers moved, and count read that as a first push)
	rep, err = b.count(ctx, rep, before, arrived, pushedOver, pushed)
	if err != nil || len(layers.Pushed) == 0 {
		return rep, err
	}
	rep.Pushed = true
	rep.Commits += layers.Commits
	for f, n := range layers.Rows {
		if f == rep.Folder {
			rep.Sent += n
			continue
		}
		rep.Others = addFolderCount(rep.Others, f, store.FolderCount{Sent: n})
	}
	return rep, nil
}

// markHeld marks the refusals of rows in another folder of the store than
// this Backend's (store.Refusal.Held): the clone's one merge or push
// carried every folder, so they hold this folder's push too, but each is
// reported by the folder that holds its row. A refusal with no folder
// (the whole push, an epoch) is every folder's own.
func (b *Backend) markHeld(refused []store.Refusal) {
	for i := range refused {
		refused[i].Held = refused[i].Folder != "" && refused[i].Folder != b.folder.Name()
	}
}

// refusedRows is one Refusal per row the refused push carried (row files
// that differ between the remote tip and the local tip, any folder), so a
// caller can say which rows wait; when they cannot be listed (no remote
// tip, git failed, no row file in the range) it is one Refusal with no id.
func (b *Backend) refusedRows(ctx context.Context, remote, tip, reason string) []store.Refusal {
	whole := []store.Refusal{{Code: errs.PolicyDenied, Reason: reason}}
	if remote == "" {
		return whole
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"diff", "--name-only", "-z", "--no-renames", remote, tip}})
	if err != nil {
		return whole
	}
	var rows []store.Refusal
	for _, p := range splitZ(out) {
		folder, rel, ok := rowPlace(p)
		if !ok {
			continue
		}
		if _, id, ok := rowfs.ParseRowPath(rel); ok {
			rows = append(rows, store.Refusal{ID: id, Code: errs.PolicyDenied, Reason: reason, Folder: folder})
		}
	}
	if len(rows) == 0 {
		return whole
	}
	return rows
}

// count fills Received (rows changed between the local tip before the sync
// and now) and Sent (rows the pushed commit added over the remote tip), and
// the commits git moved: Commits over the remote tip the push went onto,
// CommitsIn the commits of arrived (the remote tip merged; "" is the local
// tip now) that the local tip before the sync did not hold.
func (b *Backend) count(ctx context.Context, rep store.SyncReport, before, arrived, pushedOver string, pushed bool) (store.SyncReport, error) {
	after, err := b.head(ctx)
	if err != nil {
		return rep, err
	}
	rep.Folder, rep.Clone, rep.Pushed = b.folder.Name(), b.work, pushed
	received, err := b.countRows(ctx, before, after)
	if err != nil {
		return rep, err
	}
	var sent map[string]int
	if pushed {
		if sent, err = b.countRows(ctx, pushedOver, after); err != nil {
			return rep, err
		}
	}
	// this folder's rows are this store's counts; every other folder's
	// go to Others, named by their folder (W-5: a write to a folder no
	// store attaches here was reported as this folder's)
	rep.Received, rep.Sent = received[rep.Folder], sent[rep.Folder]
	if pushed {
		if rep.Commits, err = b.countCommits(ctx, pushedOver, after); err != nil {
			return rep, err
		}
	}
	if arrived == "" {
		arrived = after // no merge of a remote tip this sync (a partial send): what the local tip took in
	}
	if before != "" && before != after {
		// devco D-648, D-684: what arrived, counted by git over the remote
		// tip merged, so the merge commit this clone made (it is sent) and
		// this clone's own commits are never counted as received
		if rep.CommitsIn, err = b.countCommits(ctx, before, arrived); err != nil {
			return rep, err
		}
	}
	for f, n := range received {
		if f != rep.Folder {
			rep.Others = addFolderCount(rep.Others, f, store.FolderCount{Received: n})
		}
	}
	for f, n := range sent {
		if f != rep.Folder {
			rep.Others = addFolderCount(rep.Others, f, store.FolderCount{Sent: n})
		}
	}
	return rep, nil
}

// addFolderCount adds c to m[folder], making m when nil.
func addFolderCount(m map[string]store.FolderCount, folder string, c store.FolderCount) map[string]store.FolderCount {
	if m == nil {
		m = map[string]store.FolderCount{}
	}
	o := m[folder]
	m[folder] = store.FolderCount{Sent: o.Sent + c.Sent, Received: o.Received + c.Received}
	return m
}

// countRows counts the row files changed between from and to ("" from:
// every row file at to), by the data folder that holds each.
func (b *Backend) countRows(ctx context.Context, from, to string) (map[string]int, error) {
	if to == "" || from == to {
		return nil, nil
	}
	var out []byte
	var err error
	if from == "" {
		out, err = b.git.run(ctx, call{dir: b.work, args: []string{"ls-tree", "-r", "-z", "--name-only", to}})
	} else {
		out, err = b.git.run(ctx, call{dir: b.work, args: []string{"diff", "--name-only", "-z", "--no-renames", from, to}})
	}
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: count changed rows", err)
	}
	n := map[string]int{}
	for _, p := range splitZ(out) {
		if folder, _, ok := rowPlace(p); ok {
			n[folder]++
		}
	}
	return n, nil
}

// isAncestor reports whether commit a is an ancestor of (or equal to) b.
func (b *Backend) isAncestor(ctx context.Context, a, c string) (bool, error) {
	if a == c && b.knownCommit(a) {
		return true, nil // a commit is its own ancestor (devco:D-1128: no git process)
	}
	_, err := b.git.run(ctx, call{dir: b.work, args: []string{"merge-base", "--is-ancestor", a, c}})
	if err == nil {
		return true, nil
	}
	if code, ran := exitCode(err); ran && code == 1 {
		return false, nil
	}
	return false, errs.Wrap(errs.Internal, "git: compare commits", err)
}

// mergeRemote brings the remote tip into the local branch: nothing when
// the remote is absent or already contained, a fast-forward when the local
// branch has nothing new, else a three-way merge whose row conflicts go
// through the Merger. Any row that cannot be merged aborts the whole merge
// and is returned as a refusal (fail closed: the local commits stay).
func (b *Backend) mergeRemote(ctx context.Context, remote string) ([]ids.AnyID, []store.Refusal, string, error) {
	if remote == "" {
		return nil, nil, "", nil
	}
	h, err := b.head(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	if h != "" {
		contained, aerr := b.isAncestor(ctx, remote, h)
		if aerr != nil || contained {
			return nil, nil, "", aerr
		}
	}
	ff := h == ""
	if !ff {
		if ff, err = b.isAncestor(ctx, h, remote); err != nil {
			return nil, nil, "", err
		}
	}
	// FLAG4: git merge asks for a committer identity before it starts,
	// even for a fast-forward or --no-commit, so every merge gets the
	// commit environment (lore's identity only when git has none).
	env, err := b.commitEnv(ctx, Signature{})
	if err != nil {
		return nil, nil, "", err
	}
	if ff {
		if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"merge", "--ff-only", "--quiet", remote}, env: env}); err != nil {
			return nil, nil, "", errs.Wrap(errs.Internal, "git: fast-forward to the remote", err)
		}
		return nil, nil, "", nil
	}
	return b.threeWay(ctx, remote, env)
}

// threeWay runs the three-way merge of remote. Row files are marked
// -merge (rowAttributes), so every row both sides changed is left
// conflicted with ours in the worktree, and resolved here.
// partial is, when rows were refused, the tree of the merge with every
// refused row at the remote's copy (threeWayResolve): what can be sent
// while those rows wait.
func (b *Backend) threeWay(ctx context.Context, remote string, env []string) ([]ids.AnyID, []store.Refusal, string, error) {
	merged, refused, partial, err := b.threeWayResolve(ctx, remote, env)
	if err != nil || len(refused) > 0 {
		return nil, refused, partial, err
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"commit", "--quiet", "--no-verify", "-m", b.cfg.withTrailers(ctx, mergeSubject)}, env: env}); err != nil {
		return nil, nil, "", errors.Join(errs.Wrap(errs.Internal, "git: commit the merge", err), b.abortMerge(ctx))
	}
	b.clearOwnMerge(ctx)
	b.clearSettlements(ctx)
	return merged, nil, "", nil
}

// threeWayResolve is threeWay up to the commit: the merge is resolved in
// the index and worktree (MERGE_HEAD still set); a refusal or an error has
// already aborted it. With refusals, partial is the tree of the resolved
// merge with each refused row at the remote's copy ("" when it could not
// be built): every change that did not clash, and nothing of the rows
// that did.
func (b *Backend) threeWayResolve(ctx context.Context, remote string, env []string) (_ []ids.AnyID, _ []store.Refusal, partial string, _ error) {
	attrs, err := b.mergeAttributes()
	if err != nil {
		return nil, nil, "", err
	}
	if err := b.markOwnMerge(ctx); err != nil {
		return nil, nil, "", err
	}
	_, err = b.git.run(ctx, call{dir: b.work, args: []string{"-c", "core.attributesFile=" + attrs, "merge", "--no-ff", "--no-commit", "--no-verify", "--quiet", "-s", "ort", "-X", "no-renames", remote}, env: env})
	if err != nil {
		if code, ran := exitCode(err); !ran || code != 1 {
			return nil, nil, "", errors.Join(errs.Wrap(errs.Internal, "git: merge the remote", err), b.abortMerge(ctx))
		}
	}
	paths, err := b.unmerged(ctx)
	if err != nil {
		return nil, nil, "", errors.Join(err, b.abortMerge(ctx))
	}
	var merged []ids.AnyID
	var refused []store.Refusal
	var refusedPaths []string
	for _, p := range paths {
		if rowfs.IsFolderFile(p) {
			if ferr := b.resolveFolderFile(ctx, p); ferr != nil {
				return nil, nil, "", errors.Join(ferr, b.abortMerge(ctx))
			}
			continue
		}
		id, refusal, rerr := b.resolveRow(ctx, p)
		if rerr != nil {
			return nil, nil, "", errors.Join(rerr, b.abortMerge(ctx))
		}
		if refusal != nil {
			refused = append(refused, *refusal)
			refusedPaths = append(refusedPaths, p)
			continue
		}
		merged = append(merged, id)
	}
	if len(refused) > 0 {
		b.markSeen(ctx, refusedPaths) // a later local edit of these rows settles them (settle.go)
		partial = b.treeWithTheirs(ctx, refusedPaths)
		return nil, refused, partial, b.abortMerge(ctx)
	}
	return merged, nil, "", nil
}

// treeWithTheirs writes the index of a merge in progress as a tree, each
// of paths (the refused rows, still conflicted) staged at the remote's
// copy first. "" when it cannot (the caller then sends nothing early).
func (b *Backend) treeWithTheirs(ctx context.Context, paths []string) string {
	// a copy of the index: the real one must stay as the merge left it,
	// or git merge --abort cannot put the worktree back
	ip, err := b.git.run(ctx, call{dir: b.work, args: []string{"rev-parse", "--path-format=absolute", "--git-path", "index"}})
	if err != nil {
		return ""
	}
	src, err := os.ReadFile(trimmed(ip))
	if err != nil {
		return ""
	}
	tmp := trimmed(ip) + ".lore-partial"
	if err := os.WriteFile(tmp, src, partialIndexMode); err != nil {
		return ""
	}
	defer func() { _ = os.Remove(tmp) }() // scratch copy; a leftover is overwritten next time
	env := []string{"GIT_INDEX_FILE=" + tmp}
	for _, p := range paths {
		blob := b.stageBlob(ctx, stageTheirs+p)
		if blob == "" {
			return "" // the remote has no copy: nothing to hold back alone
		}
		if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"update-index", "--cacheinfo", rowFileMode + "," + blob + "," + p}, env: env}); err != nil {
			return ""
		}
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"write-tree"}, env: env})
	if err != nil {
		return ""
	}
	return trimmed(out)
}

// partialIndexMode is the scratch index copy's file mode.
const partialIndexMode = 0o600

// pushHeld reports a push hold (pushHoldOf) that keeps local commits
// made after its time on this machine; a hold that cannot be checked
// holds.
func (b *Backend) pushHeld(ctx context.Context, remote string) bool {
	holdOf := pushHoldOf(ctx)
	if holdOf == nil {
		return false
	}
	hold, ok := holdOf(ctx)
	if !ok {
		return false
	}
	h, err := b.head(ctx)
	if err != nil {
		return true
	}
	n, err := b.commitsAfter(ctx, remote, h, hold.After)
	return err != nil || n > 0
}

// rowFileMode is the git file mode of a row file.
const rowFileMode = "100644"

// sendPartial pushes, while rows of the store clash, one commit on the
// remote tip that carries every local change that did not clash (partial,
// threeWayResolve's tree); the clashing rows stay at the remote's copy in
// it and keep waiting in the local commits, which are not moved (devco
// O-5: one clashing row held back every other offline edit of the store,
// and nothing said so). It returns the pushed commit, or "" when nothing
// went out (no tree, nothing that differs from the remote, offline, a
// lost race or a refusal: the next sync tries again; kept is the reason
// when the commit carried a change every reader holds back, authorityHold).
// The next merge of
// the local branch meets the sent changes on both sides, so only the
// clashing rows conflict again.
func (b *Backend) sendPartial(ctx context.Context, remote, partial string) (sent, kept string, err error) {
	if partial == "" || remote == "" {
		return "", "", nil
	}
	rt, err := b.git.run(ctx, call{dir: b.work, args: []string{"rev-parse", remote + "^{tree}"}})
	if err != nil || trimmed(rt) == partial {
		return "", "", nil
	}
	env, err := b.commitEnv(ctx, Signature{})
	if err != nil {
		return "", "", err
	}
	c, err := b.commitTree(ctx, partial, []string{remote}, b.cfg.withTrailers(ctx, partialSubject), env)
	if err != nil {
		return "", "", err
	}
	// devco:D-1063: the rows that did not clash wait too when a person's
	// or an agent's own write among them names a writer with no actors
	// row (the local branch's commits say what wrote each row)
	if h, herr := b.head(ctx); herr != nil {
		return "", "", herr
	} else if why, _, aerr := b.authorVerdict(ctx, remote, c, h); aerr != nil || why != "" {
		return "", why, aerr
	}
	verdict, msg, err := b.push(ctx, c)
	if err != nil {
		return "", "", err
	}
	switch verdict {
	case pushApplied:
		return c, "", nil
	case pushKept:
		return "", msg, nil // the held change rode in the partial commit: nothing went out
	}
	return "", "", nil
}

// partialSubject is the subject of sendPartial's commit.
const partialSubject = "lore: send the rows that did not clash; clashing rows wait"

// countSent is count for a sync that sent sendPartial's commit (sent) over
// remote while the local branch kept its commits: Received as count,
// Sent the rows sent carried.
func (b *Backend) countSent(ctx context.Context, rep store.SyncReport, before, remote, sent string) (store.SyncReport, error) {
	rep, err := b.count(ctx, rep, before, "", "", false)
	if err != nil {
		return rep, err
	}
	rep.Pushed = true
	if rep.Commits, err = b.countCommits(ctx, remote, sent); err != nil {
		return rep, err
	}
	n, err := b.countRows(ctx, remote, sent)
	if err != nil {
		return rep, err
	}
	rep.Sent = n[rep.Folder]
	for f, c := range n {
		if f != rep.Folder {
			rep.Others = addFolderCount(rep.Others, f, store.FolderCount{Sent: c})
		}
	}
	return rep, nil
}

// abortMerge puts the worktree back to the local tip after a failed merge.
// A merge that failed before it started (no MERGE_HEAD, e.g. git refused
// for want of an identity) has nothing to abort: the abort is skipped so
// the real cause is reported alone (r2-ident).
func (b *Backend) abortMerge(ctx context.Context) error {
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"rev-parse", "--quiet", "--verify", "MERGE_HEAD"}}); err != nil {
		return nil
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"merge", "--abort"}}); err != nil {
		return errs.Wrap(errs.Internal, "git: abort the merge", err)
	}
	b.clearOwnMerge(ctx)
	return nil
}

// unmerged lists the conflicted paths of the index, sorted.
func (b *Backend) unmerged(ctx context.Context) ([]string, error) {
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"ls-files", "-u", "-z"}})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: list conflicted files", err)
	}
	var paths []string
	for _, e := range splitZ(out) {
		_, p, ok := strings.Cut(e, "\t") // "<mode> <oid> <stage>\t<path>"
		if ok && !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	return paths, nil
}

// Index stages of a conflicted path.
const (
	stageBase   = ":1:"
	stageOurs   = ":2:"
	stageTheirs = ":3:"
)

// resolveRow resolves one conflicted path. A non-row file is an error (lore
// does not merge files it does not own). A row missing on one side takes
// the other (a removed file is not a delete). A row on both sides goes to
// the Merger; no Merger, or a merge it calls a conflict, is a refusal.
func (b *Backend) resolveRow(ctx context.Context, path string) (ids.AnyID, *store.Refusal, error) {
	folder, rel, ok := rowPlace(path)
	if !ok {
		return ids.AnyID{}, nil, errs.New(errs.Stale, "git: the store file "+quotePath(path)+" changed on both sides and is not a row")
	}
	table, id, _ := rowfs.ParseRowPath(rel)
	stages, err := b.readBlobs(ctx, []string{stageBase + path, stageOurs + path, stageTheirs + path})
	if err != nil {
		return ids.AnyID{}, nil, err
	}
	base, ours, theirs := stages[stageBase+path], stages[stageOurs+path], stages[stageTheirs+path]
	var result []byte
	switch {
	case ours == nil:
		result = theirs
	case theirs == nil:
		result = ours
	case b.cfg.merger == nil:
		if !b.settledSide(ctx, path, base, ours, theirs, &result) { // the person chose a side (settle.go)
			return id, &store.Refusal{ID: id, Code: errs.Stale, Reason: "both sides changed the row and no merger is configured", Folder: folder}, nil
		}
	default:
		m, conflict, merr := b.cfg.merger.Merge(base, ours, theirs)
		if merr != nil {
			return ids.AnyID{}, nil, errs.Wrap(errs.Internal, "git: merge a row", merr)
		}
		result = m
		if conflict && !b.settledSide(ctx, path, base, ours, theirs, &result) { // the person chose a side (settle.go)
			return id, &store.Refusal{ID: id, Code: conflictCode(table), Reason: "both sides changed the row and it cannot be merged automatically", Folder: folder}, nil
		}
	}
	if err := checkMerged(rel, result); err != nil {
		return ids.AnyID{}, nil, err
	}
	if err := b.root.WriteFile(path, result); err != nil {
		return ids.AnyID{}, nil, err
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"add", "--", path}}); err != nil {
		return ids.AnyID{}, nil, errs.Wrap(errs.Internal, "git: stage a merged row", err)
	}
	return id, nil, nil
}

// conflictCode is the refusal code of a row the Merger could not merge:
// a resource, kind or kind field row is E_RESOURCE_CONFLICT (RES 3.13,
// 3.19: the local commit stays unpushed until a person settles it), any
// other row E_STALE.
func conflictCode(t row.Table) errs.Code {
	switch t {
	case schema.TableResources, schema.TableKinds, schema.TableKindFields:
		return errs.ResourceConflict
	}
	return errs.Stale
}

// checkMerged refuses a merge result that is not a canonical document of
// the row at rel: a Merger bug must never reach the store.
func checkMerged(rel string, doc []byte) error {
	if len(doc) == 0 || len(doc) > rowfs.MaxFileSize {
		return errs.New(errs.Internal, "git: the merged row is empty or too large")
	}
	c, err := canon.Document(doc)
	if err != nil || !bytes.Equal(c, doc) {
		return errs.New(errs.Internal, "git: the merged row is not canonical JSON")
	}
	if _, err := rowfs.DecodeRowFile(rel, doc); err != nil {
		return errs.Wrap(errs.Internal, "git: the merged row does not decode", err)
	}
	return nil
}

// push sends the local tip to the store branch as a fast-forward and reads
// git's verdict from --porcelain. msg is git's summary for a refusal.
func (b *Backend) push(ctx context.Context, tip string) (pushVerdict, string, error) {
	if why, err := b.authorityHold(ctx, tip); err != nil {
		return 0, "", err
	} else if why != "" {
		return pushKept, why, nil // devco D-694: never publish what the store's authority holds back
	}
	b.pushed()                                                  // the open's fetch no longer stands for the remote (OpenFetchReuse)
	before, _ := b.resolve(ctx, b.work, trackingRefNS+b.branch) // display only: "" counts every row at tip
	dst := headsPrefix + b.branch
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"push", "--porcelain", "--no-verify", "--", RemoteName, tip + ":" + dst}})
	if err != nil {
		if _, ran := exitCode(err); !ran {
			return 0, "", err
		}
	}
	flag, summary, found := porcelainVerdict(string(out), dst)
	if !found {
		return pushOffline, stderrOf(err), nil // git's reason: no network, no repository, no access
	}
	switch flag {
	case flagUpToDate:
		return pushApplied, "", nil
	case flagFastForward, flagForced, flagDeleted, flagNew:
		b.recordPush(tip, flag == flagForced, b.pushedStats(ctx, before, tip))
		b.noteRemoteTip(ctx, tip)
		return pushApplied, "", nil
	case flagRejected:
		for _, r := range lostRaceReasons {
			if strings.Contains(summary, r) {
				return pushLostRace, summary, nil
			}
		}
		return pushRefused, summary, nil
	default:
		return pushRefused, summary, nil
	}
}

// pushedStats is what a push from before to tip carried: the sorted
// folders whose row files changed, how many row files, and how many
// commits (git rev-list --count before..tip, every commit of tip when the
// remote had no branch yet). A count git cannot give stays 0.
func (b *Backend) pushedStats(ctx context.Context, before, tip string) pushStats {
	var st pushStats
	if before == tip {
		return st
	}
	span := tip
	if before != "" {
		span = before + ".." + tip
	}
	if out, err := b.git.run(ctx, call{dir: b.work, args: []string{"rev-list", "--count", span}}); err == nil {
		st.commits, _ = strconv.Atoi(strings.TrimSpace(string(out)))
	}
	if before == "" {
		return st // the folders of a first push are every folder: named by the store
	}
	n, err := b.countRows(ctx, before, tip)
	if err != nil || len(n) == 0 {
		return st
	}
	st.folders = slices.Sorted(maps.Keys(n))
	for _, c := range n {
		st.rows += c
	}
	return st
}

// porcelainVerdict finds the ref line for dst in `git push --porcelain`
// output; found is false when git printed none (it never reached the
// remote).
func porcelainVerdict(out, dst string) (byte, string, bool) {
	for line := range strings.SplitSeq(out, "\n") {
		fields := strings.SplitN(line, "\t", porcelainFields)
		if len(fields) != porcelainFields || len(fields[0]) != 1 {
			continue
		}
		if _, to, ok := strings.Cut(fields[1], ":"); ok && to == dst {
			return fields[0][0], fields[2], true
		}
	}
	return 0, "", false
}

// rowRel returns a store path's row path relative to its folder's data dir
// ("memories/mem_….json") when the path is a row file of any folder.
func rowRel(p string) (string, bool) {
	_, rel, ok := rowPlace(p)
	return rel, ok
}

// rowPlace is rowRel plus the folder that holds the row (rowfs.FolderRoot
// for the store root's table folders). Only store clones sync, so the
// path is read in the store layout (<folder>/<table>/<id>.json), or in the
// old layout of a folder not moved yet (rowfs Folder.OldLayout).
func rowPlace(p string) (folder, rel string, ok bool) {
	if folder, rel, ok = rowfs.LayoutStore.SplitRowPath(p); ok {
		return folder, rel, true
	}
	return rowfs.LayoutRepo.SplitRowPath(p)
}

// appendNew appends the ids of add not already in list.
func appendNew(list, add []ids.AnyID) []ids.AnyID {
	for _, id := range add {
		if !slices.Contains(list, id) {
			list = append(list, id)
		}
	}
	return list
}

// maxQuotedPath bounds a path repeated in a message.
const maxQuotedPath = 96

// quotePath renders a store path for a message, truncated.
func quotePath(p string) string {
	if len(p) > maxQuotedPath {
		p = p[:maxQuotedPath] + "…"
	}
	return `"` + p + `"`
}

// resolveFolderFile merges a folder's _meta.json or _purged.json both
// sides changed (rowfs.MergeFolderFile: links and purged ids are unions,
// the first project_id wins), writes and stages the result. These files
// are never refused: a store must always be able to sync.
func (b *Backend) resolveFolderFile(ctx context.Context, path string) error {
	stages, err := b.readBlobs(ctx, []string{stageBase + path, stageOurs + path, stageTheirs + path})
	if err != nil {
		return err
	}
	merged, err := rowfs.MergeFolderFile(path, stages[stageBase+path], stages[stageOurs+path], stages[stageTheirs+path])
	if err != nil {
		return err
	}
	if err := b.root.WriteFile(path, merged); err != nil {
		return err
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"add", "--", path}}); err != nil {
		return errs.Wrap(errs.Internal, "git: stage a merged "+path, err)
	}
	return nil
}

// mergeAttributesName is the attributes file of lore's own three-way
// merge, in the clone's lore state folder (.git/lore, beside its lock).
const mergeAttributesName = "merge-attributes"

// mergeAttributes writes (when missing or different) the attributes file
// lore's own merge passes as core.attributesFile: `*.json -merge`, so git
// never text-merges a row file and leaves every row both sides changed to
// the Merger, whether or not the clone's .git/info/attributes was set up
// for plain git (owner bug 6: a read no longer writes that file, and a
// read's refresh may merge).
func (b *Backend) mergeAttributes() (string, error) {
	dir := filepath.Dir(b.git.noHooks)
	p := filepath.Join(dir, mergeAttributesName)
	want := rowAttributesNoDriver + "\n"
	if cur, err := os.ReadFile(filepath.Clean(p)); err == nil && string(cur) == want {
		return filepath.ToSlash(p), nil
	}
	if err := os.MkdirAll(dir, cloneDirMode); err != nil {
		return "", errs.FileIO("create the row folder", dir, err)
	}
	if err := os.WriteFile(p, []byte(want), 0o600); err != nil {
		return "", errs.FileIO("write", p, err)
	}
	return filepath.ToSlash(p), nil
}

// settledClone reports whether another folder's sync of b's clone earlier
// in this run (a setup or sync run, WithGitSetUp) left it settled and
// nothing moved since: its HEAD and tracking tip, read from the clone's
// ref files, are the ones that sync left, and that sync sent the branch
// layers when this one would (o.NoPush off). It never answers for a sync
// that fetches again (no reused fetch) or repairs, nor where the ref files
// cannot answer.
//
// Why: lore sync syncs each folder of a store, and each folder's sync of
// the one clone asked git again what the first had settled: whether a
// merge was cut short, the hand edits, the tips, the merge base, the
// layers, the counts: ~10 git processes a folder, ~200 on a store of 21
// folders where git itself reads (devco:D-1128, bug hunt H-390).
func (b *Backend) settledClone(ctx context.Context, o SyncOptions) bool {
	run := setUpRunOf(ctx)
	if run == nil || RepairAsked(ctx) || fetchedClone(ctx) != b.work {
		return false
	}
	head, tracked, ok := b.settledTips()
	if !ok {
		return false
	}
	state := head + " " + tracked
	run.mu.Lock()
	defer run.mu.Unlock()
	kept := run.settled[filepath.Clean(b.work)]
	return kept == state+" pushed" || (o.NoPush && kept == state+" fetched")
}

// keepSettled records, after a sync of b's clone in this run, the state
// it left when nothing waits: no refusal, nothing held or waiting, not
// offline, no repair, and HEAD at the remote's tip (settledClone).
func (b *Backend) keepSettled(ctx context.Context, o SyncOptions, rep store.SyncReport) {
	run := setUpRunOf(ctx)
	if run == nil || RepairAsked(ctx) {
		return
	}
	if rep.Offline || len(rep.Refused) > 0 || rep.Held != "" || rep.Waiting != "" || rep.Repair != "" {
		return
	}
	head, tracked, ok := b.settledTips()
	if !ok || head != tracked {
		return // HEAD is not the tracking tip: commits wait
	}
	how := " pushed" // the layers went out too
	if o.NoPush {
		how = " fetched"
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	run.settled[filepath.Clean(b.work)] = head + " " + tracked + how
}

// settledTips are the clone's HEAD and tracking tip, read from its ref
// files; ok is false when they cannot answer or the branch is unborn.
func (b *Backend) settledTips() (head, tracked string, ok bool) {
	head, hok := RefFromFiles(b.work, "HEAD")
	tracked, tok := RefFromFiles(b.work, trackingRefNS+b.branch)
	if !hok || !tok || head == "" {
		return "", "", false
	}
	return head, tracked, true
}
