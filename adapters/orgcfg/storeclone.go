package orgcfg

// storeclone.go — the org layer's use of a store's clone (STORE layout
// 1.4, 2026-11-12). There is one clone of a store on this machine, the
// git store backend's (<home>/stores/<owner>/<repo>, or a person's own
// clone recorded by `lore store use`); the org layer reads and commits in
// that same clone, under the same lock (<clone>/.git/lore/lock), with its
// state beside the backend's in <clone>/.git/lore/.
//
//	cloneDir      ─▶ adapters/backend/git CloneDirFor (default branch clone)
//	ensureClone   ─▶ lock ─▶ PrepareClone (git init + origin; no network)
//	fetchLocked   ─▶ lock ─▶ fetch ─▶ stamp + default branch ─▶ check the
//	                 default branch out if the clone never was
//
// Why commits still move refs directly (commitStore, AdvanceBranch) rather
// than writing files and running `git commit`: a link or org file commit
// is built on the REMOTE's tip after a lost push race, which may not be
// the branch the clone has checked out (a pinned or staging branch), and
// must never pick up a person's unrelated edits in the checkout. So the
// commit is made with plumbing (gitref.MakeCommit on the tip, no index or
// files involved) and the branch then advanced with
// gitbackend.AdvanceBranch, which keeps the checkout in step when that
// branch is the one checked out (`git reset --keep`, refusing rather than
// overwriting a person's change). No second clone is needed for that.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	"github.com/thesatellite-ai/lore/adapters/osrename"
	"github.com/thesatellite-ai/lore/model/errs"
)

// cloneDir is the store clone of a normalised store url (host/path) on
// this machine and whether it is a person's own clone. A relative home
// (never set by lore) falls back to the default path under it.
func cloneDir(home, norm string) (string, bool) {
	r := gitbackend.Remote{Norm: norm}
	dir, own, err := gitbackend.CloneDirFor(home, r, "")
	if err != nil {
		_, path, _ := strings.Cut(norm, "/")
		return filepath.Join(home, gitbackend.StoresDir, filepath.FromSlash(path)), false
	}
	return dir, own
}

// ensureClone makes dir a clone of the store at url when it is not one
// yet (no network), under the store lock. The origin is the person's own
// spelling without credentials or lore's query (gitbackend.OriginOf, as
// the backend writes it); a url OriginOf cannot parse (a local path) is
// used as given.
func ensureClone(ctx context.Context, dir, url string, own bool) error {
	origin, err := gitbackend.OriginOf(url)
	if err != nil {
		origin = url
	}
	if cur := gitbackend.OriginAt(dir); cur != "" && (cur == origin || sameStoreURL(cur, origin)) {
		return nil // already this store's clone: nothing to write, no lock to wait for
	}
	if gitbackend.NoClone(ctx) {
		// a dry run makes no clone, not even its lock (B4-14): the store
		// then reads as never fetched (fetchLocked refuses too), the same
		// answer as a machine that is offline before its first fetch
		return nil
	}
	lctx, unlock, err := gitbackend.LockClone(ctx, dir)
	if err != nil {
		return err
	}
	defer unlock()
	return gitbackend.PrepareClone(lctx, dir, origin, own)
}

// fetchLocked fetches the clone through r under the store lock; on
// success it writes the fetch stamp and the store's default branch and,
// for a clone whose files were never checked out, checks out branch (""
// = the store's default branch), so the clone a person opens is never an
// empty folder. An error means unreachable.
func fetchLocked(ctx context.Context, r Router, dir string, now time.Time, branch ...string) error {
	// A writer holding the store (a row batch, a sync) may be fetching it
	// right now: the link index then reads the clone as it is (the stale
	// rule, live.fetch_ttl / link_index.max_age) instead of waiting.
	if gitbackend.NoClone(ctx) && gitbackend.OriginAt(dir) == "" {
		return errs.New(errs.StoreUnreachable, "orgcfg: the store at "+dir+" has no clone on this machine yet, and this run makes none (a dry run or a CI read)")
	}
	once, _ := ctx.Value(fetchOnceKey{}).(*fetchOnce)
	if err, done := once.result(dir); done {
		return err // fetched earlier in this resolution (devco:D-1128)
	}
	lctx, unlock, err := gitbackend.TryLockClone(ctx, dir, fetchLockWait)
	if err != nil {
		return err
	}
	defer unlock()
	before := gitbackend.TrackingTips(lctx, dir) // a read's or lore sync's: the store's sync takes this fetch (D-1029, D-1149)
	head, err := fetchHead(lctx, r, dir)
	if err != nil {
		once.keep(dir, err)
		return err
	}
	once.keep(dir, nil)
	gitbackend.NoteFetched(ctx, dir, before)
	clearNoAccess(dir) // D-726: the store answers this login again
	want := recordFetch(lctx, r, dir, now, head)
	if len(branch) > 0 && branch[0] != "" {
		want = branch[0]
	}
	if want != "" {
		// this fetch pruned like the backend's: keep the tip it saw (remotereset.go)
		gitbackend.NoteRemoteTipAt(lctx, dir, want, "")
	}
	if want != "" {
		_ = gitbackend.FinishCheckout(lctx, dir, want) // best effort: the backend's next open does it too
	}
	return nil
}

