package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/gitenv"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/model/fspath"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
)

// RemoteName is the remote every store clone uses.
const RemoteName = "origin"

// Ref namespaces.
const (
	headsPrefix   = "refs/heads/"
	trackingRefNS = "refs/remotes/" + RemoteName + "/"
)

// noHooksName is a folder inside the clone's .git/lore that never exists;
// it is the owned clone's core.hooksPath for lore's own git calls (passed
// with -c on each call, never written to the clone's config), so no hook
// runs on lore's commits: lore validates before it writes (D-g).
const noHooksName = "no-hooks"

// pendingBranch is the branch HEAD names between `git init` of a new clone
// and the checkout of the store's branch (the store's default branch is
// known only after the first fetch). A clone whose HEAD still names it was
// cut short and is finished on the next open; it is never committed to.
const pendingBranch = PendingBranch

// PendingBranch is pendingBranch for readers outside this package (a
// clone whose HEAD names it has no branch checked out yet).
const PendingBranch = "lore-clone-pending"

// cloneDirMode is the mode of clone folders: owner only, since a clone of
// an internal store is internal.
const cloneDirMode = 0o700

// branchPattern is a conservative git branch name.
var branchPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]*$`)

// lockSuffix ends a name git refuses as a ref component.
const lockSuffix = ".lock"

// validBranch reports whether name is a branch lore accepts: branchPattern
// plus the git check-ref-format rules that pattern lets through (no "..",
// no empty or dot-led component, no trailing "/" or ".", no component
// ending ".lock"). The name also becomes part of a clone folder
// (<repo>@<branch>), so a refused name is refused before any folder or git
// command sees it rather than failing half way in `git worktree add`.
func validBranch(name string) bool {
	if !branchPattern.MatchString(name) || strings.Contains(name, "..") || strings.HasSuffix(name, ".") {
		return false
	}
	for part := range strings.SplitSeq(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, lockSuffix) {
			return false
		}
	}
	return true
}

// NewOpener returns the store.Opener for ssh, https and http store urls
// (register it under each of Schemes). It needs store.OpenOptions.Home:
// clones live under <home>/stores (CloneDirFor). Scp-like urls must go
// through CanonicalURL first.
func NewOpener(opts ...Option) store.Opener {
	return func(ctx context.Context, u *url.URL, o store.OpenOptions) (store.Backend, error) {
		r, err := RemoteOf(u)
		if err != nil {
			return nil, err
		}
		branch, rest, err := branchOf(u)
		if err != nil {
			return nil, err
		}
		folder, err := rowfs.FolderOf(rest)
		if err != nil {
			return nil, err
		}
		// A pinned branch gets its own clone (<repo>@<branch>): a checkout
		// holds one branch, and the default branch's clone may be open in
		// another process.
		dir, own, err := CloneDirFor(o.Home, r, branch)
		if err != nil {
			return nil, err
		}
		// callOpts is per call: appending to the captured opts would pin
		// every later open of this Opener to the first pinned branch.
		callOpts := opts
		if branch != "" || own {
			callOpts = slices.Clone(opts)
		}
		if branch != "" {
			callOpts = append(callOpts, WithBranch(branch))
		}
		if own {
			callOpts = append(callOpts, withOwnClone())
		}
		if !own && r.isLocal() {
			// a clone made before B3-21 sits at the whole path: move it once
			if err = moveLegacyLocalClone(ctx, o.Home, r, branch, dir); err != nil {
				return nil, err
			}
		}
		remote := gitAddress(r.URL)
		if spelled, ok := build(opts).origins[r.URL]; ok && spelled != "" {
			remote = spelled
		}
		return OpenClone(ctx, remote, dir, folder, o, callOpts...)
	}
}

// OpenClone opens (creating on first use) the store clone of remote at
// dir: a normal git clone with its files checked out, the store lock in
// dir/.git/lore/lock (PathsOf). remote is any url or path git can fetch
// (tests use a local bare repository); NewOpener passes a credential-free
// url (the WithOrigins spelling, else Remote.URL). The first open fetches
// the store: if it cannot be reached then, E_STORE_UNREACHABLE. Later
// opens never touch the network (Sync does).
func OpenClone(ctx context.Context, remote, dir, folder string, o store.OpenOptions, opts ...Option) (*Backend, error) {
	cfg := build(opts)
	bin, err := lookGit(cfg.bin)
	if err != nil {
		return nil, err
	}
	if cfg.branch != "" && !validBranch(cfg.branch) {
		return nil, errs.New(errs.InvalidInput, "git: the branch name is not valid")
	}
	if !filepath.IsAbs(dir) {
		return nil, errs.New(errs.BadPath, "git: the store clone folder must be an absolute path")
	}
	paths := PathsOf(dir)
	if err = checkCloneFolder(paths, cfg.own); err != nil {
		return nil, err
	}
	if NoClone(ctx) && !isDir(filepath.Join(dir, gitDirName)) {
		return nil, errs.New(errs.StoreUnreachable, "git: the store "+remote+" has no clone on this machine yet, and this run makes none (a dry run or a CI read)").
			WithHint("a run that is neither a dry run nor a CI read clones it to " + dir)
	}
	lockOpts := []rowfs.Option{rowfs.WithLockPath(paths.Lock), rowfs.WithLockTimeout(cfg.lockTimeout), rowfs.WithLockTimeout(o.LockTimeout), rowfs.WithAllowNetworkFS(o.AllowNetworkFS)}
	if denied := cloneUnwritable(paths); denied != nil && exists(filepath.Join(dir, gitDirName, headFileName)) {
		// devco:U-4: a clone lore may not write (a read-only lore home, a
		// clone owned by someone else) still reads: no lock, no fetch, no
		// setup; a write answers why and how to fix it
		return openCloneReadOnly(ctx, cfg, bin, remote, dir, folder, o, lockOpts, denied)
	}
	if err = os.MkdirAll(paths.StateDir, cloneDirMode); err != nil {
		return nil, errs.FileIO("create the clone folder", paths.StateDir, err)
	}
	setupRoot, err := rowfs.Open(dir, lockOpts...)
	if err != nil {
		return nil, err
	}
	b := &Backend{cfg: cfg, git: runner{bin: bin, owned: true, noHooks: filepath.Join(paths.StateDir, noHooksName)}, mode: modeClone, readOnly: o.ReadOnly, work: dir}
	b.git.remote = remote // named in --trace lines (run.go)
	if cfg.route != nil { // ONBOARDING 3.4 / Q5: the active setup's ssh route
		b.git.routeArgs, b.git.routeEnv = cfg.route(ctx, remote)
	}
	if cfg.accessNote != nil {
		b.git.accessNote = cfg.accessNote(remote)
	}
	lock, err := setupRoot.Lock(ctx)
	if err != nil {
		return nil, err
	}
	// asked under the lock: no HEAD yet means this open makes the clone,
	// and a failed first clone leaves no folder behind (failedclone.go)
	first := !cfg.own && !exists(filepath.Join(dir, gitDirName, headFileName))
	if err = b.setup(ctx, remote); err != nil && first {
		dropFailedClone(dir)
	}
	if err = releaseKeep(err, lock); err != nil {
		return nil, err
	}
	// chosen once the clone exists (a first open just made it): a person's
	// own clone keeps its replay in the lore home (devco:D-812)
	b.keepAuthorityAt(authorityFileFor(dir, o.Home, cfg.own))
	b.statusAt = statusFileFor(dir, o.Home)
	if b.root, err = rowfs.Open(dir, append(lockOpts, rowfs.WithClock(cfg.now))...); err != nil {
		return nil, err
	}
	if b.folder, err = b.root.Folder(folder); err != nil {
		return nil, err
	}
	b.folder.SetMetaSource(b.sharedFile)
	b.folder.SetFloorSource(cfg.floorFor(remote))
	if err := b.checkMarker(ctx); err != nil {
		return nil, err
	}
	if err := b.dropLiveRefs(ctx); err != nil {
		return nil, err
	}
	return b, nil
}

// cloneUnwritable is the permission error of a clone whose state folder or
// lock file this process may not write (nil when it may, or when the
// failure is anything but a permission one: the normal open reports it).
// Creating the lock file is no change: the store lock creates it anyway.
func cloneUnwritable(p ClonePaths) error {
	if err := os.MkdirAll(p.StateDir, cloneDirMode); err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return errs.FileIO("create the clone state folder", p.StateDir, err)
		}
		return nil
	}
	f, err := os.OpenFile(p.Lock, os.O_RDWR|os.O_CREATE, rowfsLockMode) // #nosec G304 -- lore's own lock path
	if err != nil {
		if errors.Is(err, fs.ErrPermission) {
			return errs.FileIO("take the store lock", p.Lock, err)
		}
		return nil
	}
	_ = f.Close() // a probe: nothing was written
	return nil
}

// rowfsLockMode is the mode the store lock file is made with.
const rowfsLockMode = 0o600

// openCloneReadOnly opens an existing clone lore may not write (denied
// says why): reads work from what the clone holds, nothing is fetched,
// locked or set up, and a write or sync answers E_READ_ONLY_FS naming the
// folder and a fix that works (devco:U-4). Before, every command, reads
// included, failed taking the store lock, and the hint's chmod of the lock
// folder left the read-only lock file inside it as it was.
func openCloneReadOnly(ctx context.Context, cfg config, bin, remote, dir, folder string, o store.OpenOptions, lockOpts []rowfs.Option, denied error) (*Backend, error) {
	b := &Backend{cfg: cfg, git: runner{bin: bin, owned: true}, mode: modeClone, readOnly: true, unwritable: true, work: dir}
	b.keepAuthorityAt(authorityFileFor(dir, o.Home, true)) // lore may not write this clone (devco:D-812)
	b.statusAt = statusFileFor(dir, o.Home)
	b.git.remote = remote
	b.readOnlyErr = unwritableErr(dir, o.Home, denied)
	b.handPending, b.identityRemote = true, remote // set up by the first write lore may make
	out, err := b.git.run(ctx, call{dir: dir, args: []string{"symbolic-ref", "--short", "HEAD"}})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: the store clone is not on a branch", err).
			WithHint("check a branch out in " + dir + " (`git -C " + dir + " switch <branch>`)")
	}
	b.branch = trimmed(out)
	if b.root, err = rowfs.Open(dir, append(lockOpts, rowfs.WithClock(cfg.now))...); err != nil {
		return nil, err
	}
	if b.folder, err = b.root.Folder(folder); err != nil {
		return nil, err
	}
	b.folder.SetMetaSource(b.sharedFile)
	if err := b.checkMarker(ctx); err != nil {
		return nil, err
	}
	return b, nil
}

// unwritableErr is the refusal of a write to a clone lore may not write:
// E_READ_ONLY_FS, wrapping store.ErrReadOnly, with the fix of what blocks
// (denied's hint) and, for a clone under the lore home, the whole home's:
// make it writable, or point LORE_HOME at a writable folder.
func unwritableErr(dir, home string, denied error) error {
	reason := denied.Error()
	var le *errs.Error
	if errors.As(denied, &le) && le.Message != "" {
		reason = le.Message
	}
	hint := errs.PermissionHint(dir)
	if le != nil && le.Hint != "" {
		hint = le.Hint
	}
	if home != "" && !fspath.Same(dir, home) && fspath.Within(dir, home) {
		hint = "lore cannot write its home " + home + ": make it writable (chmod -R u+rwX " + home + "), or point LORE_HOME at a writable folder (a new home has no stores yet: lore setup join --invite <invite> joins them there)"
	}
	return errs.Wrap(errs.ReadOnlyFS, "the store clone "+dir+" is read-only for lore ("+reason+"): reads work, writes and syncs do not", fmt.Errorf("%w: %w", store.ErrReadOnly, denied)).WithHint(hint)
}

// checkCloneFolder refuses a clone folder lore cannot use as it is: a
// folder that holds files but no git clone (lore never clones over a
// person's files), or a .git that is a file (a linked worktree or a
// separate git dir: lore keeps its lock and state in a .git folder). A
// missing or empty folder is fine: the first open makes the clone.
func checkCloneFolder(p ClonePaths, own bool) error {
	st, err := os.Lstat(p.GitDir)
	switch {
	case err == nil && st.IsDir():
		return nil
	case err == nil:
		return errs.New(errs.BadPath, "git: "+p.GitDir+" is a file, not a git folder (a linked worktree or a separate git dir); lore keeps its lock and state in the clone's .git folder").
			WithHint("make a plain clone there (`git clone <url> " + p.Dir + "`), or point lore back at its own clone: lore store use --default <store>")
	case !errors.Is(err, fs.ErrNotExist):
		return errs.FileIO("read", p.GitDir, err)
	}
	if own {
		return errs.New(errs.NotFound, "git: "+p.Dir+" is no longer a git clone (its .git folder is gone)").
			WithHint("clone the store there again, or go back to lore's own clone: lore store use --default <store>")
	}
	entries, err := os.ReadDir(p.Dir)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && len(entries) == 0) {
		return nil
	}
	if err != nil {
		return errs.FileIO("read", p.Dir, err)
	}
	return errs.New(errs.BadPath, "git: "+p.Dir+" holds files but is not a git clone, so lore will not clone the store into it").
		WithHint("move those files away (or remove the folder), then run the command again")
}

// setup makes the clone when it is missing and checks the store's branch
// out when an earlier first open was cut short. The caller holds the
// clone lock, so two processes opening one new store make one clone.
func (b *Backend) setup(ctx context.Context, remote string) error {
	fresh := !exists(filepath.Join(b.work, gitDirName, headFileName))
	if fresh {
		if err := b.initClone(ctx, remote); err != nil {
			return err
		}
	} else if err := b.ensureRemote(ctx, remote); err != nil {
		return err
	}
	// devco:D-1128: a setup or sync run sets each clone up once, not once
	// per folder of it (handgit.go gitSetUpRun)
	run, key := setUpRunOf(ctx), b.setUpKey(remote, true)
	switch {
	case !fresh && run.has(key):
		// another folder of this clone set it up earlier in this run
	case fresh || GitSetUp(ctx):
		// the clone lore makes now gets its hook and driver with it (D-534,
		// owner use pass weak 10), whichever command made it: it is lore's
		// own folder, created at this moment; a read never sets up a clone
		// that already exists (owner bug 6). Its identity too: the clone
		// lore makes now, or an explicit setup or sync.
		if err := b.ensureHandGit(ctx); err != nil {
			return err
		}
		if err := b.ensureCloneIdentity(ctx, remote); err != nil {
			return err
		}
		run.mark(key)
	default:
		b.handPending = true      // a read sets nothing up (owner bug 6); the first write does
		b.identityRemote = remote // a read writes no identity (owner bug 6); the first write does
	}
	branch, err := b.headBranch(ctx) // once per clone while HEAD is the same (clonereads.go)
	if err != nil {
		return errs.Wrap(errs.Internal, "git: the store clone is not on a branch", err).
			WithHint("check a branch out in " + b.work + " (`git -C " + b.work + " switch <branch>`)")
	}
	if b.branch = branch; b.branch == pendingBranch {
		return b.checkout(ctx)
	}
	if b.cfg.branch != "" && b.branch != b.cfg.branch {
		return errs.New(errs.InvalidInput, "git: the store clone "+b.work+" has branch "+b.branch+" checked out, but the store is pinned to "+b.cfg.branch).
			WithHint("switch it back: git -C " + b.work + " switch " + b.cfg.branch)
	}
	return b.adoptPinnedBranch(ctx)
}

// adoptPinnedBranch moves a pinned-branch clone that has no commit yet
// (an earlier open made the branch new because the store lacked it, D3)
// onto the remote branch once the store has it, so the clone does not
// stay a second, empty store under that name (G-CORE-5). Only an unborn,
// clean checkout is touched; an offline fetch leaves it as it is.
func (b *Backend) adoptPinnedBranch(ctx context.Context) error {
	if b.cfg.branch == "" {
		return nil
	}
	h, err := b.head(ctx)
	if err != nil || h != "" {
		return err
	}
	st, err := b.git.run(ctx, call{dir: b.work, args: []string{"status", "--porcelain"}})
	if err != nil || trimmed(st) != "" {
		return err
	}
	if ferr := b.fetch(ctx, b.work); ferr != nil {
		if isOffline(ferr) {
			return nil
		}
		return ferr
	}
	tracking, err := b.resolve(ctx, b.work, trackingRefNS+b.branch)
	if err != nil || tracking == "" {
		return err
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"checkout", "--quiet", "-B", b.branch, trackingRefNS + b.branch}}); err != nil {
		return errs.Wrap(errs.Internal, "git: check out the store branch "+b.branch, err)
	}
	return nil
}

// initClone makes an empty, normal (non-bare) git repository at the clone
// folder with origin and the row attributes, its HEAD on pendingBranch
// until checkout knows the store's branch.
func (b *Backend) initClone(ctx context.Context, remote string) error {
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"init", "--quiet", "--", b.work}}); err != nil {
		return errs.Wrap(errs.Internal, "git: create the store clone", err)
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"symbolic-ref", "HEAD", headsPrefix + pendingBranch}}); err != nil {
		return errs.Wrap(errs.Internal, "git: prepare the store clone", err)
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"remote", "add", "--", RemoteName, remote}}); err != nil {
		return errs.Wrap(errs.Internal, "git: add the store remote", err)
	}
	if b.cloneFilterFor(ctx) == CloneFilterBlobless {
		// store.clone_filter (devco:D-1001): the first fetch (openFetch)
		// brings every commit and tree, and only the blobs it checks out
		if err := b.setPromisor(ctx); err != nil {
			return err
		}
	}
	// devco:D-996: git's own auto gc stays off in the clone (lore's pass,
	// maintain.go, packs it), and a new clone's first pass is a day away
	setGitAutoOff(ctx, b.git, b.work)
	now := time.Now
	if b.cfg.now != nil { // a sharedBackend (PrepareClone) carries no clock
		now = b.cfg.now
	}
	MarkMaintained(b.work, now())
	return nil
}

// ensureAttributes makes sure the clone's .git/info/attributes holds
// lore's row line (a person's own clone, `lore store use`, starts without
// it); other lines are kept. A clone whose config names lore's merge
// driver gets `*.json merge=lore` (handgit.go), any other `*.json
// -merge`: git never merges a row file as text (a text merge of JSON can
// silently produce a wrong row).
func (b *Backend) ensureAttributes() error {
	out, err := os.ReadFile(filepath.Join(b.work, gitDirName, "config"))
	if err == nil && strings.Contains(string(out), "[merge \""+MergeDriverName+"\"]") {
		return b.ensureAttributeLine(rowAttributesDriver, rowAttributesNoDriver)
	}
	return b.ensureAttributeLine(rowAttributesNoDriver, rowAttributesDriver)
}