// fetchOnceKey carries a fetchOnce on a context.
type fetchOnceKey struct{}

// fetchOnce is what one resolution of a repo's org situation (Gather)
// fetched: each store clone's fetch result, by clone folder.
//
// Why: Gather asks the org stores for the repo's links once per spelling
// of each remote, and lore sync asks with every store fetched again
// (GitLinks.Always): each ask fetched every store again, two fetches and
// two HEAD lookups of the one store in one lore sync, ~7 git processes
// each (devco:D-1128, bug hunt H-390).
type fetchOnce struct {
	mu   sync.Mutex
	done map[string]error
}

// withFetchOnce returns ctx for one resolution: a store it fetched is not
// fetched again inside it.
func withFetchOnce(ctx context.Context) context.Context {
	if _, ok := ctx.Value(fetchOnceKey{}).(*fetchOnce); ok {
		return ctx
	}
	return context.WithValue(ctx, fetchOnceKey{}, &fetchOnce{done: map[string]error{}})
}

// result is dir's fetch result in this resolution (done=false: not
// fetched in it; nil once: never).
func (o *fetchOnce) result(dir string) (error, bool) {
	if o == nil {
		return nil, false
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	err, ok := o.done[dir]
	return err, ok
}

// keep records dir's fetch result (nil once: nothing).
func (o *fetchOnce) keep(dir string, err error) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.done[dir] = err
}

// fetchLockWait is how long fetchLocked waits for the store lock.
const fetchLockWait = time.Second

// sameStoreURL reports whether two urls name one store (host/path).
func sameStoreURL(a, b string) bool {
	ra, ea := gitbackend.RemoteOfRaw(a)
	rb, eb := gitbackend.RemoteOfRaw(b)
	return ea == nil && eb == nil && ra.Norm == rb.Norm
}

// fetch updates the clone's tracking refs through r; an error means
// unreachable. The caller holds the store lock.
func fetch(ctx context.Context, r Router, dir string) error {
	_, err := fetchHead(ctx, r, dir)
	return err
}

// remoteHeadRef is where git's followRemoteHEAD records the remote's HEAD
// branch during a fetch (fetchHead removes it again).
const remoteHeadRef = "refs/remotes/" + remoteName + "/HEAD"

// fetchHead is fetch that also returns the store's HEAD branch as the
// remote sent it in the same connection ("" when git did not record it:
// a git older than followRemoteHEAD, an empty store, a HEAD naming no
// branch). The refspecs come from config (-c) because git follows the
// remote HEAD only on a configured-refspec fetch, as the backend's first
// open does (gitbackend openFetch).
//
// Why (devco:D-1149, bug hunt H-410): lore sync asks every org store for
// its HEAD branch (withHeadRefresh), and that was an ls-remote, a second
// connection to the git host per store per sync after this fetch: on a
// laptop reaching its stores over ssh each connection costs its round
// trips and the ssh handshake again.
func fetchHead(ctx context.Context, r Router, dir string) (string, error) {
	remote := "remote." + remoteName + "."
	args := []string{"-c", remote + "followRemoteHEAD=always"}
	for _, spec := range fetchRefspecs {
		args = append(args, "-c", remote+"fetch="+spec)
	}
	args = append(args, "fetch", "--quiet", "--prune", remoteName)
	// a blobless clone (devco:D-1001): new history comes with every blob
	if _, err := netGit(ctx, r, dir, gitbackend.FetchArgsIn(dir, args)...); err != nil {
		return "", err
	}
	return followedHead(ctx, dir), nil
}