// ensureRemote points origin at remote when it changed (a moved store, or
// an old config that still held a credential), and adds it when a first
// open was cut short before it. A person's own clone (`lore store use`)
// keeps its own spelling of the same store (and one re-pointed at another
// repository is refused); keepSpelling (the org link code, PrepareClone)
// keeps any spelling of the same store too.
func (b *Backend) ensureRemote(ctx context.Context, remote string) error {
	// the url as configured, not `git remote get-url` (which applies the
	// person's url.<base>.insteadOf rules and so never equals remote)
	// once per clone while .git/config is the same file (clonereads.go)
	cur, set, err := b.originURL(ctx)
	if err != nil {
		return errs.Wrap(errs.Internal, "git: read the store remote", err)
	}
	if set && cur == remote {
		return nil
	}
	defer b.forgetOriginURL() // what follows may change origin
	if !set {
		if _, aerr := b.git.run(ctx, call{dir: b.work, args: []string{"remote", "add", "--", RemoteName, remote}}); aerr != nil {
			return errs.Wrap(errs.Internal, "git: add the store remote", aerr)
		}
		return nil
	}
	if sameStore(cur, remote) && (b.cfg.own || b.cfg.keepSpelling) {
		return nil // the same store spelled another way: the clone's own spelling stays
	} else if b.cfg.own {
		return errs.New(errs.InvalidInput, "git: your clone "+b.work+" now points origin at another repository than the store").
			WithHint("point it back (`git -C " + b.work + " remote set-url origin <store url>`), or go back to lore's own clone: lore store use --default <store>")
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"remote", "set-url", "--", RemoteName, remote}}); err != nil {
		return errs.Wrap(errs.Internal, "git: update the store remote", err)
	}
	if !sameStore(cur, remote) {
		// D-699: another repository, as set-url's carry (RepointOrigin):
		// what the clone knew of the old one must not be read as this one
		// reset, so an empty new repository is filled by the next sync
		return markRepointed(b.work, remote)
	}
	return nil
}

// checkout fetches the store and checks its branch out in a clone whose
// HEAD is still pendingBranch: an existing local branch (unpushed commits
// survive a cut-short open), else the remote branch, else a new branch with
// no commit for an empty store. The branch tracks origin, so a plain
// `git pull` in the clone works.
func (b *Backend) checkout(ctx context.Context) error {
	head, fetchErr := b.openFetch(context.WithValue(ctx, firstOpenKey{}, true), b.work)
	if fetchErr == nil && fetchesNothing(ctx) && !CloneFetched(b.work) {
		// devco:D-1104: a run that fetches nothing (offline, a CI read) knows
		// nothing of a store this clone never fetched; reading the skipped
		// fetch as "the store is empty" would make an empty clone with a
		// new branch of a store that was never reached
		fetchErr = errs.Wrap(errs.Offline, "git: this run fetches nothing, and the store was never fetched here", errOffline)
	}
	if fetchErr != nil && !isOffline(fetchErr) {
		return fetchErr
	}
	if b.branch = b.cfg.branch; b.branch == "" {
		b.branch = DefaultBranch
		if fetchErr == nil {
			b.branch = head
		}
	}
	local, err := b.resolve(ctx, b.work, headsPrefix+b.branch)
	if err != nil {
		return err
	}
	tracking, err := b.resolve(ctx, b.work, trackingRefNS+b.branch)
	if err != nil {
		return err
	}
	if fetchErr != nil && local == "" && tracking == "" {
		if accessRefused(fetchErr) {
			return errs.Wrap(errs.StoreUnreachable, msgAccessRefused, fetchErr).WithHint(HintAccessRefused)
		}
		if NoAccessRecorded(b.work) {
			// D-726: the org link reader already saw the forge refuse
			// this login; the fetch's own text may not say so
			return errs.Wrap(errs.StoreUnreachable, msgAccessRefused, errors.Join(ErrNoAccessRecorded, fetchErr)).WithHint(HintAccessRefused)
		}
		return errs.Wrap(errs.StoreUnreachable, "git: the store has no local copy yet and cannot be reached", fetchErr).
			WithHint("go online once; afterwards the local copy is used")
	}
	return b.switchTo(ctx, local, tracking)
}