// followedHead reads the remote HEAD branch the fetch recorded and removes
// the ref again: no other path makes it, the backend's first open removes
// its own, and a clone opened by an older lore has none ("" when there is
// none, or it names no branch of the store).
func followedHead(ctx context.Context, dir string) string {
	out, err := gitRunEnv(ctx, nil, "-C", dir, "symbolic-ref", "--quiet", remoteHeadRef)
	if err != nil {
		return ""
	}
	_, _ = gitRunEnv(ctx, nil, "-C", dir, "symbolic-ref", "--delete", remoteHeadRef) // best effort: a left ref only names the remote's HEAD
	name, ok := strings.CutPrefix(strings.TrimSpace(out), "refs/remotes/"+remoteName+"/")
	if !ok || name == "" || name == "HEAD" {
		return ""
	}
	return name
}

// headRefreshKey is the context key of withHeadRefresh.
type headRefreshKey struct{}

// withHeadRefresh returns ctx whose fetches ask the remote for the store's
// HEAD branch again (lore sync, store doctor) instead of the one recorded.
func withHeadRefresh(ctx context.Context) context.Context {
	return context.WithValue(ctx, headRefreshKey{}, true)
}

// recordedBranch is the store's HEAD branch the clone's last fetch
// recorded ("" when none).
func recordedBranch(dir string) string {
	b, err := os.ReadFile(filepath.Clean(filepath.Join(gitbackend.StateDirOf(dir), defaultBranchFile)))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// recordFetch writes the fetch stamp and the store's HEAD branch (best
// effort: an empty store has no HEAD) and returns that branch ("" when
// unknown). The branch is asked of the remote (ls-remote, one more
// connection) only when the clone has none recorded or ctx asks for it
// (withHeadRefresh): owner item M-4, a read on a Mac paid one ls-remote
// per org store per command (~3 s each over ssh), for a branch that
// almost never changes.
//
// followed is the HEAD branch the fetch itself brought (fetchHead): when
// git recorded one it is the answer, with no connection at all
// (devco:D-1149); the ls-remote is left for a git that follows no remote
// HEAD, and never for a store with no branch (it would say the same).
func recordFetch(ctx context.Context, r Router, dir string, at time.Time, followed string) string {
	writeState(dir, fetchStampFile, at.UTC().Format(time.RFC3339Nano))
	if followed != "" {
		writeState(dir, defaultBranchFile, followed)
		return followed
	}
	if refresh, _ := ctx.Value(headRefreshKey{}).(bool); !refresh {
		if name := recordedBranch(dir); name != "" {
			return name
		}
	}
	if heads, err := gitRunEnv(ctx, nil, "-C", dir, "for-each-ref", "--count=1", "--format=%(refname)", "refs/remotes/"+remoteName+"/"); err == nil && strings.TrimSpace(heads) == "" {
		return "" // an empty store: no HEAD branch to ask for
	}
	out, err := netGit(ctx, r, dir, "ls-remote", "--symref", "--", remoteName, "HEAD")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, headRefPrefix); ok {
			if name, _, _ := strings.Cut(rest, "\t"); name != "" {
				writeState(dir, defaultBranchFile, name)
				return name
			}
			return ""
		}
	}
	return ""
}

// writeState writes one state file in the clone's .git/lore atomically (a
// unique temp file per writer). Best effort: a failed stamp only means the
// next command fetches again.
func writeState(dir, name, value string) {
	sdir := gitbackend.StateDirOf(dir)
	if os.MkdirAll(sdir, cloneDirMode) != nil {
		return
	}
	f, err := os.CreateTemp(sdir, name+".*.tmp")
	if err != nil {
		return
	}
	tmp := f.Name()
	_, werr := f.WriteString(value)
	cerr := f.Close()
	if errors.Join(werr, cerr, os.Chmod(tmp, cloneFileMode)) != nil || osrename.Rename(tmp, filepath.Join(sdir, name)) != nil {
		_ = os.Remove(tmp) // best effort cleanup of a failed stamp
	}
}

// lastFetch reads the fetch stamp (zero when never fetched).
func lastFetch(dir string) time.Time {
	b, err := os.ReadFile(filepath.Clean(filepath.Join(gitbackend.StateDirOf(dir), fetchStampFile)))
	if err != nil {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(b)))
	if err != nil {
		return time.Time{}
	}
	return t
}