// switchTo checks b.branch out from the pending branch: the local branch
// when it has a commit, else a new local branch at the tracking one, else
// the branch with no commit yet. It tracks origin either way, so a plain
// `git pull` in the clone works.
func (b *Backend) switchTo(ctx context.Context, local, tracking string) error {
	var args []string
	switch {
	case local != "":
		args = []string{"checkout", "--quiet", b.branch}
	case tracking != "":
		args = []string{"checkout", "--quiet", "-b", b.branch, trackingRefNS + b.branch}
	default:
		args = []string{"symbolic-ref", "HEAD", headsPrefix + b.branch}
	}
	if _, err := b.git.run(ctx, call{dir: b.work, args: args}); err != nil {
		return errs.Wrap(errs.Internal, "git: check out the store branch "+b.branch, err)
	}
	for _, kv := range [][2]string{{"remote", RemoteName}, {"merge", headsPrefix + b.branch}} {
		if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"config", "branch." + b.branch + "." + kv[0], kv[1]}}); err != nil {
			return errs.Wrap(errs.Internal, "git: set the store branch's upstream", err)
		}
	}
	return nil
}

// remoteHead asks the store which branch its HEAD names; DefaultBranch when
// it cannot say (an empty store).
func (b *Backend) remoteHead(ctx context.Context, dir string) string {
	out, err := b.git.run(ctx, call{dir: dir, args: []string{"ls-remote", "--symref", "--", RemoteName, "HEAD"}})
	if err != nil {
		return DefaultBranch
	}
	for line := range strings.SplitSeq(string(out), "\n") {
		rest, ok := strings.CutPrefix(line, "ref: "+headsPrefix)
		if !ok {
			continue
		}
		if name, _, _ := strings.Cut(rest, "\t"); validBranch(name) {
			return name
		}
	}
	return DefaultBranch
}

// errOffline is the cause of every fetch or push that got no answer.
var errOffline = errors.New("git: the store remote did not answer")

// isOffline reports a remote that could not be reached.
func isOffline(err error) bool { return errors.Is(err, errOffline) }

// msgAccessRefused is the first-clone refusal when the remote answered but
// would not serve this machine (setupe2e v0117: a v0.1.17 store url
// git@github.com:<login>/<repo> fetched with a key of another account, or
// with no key at all). "Go online once" would be wrong advice there: the
// machine is online and the key is the problem. One line, because the
// setup page's startup warning prints only the message's first line; it
// never quotes ssh's own text (that stays in the wrapped cause).
const msgAccessRefused = "git: the store has no local copy yet, and its remote refused this machine's access (the ssh key or GitHub account in use cannot read it, or the repo does not exist)"

// HintAccessRefused is the next step for msgAccessRefused; wire's write
// guards reuse it for a store that could not be opened this way.
const HintAccessRefused = "check which account the key logs in as (`ssh -T git@github.com`); a setup with that store's account (`lore setup`) reaches it through the account's host alias or key"

// accessRefusedText lists the remote answers that mean "reached, but this
// machine may not read it", matched in git's stderr: ssh's publickey
// denial, GitHub's answer for a repo the key's account cannot see (it says
// "not found" rather than "forbidden", by design), and the https forms.
// Anything else (DNS, timeout, connection refused) stays "cannot be reached".
var accessRefusedText = []string{
	"Permission denied (publickey",
	"ERROR: Repository not found",
	"remote: Repository not found",
	"Authentication failed for",
	"The requested URL returned error: 403",
}

// AccessRefused reports whether err (any wrap of a store open or fetch
// error) is a remote that refused this machine's credentials rather than a
// remote that never answered: the caller's next step is the key or account
// (HintAccessRefused), not "go online".
func AccessRefused(err error) bool { return accessRefused(err) }

// accessRefused reports a failed fetch whose remote refused this machine's
// credentials (accessRefusedText), as opposed to a remote that never answered.
func accessRefused(err error) bool {
	if errors.Is(err, ErrNoAccessRecorded) {
		return true
	}
	msg := stderrOf(err)
	return slices.ContainsFunc(accessRefusedText, func(t string) bool { return strings.Contains(msg, t) })
}

// msgMissingRemoteRef is git's text for a fetched ref the remote lacks.
const msgMissingRemoteRef = "couldn't find remote ref"

// fetch updates every tracking branch of the clone (dir is the clone). A failed fetch is errOffline: lore treats any fetch it
// could not complete as "remote unreachable", and nothing local changes.
func (b *Backend) fetch(ctx context.Context, dir string) error {
	if b.openFetchFresh(ctx) {
		return nil // the open's own fetch just brought every head (openFetch)
	}
	return b.runFetch(ctx, dir, storeFetchArgs()...)
}

// storeFetchArgs is fetch's command line, shared with the early fetch of a
// read (StartPrefetch), so both bring the same refs.
func storeFetchArgs() []string {
	return []string{"fetch", "--quiet", "--no-tags", "--prune", "--no-write-fetch-head", "--", RemoteName, headsRefspec, layerRefspec, layerTrashRefspec}
}

// fetchSucceeded is what fetch does after git succeeded, also for a fetch the run made earlier
// (prefetched): the stamp and the remote tip runFetch writes after git.
func (b *Backend) fetchSucceeded(ctx context.Context, dir string) {
	b.stampFetch(ctx, dir)   // RES 3.6: the remote answered (fresh.go)
	b.noteRemoteTip(ctx, "") // remotereset.go: what the remote held, kept past a later prune
	// the fetched layer copies are the remote's own tips again: an epoch
	// adoption's note of the ones it re-made no longer holds (devco:D-1108)
	_ = os.Remove(filepath.Join(PathsOf(dir).StateDir, adoptedLayersName)) // best effort: a stale note only holds a layer one sync longer
}

// runFetch runs one git fetch (args are the whole command line) and maps
// its result the way fetch documents: stamp on success or on a missing
// remote ref, errOffline for any other failure git reported.
func (b *Backend) runFetch(ctx context.Context, dir string, args ...string) error {
	if fetchSkipped(ctx, dir) {
		// LORE_NO_STORE_FETCH: the parent fetched this clone moments ago;
		// a CI read (WithNoFetch, devco O-7): this run reads what is on
		// disk. Either way the tracking refs there are what the store
		// reads, and no stamp is written (nothing was fetched by this
		// process).
		return nil
	}
	// a clone's first fetch is not one the parent of a fix --all child
	// made: the runner lets it through LORE_NO_STORE_FETCH (only)
	_, err := b.git.run(ctx, call{dir: dir, args: args, firstFetch: firstOpenFetch(ctx, dir)})
	if err == nil {
		b.fetchSucceeded(ctx, dir)
		return nil
	}
	if _, ran := exitCode(err); !ran {
		return err // git never ran, or ctx ended
	}
	if strings.Contains(stderrOf(err), msgMissingRemoteRef) {
		b.stampFetch(ctx, dir)
		return nil
	}
	return errs.Wrap(errs.Offline, "git: fetch the store", errors.Join(errOffline, err))
}

// fetchSkipped reports whether this run makes no fetch of the clone at
// dir: a run that fetches nothing (fetchesNothing), or LORE_NO_STORE_FETCH
// (a `lore fix --all` child: the parent fetched every clone once) except
// for the first open of a clone that never fetched: that is no clone the
// parent fetched, so its fetch runs (devco:D-1104: skipping it read the
// store as empty and made an empty clone with a new branch).
func fetchSkipped(ctx context.Context, dir string) bool {
	return fetchesNothing(ctx) || (gitenv.NoStoreFetch(os.Environ()) && !firstOpenFetch(ctx, dir))
}

// firstOpenKey marks the fetch of a clone's first open (checkout).
type firstOpenKey struct{}

// firstOpenFetch reports the fetch of a first open (checkout, the clone's
// HEAD still on the pending branch) of a clone that never fetched: the one
// fetch LORE_NO_STORE_FETCH lets through.
func firstOpenFetch(ctx context.Context, dir string) bool {
	first, _ := ctx.Value(firstOpenKey{}).(bool)
	return first && !CloneFetched(dir)
}

// fetchesNothing reports a run that reaches no remote at all: LORE_OFFLINE,
// LORE_NO_FETCH or a CI read (WithNoFetch). Such a run reads what is on
// disk, and has nothing to read of a store it never fetched.
func fetchesNothing(ctx context.Context) bool {
	return gitenv.NoFetch(os.Environ()) || NoFetch(ctx)
}

// headsRefspec maps every remote branch onto its tracking branch.
const headsRefspec = "+" + headsPrefix + "*:" + trackingRefNS + "*"

// LiveTrackingPrefix + <branch> is where a store branch's v0.1.17 live ref
// (refs/lore/live/<branch> on the remote) is copied inside the store clone;
// wire reads it there (liverows.go liveTrackingPrefix is the same text).
const LiveTrackingPrefix = "refs/lore-remote/" + RemoteName + "/live/"

// liveRefspec maps every live ref of the remote onto LiveTrackingPrefix.
const liveRefspec = "+refs/lore/live/*:" + LiveTrackingPrefix + "*"

// remoteHeadRef is where `remote.<name>.followRemoteHEAD` records the
// remote's HEAD branch during openFetch; it is read and removed at once.
const remoteHeadRef = trackingRefNS + "HEAD"

// FetchScope marks one short sequence of store work (the startup schema
// update of `lore setup web`) in which a store's first-open fetch stands
// in for every later fetch of that store: Sync, the shared-file read
// before a first write, and wire's live-ref fetch (OpenFetchFresh). Why:
// the first open of a v0.1.17 store went to the remote four times in a
// row (fetch, ls-remote, the schema update's sync, the live-ref fetch),
// each a new ssh connection; inside a scope one fetch of every ref serves
// them all. Outside a scope nothing is reused, so an explicit sync always
// fetches; a push ends the reuse (pushed), so a lost race fetches again.
//
// A first-open fetch the remote refused (or that could not reach it) is
// remembered too: a second open of that clone in the same scope gets the
// same error without a new connection. Why: `lore setup web` opens the
// attached stores twice before the page link (the schema update, then the
// page's actor lookup); with a key the remote refuses that was two ssh
// connections, each refused (setupe2e startfetch).
type FetchScope struct {
	mu     sync.Mutex
	failed map[string]error // clone folder -> its refused first-open fetch
}

// fetchScopeKey is FetchScope's context key.
type fetchScopeKey struct{}

// WithFetchScope returns ctx carrying a FetchScope: ctx itself when it
// carries one already (an outer caller's scope covers the inner work too),
// else a new one.
func WithFetchScope(ctx context.Context) context.Context {
	if scopeOf(ctx) != nil {
		return ctx
	}
	return context.WithValue(ctx, fetchScopeKey{}, &FetchScope{})
}

// failedFetch is the error the first-open fetch of dir got earlier in
// scope s, nil when it got none (or s is nil).
func (s *FetchScope) failedFetch(dir string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.failed[dir]
}

// noteFailedFetch records err as dir's first-open fetch failure in s.
func (s *FetchScope) noteFailedFetch(dir string, err error) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed == nil {
		s.failed = map[string]error{}
	}
	s.failed[dir] = err
}

// scopeOf is ctx's FetchScope, nil when it carries none.
func scopeOf(ctx context.Context) *FetchScope {
	s, _ := ctx.Value(fetchScopeKey{}).(*FetchScope)
	return s
}

// openFetch is the first open's only network call: one fetch, over one
// connection, of every branch, every live ref (refs/lore/live/*, which
// wire reads for v0.1.17 stores; dropped again by dropLiveRefs when the
// store turns out not to be one) and the remote's HEAD branch (git's
// followRemoteHEAD, so no separate ls-remote). The refspecs come from
// config (-c) rather than the command line because git follows the
// remote HEAD only on a configured-refspec fetch. head is the remote's
// default branch: DefaultBranch for an empty store, and an ls-remote only
// when the remote has branches but git did not record its HEAD (a git
// older than followRemoteHEAD, or a remote HEAD naming no branch).
func (b *Backend) openFetch(ctx context.Context, dir string) (head string, err error) {
	scope := scopeOf(ctx)
	if ferr := scope.failedFetch(dir); ferr != nil {
		return DefaultBranch, ferr // refused earlier in this scope: no second connection
	}
	remote := "remote." + RemoteName + "."
	args := []string{"-c", remote + "followRemoteHEAD=always", "-c", remote + "fetch=" + headsRefspec, "-c", remote + "fetch=" + liveRefspec, "-c", remote + "fetch=" + layerRefspec, "-c", remote + "fetch=" + layerTrashRefspec,
		"fetch", "--quiet", "--no-tags", "--prune", "--no-write-fetch-head"}
	blobless := partialCloneAt(dir)
	if blobless {
		args = append(args, filterArg) // a blobless clone's first fetch (devco:D-1001)
	}
	err = b.runFetch(ctx, dir, append(args, RemoteName)...)
	if err != nil {
		if isOffline(err) {
			scope.noteFailedFetch(dir, err) // git ran and the remote did not serve it (not a cancelled ctx)
		}
		return DefaultBranch, err
	}
	if blobless {
		if err := b.noteFilterHonoured(ctx); err != nil {
			return DefaultBranch, err
		}
	}
	b.openScope.Store(scope)
	b.openLive = true
	out, serr := b.git.run(ctx, call{dir: dir, args: []string{"symbolic-ref", "--quiet", remoteHeadRef}})
	if serr == nil {
		// remove it again: no other code path ever made it, and a clone
		// opened by an older lore has none.
		if _, derr := b.git.run(ctx, call{dir: dir, args: []string{"symbolic-ref", "--delete", remoteHeadRef}}); derr != nil {
			return DefaultBranch, errs.Wrap(errs.Internal, "git: remove the remote HEAD ref", derr)
		}
		if name, ok := strings.CutPrefix(trimmed(out), trackingRefNS); ok && validBranch(name) {
			return name, nil
		}
	}
	heads, lerr := b.git.run(ctx, call{dir: dir, args: []string{"for-each-ref", "--count=1", "--format=%(refname)", trackingRefNS}})
	if lerr != nil {
		return DefaultBranch, errs.Wrap(errs.Internal, "git: list the fetched branches", lerr)
	}
	if trimmed(heads) == "" {
		return DefaultBranch, nil // an empty store: ls-remote would say the same
	}
	return b.remoteHead(ctx, dir), nil
}

// dropLiveRefs removes the live refs openFetch copied when the store is
// not a v0.1.17 one (its marker is current): before openFetch, only
// wire's v0.1.17 path fetched them, so a migrated store keeps reading no
// live ref, as it did.
func (b *Backend) dropLiveRefs(ctx context.Context) error {
	if !b.openLive || b.marker.Version < rowfs.MarkerFirstStores {
		return nil
	}
	b.openLive = false
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"for-each-ref", "--format=%(refname)", LiveTrackingPrefix}})
	if err != nil {
		return errs.Wrap(errs.Internal, "git: list the live refs", err)
	}
	for ref := range strings.SplitSeq(trimmed(out), "\n") {
		if ref == "" {
			continue
		}
		if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"update-ref", "-d", ref}}); err != nil {
			return errs.Wrap(errs.Internal, "git: remove a live ref", err)
		}
	}
	return nil
}

// openFetchFresh reports whether ctx is the FetchScope this Backend's
// first open fetched under, so that fetch stands in for another one.
func (b *Backend) openFetchFresh(ctx context.Context) bool {
	s := scopeOf(ctx)
	return s != nil && b.openScope.Load() == s
}

// OpenFetchFresh reports whether this Backend's open fetched the remote's
// branches and live refs (LiveTrackingPrefix) inside ctx's FetchScope and
// nothing has been pushed since, so a caller in that scope about to fetch
// a live ref of this clone can skip it.
func (b *Backend) OpenFetchFresh(ctx context.Context) bool { return b.openFetchFresh(ctx) }

// pushed ends the open fetch's reuse: the remote has (or may have, after
// a lost race) moved since.
func (b *Backend) pushed() { b.openScope.Store(nil) }

// resolve returns the commit a ref names, "" when it does not exist.
//
// devco:D-1128 (bug hunt H-390): a full ref name of the clone is read from
// its ref files first (RefFromFiles): a ref that is not there names
// nothing, and a tip the clone already knows names a commit is that
// commit, with no git process. Every folder of a store asks for the same
// tracking and branch tips; where git itself reads that was a `git
// rev-parse` each time.
func (b *Backend) resolve(ctx context.Context, dir, ref string) (string, error) {
	own := dir == b.work && isOID(ref)
	if own && b.knownCommit(ref) {
		return ref, nil // a commit id stays one (clonereads.go): asked once per clone, not per folder
	}
	if own {
		// readers asking the same id at once share one git (H-401)
		wait, done := b.askCommit(ref)
		if wait != nil {
			select {
			case <-wait:
			case <-ctx.Done():
				return "", ctx.Err()
			}
			if b.knownCommit(ref) {
				return ref, nil
			}
		} else {
			defer done()
		}
	}
	fileTip, fromFiles := "", false
	if dir == b.work && strings.HasPrefix(ref, "refs/") {
		fileTip, fromFiles = RefFromFiles(dir, ref)
		switch {
		case fromFiles && fileTip == "":
			return "", nil // no such ref
		case fromFiles && b.knownCommit(fileTip):
			return fileTip, nil
		}
	}
	out, err := b.git.run(ctx, call{dir: dir, args: []string{"rev-parse", "--verify", "--quiet", ref + "^{commit}"}})
	if err != nil {
		if _, ran := exitCode(err); ran {
			return "", nil
		}
		return "", err
	}
	id := trimmed(out)
	if (own && id == ref) || (fromFiles && id == fileTip) {
		b.keepCommitID(id) // the ref's own object is a commit
	}
	return id, nil
}

// head is the worktree's HEAD commit, "" on an unborn branch.
//
// It is read from the clone's ref files when they can answer
// (RefFromFiles): a store Get resolved HEAD per row, ~20 git processes per
// imported task (T-3).
func (b *Backend) head(ctx context.Context) (string, error) {
	if oid, ok := RefFromFiles(b.work, "HEAD"); ok {
		return oid, nil
	}
	return b.resolve(ctx, b.work, "HEAD")
}

// checkMarker reads lore-store.yaml at HEAD. An empty store has no commit
// and passes (its first writer adds the marker), as does one whose commits
// hold only hosting starter files (OV59, adopt.go); a store with commits,
// no marker and other files is not a lore store (store.ErrNotAStore).
func (b *Backend) checkMarker(ctx context.Context) error {
	h, err := b.head(ctx)
	if err != nil || h == "" {
		return err
	}
	raw, ok, kept := b.keptMarker(h) // read once per clone and commit (clonereads.go)
	if !kept {
		name := h + ":" + rowfs.MarkerFile
		blobs, err := b.readBlobs(ctx, []string{name})
		if err != nil {
			return err
		}
		raw, ok = blobs[name]
		b.keepMarker(h, raw, ok)
	}
	if !ok {
		// OV59: a repo holding only hosting starter files (README, LICENSE,
		// .gitignore) is adopted like an empty one; anything else is refused
		// naming the files (adopt.go).
		foreign, ferr := b.foreignFiles(ctx, h)
		if ferr != nil {
			return ferr
		}
		if len(foreign) == 0 {
			return nil
		}
		return notAStore(foreign)
	}
	m, err := rowfs.ParseMarker(raw)
	if err != nil {
		return err
	}
	b.marker = m
	return nil
}

// commitBatch stages the applied files and makes one commit; on failure it
// restores the files and the index, so the batch is none.
func (b *Backend) commitBatch(ctx context.Context, batch Batch, changes []store.Change, applied *rowfs.Applied) error {
	add := append([]string{"add", "--"}, applied.Paths...)
	_, err := b.git.run(ctx, call{dir: b.work, args: add})
	var env []string
	if err == nil {
		// FLAG4: the person's git identity signs the commit when git has
		// one; only without it does lore pass its own (commitEnv).
		env, err = b.commitEnv(ctx, batch.Author)
	}
	if err == nil {
		msg := subjectOf(ctx, batch.Op, changes)
		if own, ok := store.CommitMessage(ctx); ok {
			msg = own // a write path that names its commit (the pick-up of hand edits)
		}
		trailers := store.CommitTrailers(ctx)
		if store.PersonAuthored(ctx) {
			// a person's own change: the batch squash keeps it a commit of
			// its own, so its author survives push mode batch (squashOnto)
			trailers = append(trailers, handEditTrailer)
		}
		_, err = b.git.run(ctx, call{dir: b.work, args: []string{"commit", "--quiet", "--no-verify", "--allow-empty", "-m", b.cfg.withTrailers(ctx, msg, trailers...)}, env: env})
	}
	if err == nil {
		b.noteCommitted(ctx)
		return nil
	}
	undoErr := applied.Undo()
	restage := append([]string{"add", "-A", "--"}, applied.Paths...)
	_, stageErr := b.git.run(ctx, call{dir: b.work, args: restage})
	return errs.Wrap(errs.Internal, "git: commit the batch", errors.Join(err, undoErr, stageErr))
}

// noteCommitted reports the files the commit just made holds
// (store.NoteCommitted, devco D-691): a row rewritten unchanged is not in
// it, a folder's new _meta.json is. A failed listing reports nothing (the
// commit stands; only the write lines fall back to the rows written).
//
// The listing is the roster replay's own (replayCommits of HEAD alone, one
// git process as the diff-tree before it was), and the commit is kept for
// the replay (noteOwnCommit): the read after the write, such as the
// write's render refresh, carries the replay over it in-process instead of
// asking git for the same commit again (devco:D-945, bug hunt H-203).
func (b *Backend) noteCommitted(ctx context.Context) {
	if !store.WantsCommitted(ctx) {
		return
	}
	commits, err := b.replayCommits(ctx, "--root", "-1", "HEAD") // --root: a first commit lists its files whatever log.showRoot says
	if err != nil || len(commits) != 1 {
		return
	}
	c := commits[0]
	noteOwnCommit(b.work, c)
	paths := make([]string, 0, len(c.changes))
	for _, ch := range c.changes {
		paths = append(paths, ch.path)
	}
	store.NoteCommitted(ctx, b.work, paths)
}

// commitIDPattern is a full sha-1 or sha-256 commit id: the only cursor
// form this backend issues.
var commitIDPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// cursorCommit returns the cursor's commit when it names one in this
// clone, "" otherwise (an unknown cursor reads everything).
func (b *Backend) cursorCommit(ctx context.Context, cursor store.Cursor) (string, error) {
	c := string(cursor)
	if !commitIDPattern.MatchString(c) {
		return "", nil
	}
	return b.resolve(ctx, b.work, c)
}

// readCommits is clone-mode Read: `git diff --name-status <cursor> HEAD`
// over the folder's data path, or every file at HEAD for an unknown
// cursor; blobs are read at HEAD, so the rows and the returned cursor are
// one snapshot. Deleted files are not deletes (only tombstones are).
func (b *Backend) readCommits(ctx context.Context, cursor store.Cursor) ([]store.Row, store.Cursor, error) {
	h, err := b.head(ctx)
	if err != nil || h == "" {
		return nil, "", err
	}
	from, err := b.cursorCommit(ctx, cursor)
	if err != nil {
		return nil, "", err
	}
	if from == "" {
		if rows, ok := b.cachedFull(h, store.SharedDocs(ctx)); ok {
			touchKept(b)
			return rows, store.Cursor(h), nil
		}
	}
	// A full read under a table hint (store.WithTables) reads only those
	// tables' files, like rowfs does in repo mode: the identity lookup every
	// command makes listed a store's actors by reading every blob at HEAD,
	// about 4 s per call once a folder held 5,000 rows (devco D-790). A
	// hinted read is partial, so it returns the empty cursor and is not
	// kept as the full read.
	pathspecs, hinted := b.folder.Pathspecs(), false
	tables := store.TablesOf(ctx)
	if from == "" && len(tables) > 0 {
		if rows, ok := b.cachedTables(h, tables, store.SharedDocs(ctx)); ok {
			touchKept(b)
			return rows, "", nil
		}
		pathspecs, hinted = b.folder.TablePathspecs(tables), true
	}
	paths, err := b.changedPaths(ctx, from, h, pathspecs)
	if err != nil {
		return nil, "", err
	}
	names := make([]string, 0, len(paths))
	rels := make(map[string]string, len(paths))
	roots := make(map[string]string, len(paths)) // name ─▶ root-relative path (creditRow)
	// R-5/R-6/R-18: a change no one with authority made is read as its
	// last accepted version, or not at all (authority.go); the holds,
	// trusted blobs and credits are all this read uses, so the saved row
	// view serves it (devco:D-826: no decode of the whole replay when the
	// cache is current)
	auth, err := b.rowAuthorityOf(ctx, h)
	if err != nil {
		// fail closed (devco:D-997): without the replay a held change
		// would be read as accepted
		return nil, "", err
	}
	for _, p := range paths {
		if rel, ok := b.folder.FileRel(p); ok {
			name := h + ":" + p
			if blob, held := auth.heldBlob(p); held {
				if blob == "" {
					continue
				}
				name = blob
			}
			names = append(names, name)
			rels[name], roots[name] = rel, p
		}
	}
	if from == "" && auth != nil {
		// a held removal (a member's `git rm` of a row only an admin may
		// change, devco D-851): ls-tree no longer lists the file, so a full
		// read serves its last accepted version from the hold itself
		listed := make(map[string]bool, len(paths))
		for _, p := range paths {
			listed[p] = true
		}
		for p, rel := range auth.heldIn(b.folder).held { // this folder's own (devco:D-1116)
			blob := auth.trusted[p]
			if blob == "" || listed[p] || (hinted && !slices.Contains(tables, row.Table(tableOfPath(p)))) {
				continue
			}
			names = append(names, blob)
			rels[blob], roots[blob] = rel, p
		}
	}
	// round-6 follow-up: a row held back after the cache already took it
	// (rows cached before this check existed, or a hold a later roster
	// change made) is served again as its accepted version, or hidden
	var hidden []store.Row
	heldDone := func() {}
	if from != "" {
		more, tombs, done, herr := b.heldRecheck(ctx, auth, h, paths)
		if herr != nil {
			return nil, "", herr
		}
		heldDone = done
		for name, p := range more {
			if rel, ok := b.folder.FileRel(p); ok {
				names = append(names, name)
				rels[name], roots[name] = rel, p
			}
		}
		hidden = tombs
	}
	// a full or table read takes each row file the row mirror holds under
	// its blob id from the mirror, and reads and decodes only the others
	// (mirrorRows, devco:D-1130)
	var mirrored mirroredRead
	toRead := names
	if from == "" {
		mirrored = b.mirrorRows(ctx, h, names, rels, roots)
		if len(mirrored.rows) > 0 {
			toRead = make([]string, 0, len(names)-len(mirrored.rows))
			for _, name := range names {
				if _, ok := mirrored.rows[name]; !ok {
					toRead = append(toRead, name)
				}
			}
		}
	}
	blobs, err := b.readBlobs(ctx, toRead)
	if err != nil {
		return nil, "", err
	}
	heldDone()
	if from == "" && !hinted {
		// lore doctor's writer counts take this folder's row files from
		// here, not from a grep of the whole clone (devco:D-1134)
		b.tapWriters(h, pathspecs, paths, blobs)
	}
	rows := make([]store.Row, 0, len(blobs)+len(mirrored.rows)+len(hidden))
	rows = append(rows, hidden...)
	var keep []store.MirrorEntry
	tapOld := from == "" && !hinted
	var old map[string]row.Table // name ─▶ the table of a row OldRows counts (tapOld)
	for _, name := range names {
		if r, ok := mirrored.rows[name]; ok {
			if tapOld {
				if t := rowfs.OldRowTable(rels[name], r.Doc, row.FormatVersion); t != "" {
					old = oldNoted(old, name, t)
				}
			}
			rows = append(rows, auth.creditRow(roots[name], r))
			continue
		}
		doc, ok := blobs[name]
		if !ok || len(doc) > rowfs.MaxFileSize {
			continue
		}
		r, rr, derr := rowfs.DecodeRowFileRow(rels[name], doc)
		if derr != nil {
			continue // reported by Problems
		}
		if tapOld && rr.SourceVersion < row.FormatVersion {
			// a decoded row's SourceVersion is the "_v" it declares: only
			// a row below the format is looked at again, as OldRows does
			if t := rowfs.OldRowTable(rels[name], doc, row.FormatVersion); t != "" {
				old = oldNoted(old, name, t)
			}
		}
		if blob := mirrored.blobOf[name]; blob != "" {
			keep = append(keep, store.MirrorEntry{Path: rels[name], Blob: blob, Row: r})
		}
		rows = append(rows, auth.creditRow(roots[name], r)) // C35: the committer named as the writer
	}
	if mirrored.m != nil {
		_ = mirrored.m.Keep(ctx, keep) // best effort: a read-only cache keeps nothing, the next read decodes again
	}
	if tapOld {
		// lore doctor's old-row counts of an unattached folder take its
		// row files from here, not from disk again (oldrowstap.go,
		// devco:D-1135)
		b.tapOldRows(h, paths, func(name string) bool {
			if _, ok := mirrored.rows[name]; ok {
				return true
			}
			_, ok := blobs[name]
			return ok
		}, old)
	}
	if hinted {
		b.keepTables(h, tables, rows, store.SharedDocs(ctx))
		return rows, "", nil
	}
	if from == "" && !store.PassingRead(ctx) { // a passing read is not kept (store.WithPassingRead, H-284)
		b.keepFull(h, rows, store.SharedDocs(ctx))
	}
	return rows, store.Cursor(h), nil
}

// tablesKey names a table set whatever its order.
func tablesKey(tables []row.Table) string {
	names := make([]string, len(tables))
	for i, t := range tables {
		names[i] = string(t)
	}
	slices.Sort(names)
	return strings.Join(slices.Compact(names), "\x00")
}

// cachedTables is a copy of a read narrowed to tables at commit h, if one
// was kept there (Backend.tableRows); shared hands out the kept documents
// (store.WithSharedDocs).
func (b *Backend) cachedTables(h string, tables []row.Table, shared bool) ([]store.Row, bool) {
	b.fullMu.Lock()
	defer b.fullMu.Unlock()
	if b.tableHead == "" || b.tableHead != h {
		return nil, false
	}
	rows, ok := b.tableRows[tablesKey(tables)]
	if !ok {
		return nil, false
	}
	return copyRows(rows, shared), true
}

// keepTables records rows as the read narrowed to tables at commit h; a
// new commit starts the set again. shared keeps rows' own documents
// (the reader promised never to write them, store.WithSharedDocs).
func (b *Backend) keepTables(h string, tables []row.Table, rows []store.Row, shared bool) {
	b.fullMu.Lock()
	if b.tableHead != h || b.tableRows == nil {
		b.tableHead, b.tableRows = h, map[string][]store.Row{}
	}
	b.tableRows[tablesKey(tables)] = copyRows(rows, shared)
	n := b.keptBytes()
	b.fullMu.Unlock()
	noteKept(b, n) // one budget for every backend's kept reads (keptreads.go)
}

// cachedFull is a copy of the full read at commit h, if the last one was
// read there (Backend.full). Copies, documents too: a caller may change
// what Read returns (storetest: a backend never hands out its own buffer),
// unless shared: the reader promised never to write them
// (store.WithSharedDocs).
func (b *Backend) cachedFull(h string, shared bool) ([]store.Row, bool) {
	b.fullMu.Lock()
	defer b.fullMu.Unlock()
	if b.fullHead == "" || b.fullHead != h {
		return nil, false
	}
	return copyRows(b.fullRows, shared), true
}

// keepFull records rows as the full read at commit h; shared keeps rows'
// own documents (keepTables).
func (b *Backend) keepFull(h string, rows []store.Row, shared bool) {
	b.fullMu.Lock()
	b.fullHead, b.fullRows = h, copyRows(rows, shared)
	n := b.keptBytes()
	b.fullMu.Unlock()
	noteKept(b, n) // one budget for every backend's kept reads (keptreads.go)
}

// copyRows copies rows and, unless shared, their documents: shared rows
// hold the same document bytes, which no one writes (store.WithSharedDocs).
// Why (bug hunt H-277, devco:D-1015): a copy of every document for each
// reader of a 100k-commit store was ~120 MB of lore doctor's memory.
func copyRows(rows []store.Row, shared bool) []store.Row {
	out := make([]store.Row, len(rows))
	for i, r := range rows {
		if !shared {
			r.Doc = append([]byte(nil), r.Doc...)
		}
		out[i] = r
	}
	return out
}

// changedPaths lists the files under pathspecs added or modified between
// from and to (every file at to when from is ""), root-relative.
func (b *Backend) changedPaths(ctx context.Context, from, to string, pathspecs []string) ([]string, error) {
	if b.byProcess(ctx) {
		// each read a git process: cut from the clone's one listing or diff
		// (clonereads.go, devco:D-1112), not one per folder and table
		if paths, ok, err := b.keptChangedPaths(ctx, from, to, pathspecs); err != nil || ok {
			return paths, err
		}
	}
	if from == "" {
		out, err := b.git.run(ctx, call{dir: b.work, args: append([]string{"ls-tree", "-r", "-z", "--name-only", to, "--"}, pathspecs...)})
		if err != nil {
			return nil, errs.Wrap(errs.Internal, "git: list row files", err)
		}
		return splitZ(out), nil
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: append([]string{"diff", "--name-status", "-z", "--no-renames", from, to, "--"}, pathspecs...)})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: diff row files", err)
	}
	return notDeleted(splitZ(out)), nil
}

// keptChangedPaths is changedPaths from the clone's shared reads; ok false
// when they cannot answer it.
func (b *Backend) keptChangedPaths(ctx context.Context, from, to string, pathspecs []string) ([]string, bool, error) {
	if from == "" {
		return b.listedUnder(ctx, to, pathspecs)
	}
	fields, ok, err := b.diffUnder(ctx, from, to, pathspecs)
	if err != nil || !ok {
		return nil, ok, err
	}
	return notDeleted(fields), true, nil
}

// notDeleted is the paths of `git diff --name-status` fields that were not
// removed.
func notDeleted(fields []string) []string {
	var paths []string
	for i := 0; i+1 < len(fields); i += 2 {
		if fields[i] != statusDeleted {
			paths = append(paths, fields[i+1])
		}
	}
	return paths
}

// statusDeleted is `git diff --name-status`'s letter for a removed file.
const statusDeleted = "D"

// missingCommits lists the folder's row files present at the cursor
// commit and absent at HEAD.
func (b *Backend) missingCommits(ctx context.Context, cursor store.Cursor) ([]string, error) {
	from, err := b.cursorCommit(ctx, cursor)
	if err != nil || from == "" {
		return nil, err
	}
	h, err := b.head(ctx)
	if err != nil || h == "" {
		return nil, err
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: append([]string{"diff", "--name-only", "-z", "--no-renames", "--diff-filter=D", from, h, "--"}, b.folder.Pathspecs()...)})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: diff row files", err)
	}
	var missing []string
	for _, p := range splitZ(out) {
		if rel, ok := b.folder.FileRel(p); ok {
			missing = append(missing, rel)
		}
	}
	return missing, nil
}

// exists reports whether path exists.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, fs.ErrNotExist)
}

// BranchParam is the url query parameter that pins the store branch a
// clone checks out (`ssh://git@host/acme/notes?branch=staging`); absent
// follows the remote's default branch. Wire builds it from the `branch:`
// key of .lore/stores.yaml, as it builds rowfs.FolderParam.
const BranchParam = "branch"

// branchCloneSep joins the clone folder and a pinned branch:
// <home>/stores/<owner>/<repo>@<branch>.
const branchCloneSep = "@"

// branchOf takes BranchParam out of u: the branch (validated like
// WithBranch) and a copy of u without it, for rowfs.FolderOf.
func branchOf(u *url.URL) (string, *url.URL, error) {
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return "", nil, errs.New(errs.StoreScheme, "git: the store url query does not parse")
	}
	vals, ok := q[BranchParam]
	if !ok {
		return "", u, nil
	}
	if len(vals) != 1 || !validBranch(vals[0]) {
		return "", nil, errs.New(errs.InvalidInput, "git: the branch name is not valid")
	}
	q.Del(BranchParam)
	rest := *u
	rest.RawQuery = q.Encode()
	return vals[0], &rest, nil
}

// floorFor is the rowfs.FloorSource of a clone of remote (nil without
// WithFolderFloor).
func (c config) floorFor(remote string) rowfs.FloorSource {
	if c.folderFloor == nil {
		return nil
	}
	return func(ctx context.Context) string { return c.folderFloor(ctx, remote) }
}

// sharedFile is the folder's rowfs.MetaSource in clone mode: before a
// folder's first write creates its _meta.json, fetch (best effort: offline
// reads what was fetched last) and return the remote branch's copy of rel,
// so this clone adopts the file `lore org link` or another clone already
// pushed instead of creating a second one. Called from Write, which holds
// the store lock.
func (b *Backend) sharedFile(ctx context.Context, rel string) ([]byte, bool, error) {
	if ferr := b.fetch(ctx, b.work); ferr != nil && !isOffline(ferr) {
		return nil, false, ferr
	}
	name := trackingRefNS + b.branch + ":" + rel
	got, err := b.readBlobs(ctx, []string{name})
	if err != nil {
		return nil, false, err
	}
	doc, ok := got[name]
	return doc, ok, nil
}

// sameStore reports whether two origin urls name the same store (one
// host/path); a url lore cannot parse (a local path) matches only itself.
func sameStore(a, b string) bool {
	if a == b {
		return true
	}
	ra, ea := RemoteOfRaw(a)
	rb, eb := RemoteOfRaw(b)
	return ea == nil && eb == nil && ra.Norm == rb.Norm
}
