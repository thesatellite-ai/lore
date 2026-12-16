package git

// blobless.go — blobless store clones (store growth SG-3b, devco:D-1001).
//
//	store.clone_filter: blob:none (WithCloneFilter) ─► a NEW clone gets the
//	    promisor config (initClone) and its first fetch --filter=blob:none
//	    (openFetch): every commit and tree, only the blobs it checks out
//	server ignores the filter ─► a tip blob came anyway: the promisor config is
//	    dropped again, the clone is a full one (noteFilterHonoured)
//	every later fetch in a partial clone ─► --no-filter (runOnce), so a
//	    clone only ever lacks blobs older than itself
//	readBlobs / Prefetch ─► the missing blobs of a read fetched in ONE
//	    request (fetchMissing), never one lazy fetch per blob; offline the
//	    read fails with E_OFFLINE (MissingObject)
//
// A clone made before the setting stays as it is: a full clone cannot drop
// its blobs in place, and nothing needs it to.

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thesatellite-ai/lore/adapters/gitfast"
	"github.com/thesatellite-ai/lore/logic/branchlayer"
	"github.com/thesatellite-ai/lore/logic/gitenv"
	"github.com/thesatellite-ai/lore/logic/yamlerr"
	"github.com/thesatellite-ai/lore/model/errs"
)

// Values of store.clone_filter (WithCloneFilter).
const (
	// CloneFilterNone makes full clones: every blob of the history (the
	// default until every machine runs a lore that reads partial clones).
	CloneFilterNone = "none"
	// CloneFilterBlobless makes blobless clones: every commit and tree,
	// blobs fetched when a read needs them.
	CloneFilterBlobless = "blob:none"
)

// ValidCloneFilter reports whether v is a value store.clone_filter takes.
func ValidCloneFilter(v string) bool { return v == CloneFilterNone || v == CloneFilterBlobless }

// WithCloneFilter sets the filter a NEW store clone's first fetch uses
// (store.clone_filter): CloneFilterBlobless makes a blobless clone, any
// other value a full one. An existing clone keeps what it is.
func WithCloneFilter(filter string) Option { return func(c *config) { c.cloneFilter = filter } }

// noFilterArg is the fetch option that overrides a partial clone's
// default filter, so new history comes with every blob.
const noFilterArg = "--no-filter"

// filterArg is the first fetch's option in a blobless clone.
const filterArg = "--filter=" + CloneFilterBlobless

// gitConfigFile is a clone's config file under its .git folder.
const gitConfigFile = "config"

// partialCloneAt reports whether the clone whose work tree (or .git
// folder's parent) is dir is a partial clone.
func partialCloneAt(dir string) bool {
	return gitfast.PartialClone(filepath.Join(dir, gitDirName, gitConfigFile))
}

// IsPartialClone reports whether the store clone at dir is blobless (a
// partial clone whose old blobs are fetched on demand). lore store show,
// doctor and prefetch name it.
func IsPartialClone(dir string) bool { return partialCloneAt(dir) }

// withNoFilter adds --no-filter right after the fetch subcommand of args
// unless args already name a filter. args may start with -c pairs.
func withNoFilter(args []string) []string {
	at := -1
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-C" || a == "-c":
			i++
		case strings.HasPrefix(a, "-"):
		case a == "fetch":
			at = i
		default:
			return args
		}
		if at >= 0 {
			break
		}
	}
	if at < 0 {
		return args
	}
	for _, a := range args[at+1:] {
		if a == "--" {
			break
		}
		if a == noFilterArg || strings.HasPrefix(a, "--filter") || a == "--stdin" {
			return args // a filter chosen on purpose, or a fetch of named objects
		}
	}
	return slices.Concat(args[:at+1], []string{noFilterArg}, args[at+1:])
}

// setPromisor writes what `git clone --filter=blob:none` writes into a
// new clone's config: origin is the promisor remote, blob:none its filter.
func (b *Backend) setPromisor(ctx context.Context) error {
	for _, kv := range [][2]string{
		{"core.repositoryformatversion", "1"},
		{"remote." + RemoteName + ".promisor", "true"},
		{"remote." + RemoteName + ".partialclonefilter", CloneFilterBlobless},
	} {
		if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"config", "--local", kv[0], kv[1]}}); err != nil {
			return errs.Wrap(errs.Internal, "git: make the store clone blobless", err)
		}
	}
	return nil
}

// dropPromisor turns a clone whose remote ignored the filter back into a
// full clone: without a promisor pack every object was fetched, and a
// promisor config would only make later reads ask a remote for objects it
// will never have.
func (b *Backend) dropPromisor(ctx context.Context) error {
	for _, k := range []string{"remote." + RemoteName + ".promisor", "remote." + RemoteName + ".partialclonefilter"} {
		if _, err := b.git.run(ctx, call{dir: b.work, args: []string{"config", "--local", "--unset-all", k}}); err != nil {
			if _, ran := exitCode(err); !ran {
				return errs.Wrap(errs.Internal, "git: make the store clone a full clone", err)
			}
		}
	}
	return nil
}

// noteFilterHonoured runs after a blobless clone's first fetch, before
// the checkout: a remote that honoured the filter sent no blob at all, so
// a blob of the fetched tip already in the clone means the remote ignored
// it (a server without filter support: git prints "filtering not
// recognized by server, ignoring" and sends everything). The clone then
// becomes a full one again, so nothing later takes it for blobless. An
// empty store, or a tip with no file, keeps the config: what it fetches
// later comes with --no-filter.
func (b *Backend) noteFilterHonoured(ctx context.Context) error {
	if !partialCloneAt(b.work) {
		return nil
	}
	heads, err := b.git.run(ctx, call{dir: b.work, args: []string{"for-each-ref", "--count=1", "--format=%(objectname)", trackingRefNS}})
	if err != nil {
		return errs.Wrap(errs.Internal, "git: list the fetched branches", err)
	}
	tip := trimmed(heads)
	if tip == "" {
		return nil
	}
	files, err := b.git.run(ctx, call{dir: b.work, args: []string{"ls-tree", "-r", "--format=%(objecttype) %(objectname)", tip}})
	if err != nil {
		return errs.Wrap(errs.Internal, "git: list the fetched files", err)
	}
	for line := range strings.SplitSeq(string(files), "\n") {
		oid, ok := strings.CutPrefix(line, typeBlob+" ")
		if !ok {
			continue
		}
		missing, merr := b.missingBlobs(ctx, []string{oid})
		if merr != nil {
			return merr
		}
		if len(missing) == 0 {
			return b.dropPromisor(ctx) // the remote sent the blob: it ignored the filter
		}
		return nil
	}
	return nil
}

// missingBlobs lists, among oids, the objects this clone does not hold,
// without fetching any (GIT_NO_LAZY_FETCH): one cat-file run.
func (b *Backend) missingBlobs(ctx context.Context, oids []string) ([]string, error) {
	if len(oids) == 0 {
		return nil, nil
	}
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"cat-file", "--batch-check=%(objectname)"}, env: []string{noLazyFetchEnv},
		stdin: []byte(strings.Join(oids, "\n") + "\n")})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: check which blobs the clone holds", err)
	}
	var missing []string
	for line := range strings.SplitSeq(string(out), "\n") {
		if oid, ok := strings.CutSuffix(strings.TrimSpace(line), " "+catFileMissing); ok {
			missing = append(missing, oid)
		}
	}
	return missing, nil
}

// fetchMissing fetches the objects oids from the promisor remote in one
// request (what git's own lazy fetch sends, for all of them at once).
// Offline (LORE_OFFLINE / LORE_NO_FETCH) it fetches nothing and returns
// nil: the read that follows reports each missing blob as E_OFFLINE.
func (b *Backend) fetchMissing(ctx context.Context, oids []string) error {
	if len(oids) == 0 || gitenv.NoFetch(os.Environ()) || NoFetch(ctx) {
		return nil
	}
	_, err := b.git.run(ctx, call{dir: b.work, args: []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--recurse-submodules=no", filterArg, "--stdin", RemoteName},
		stdin: []byte(strings.Join(oids, "\n") + "\n")})
	if err != nil {
		if _, ran := exitCode(err); !ran {
			return err
		}
		return errs.Wrap(errs.Offline, "git: fetch "+strconv.Itoa(len(oids))+" old version(s) the blobless store clone lacks", err).
			WithHint("run it again online; `lore sync` checks the store can be reached")
	}
	return nil
}

// PrefetchResult is what Prefetch did.
type PrefetchResult struct {
	// Partial is false for a full clone: nothing to fetch.
	Partial bool
	// Missing is how many blobs of the history the clone lacked; Fetched
	// how many it holds now of those.
	Missing int
	Fetched int
}

// Prefetch fetches every blob of the store's history the clone lacks, in
// one request, so every history read works offline afterwards (`lore
// store prefetch`, and before `lore store set-url` pushes the whole
// history to another remote). A full clone does nothing.
func (b *Backend) Prefetch(ctx context.Context) (PrefetchResult, error) {
	if !partialCloneAt(b.work) {
		return PrefetchResult{}, nil
	}
	if gitenv.NoFetch(os.Environ()) || NoFetch(ctx) {
		return PrefetchResult{Partial: true}, errs.New(errs.Offline, "git: fetching the versions a blobless store clone lacks needs the network, and "+gitenv.EnvOffline+" / "+gitenv.EnvNoFetch+" is set").
			WithHint("run it again online")
	}
	missing, err := b.missingInHistory(ctx)
	if err != nil {
		return PrefetchResult{Partial: true}, err
	}
	res := PrefetchResult{Partial: true, Missing: len(missing)}
	if err := b.fetchMissing(ctx, missing); err != nil {
		return res, err
	}
	left, err := b.missingInHistory(ctx)
	if err != nil {
		return res, err
	}
	res.Fetched = res.Missing - len(left)
	if len(left) > 0 {
		return res, errs.New(errs.StoreUnreachable, "git: the store's remote did not send "+strconv.Itoa(len(left))+" old version(s) this blobless clone lacks").
			WithHint("check the remote still has the history (`lore doctor`), then run it again")
	}
	return res, nil
}

// missingInHistory lists every object reachable from the clone's refs
// that the clone does not hold (rev-list prints them as "?<oid>").
func (b *Backend) missingInHistory(ctx context.Context) ([]string, error) {
	out, err := b.git.run(ctx, call{dir: b.work, args: []string{"rev-list", "--objects", "--missing=print", "--all"}, env: []string{noLazyFetchEnv}})
	if err != nil {
		return nil, errs.Wrap(errs.Internal, "git: list what the blobless store clone lacks", err)
	}
	var missing []string
	for line := range strings.SplitSeq(string(out), "\n") {
		if oid, ok := strings.CutPrefix(strings.TrimSpace(line), "?"); ok && oid != "" {
			missing = append(missing, oid)
		}
	}
	return missing, nil
}

// cloneFilterKey is WithCloneFilterOverride's context key.
type cloneFilterKey struct{}

// WithCloneFilterOverride makes a clone that ctx's open creates use
// filter instead of store.clone_filter (`lore store reclone --filter`).
func WithCloneFilterOverride(ctx context.Context, filter string) context.Context {
	return context.WithValue(ctx, cloneFilterKey{}, filter)
}

// cloneFilterFor is the filter a new clone gets: the override ctx
// carries, else the opener's (WithCloneFilter), else store.clone_filter of
// the lore home the clone is made in.
func (b *Backend) cloneFilterFor(ctx context.Context) string {
	if f, ok := ctx.Value(cloneFilterKey{}).(string); ok && f != "" {
		return f
	}
	if b.cfg.cloneFilter != "" {
		return b.cfg.cloneFilter
	}
	return cloneFilterOfHome(b.work)
}

// LocalOnlyCommits counts the commits a store clone holds that its remote
// does not and that no commit the remote holds stands for (LocalOnlyWork):
// `lore store reclone` refuses a clone where it is not 0, since a new
// clone would not have them.
func (b *Backend) LocalOnlyCommits(ctx context.Context) (int, error) {
	w, err := b.LocalOnlyWork(ctx)
	return len(w.Commits), err
}

// Fetch updates the clone's copies of the remote's branch and layer refs
// (nothing local changes): `lore store reclone` reads what the remote
// holds now before it judges the clone's own work (devco:D-1108).
func (b *Backend) Fetch(ctx context.Context) error { return b.fetch(ctx, b.work) }

// replacedTips is the old tip of every history rewrite (compaction,
// re-signing, undo) on tip's first-parent line that the clone holds,
// newest first: each one reaches the history that rewrite replaced.
func (b *Backend) replacedTips(ctx context.Context, tip string) []string {
	var old []string
	for len(old) < 64 {
		e, cp, err := b.findCheckpoint(ctx, tip)
		if err != nil || e == "" || cp.OldTip == "" || slices.Contains(old, cp.OldTip) || !b.hasCommit(ctx, cp.OldTip) {
			break
		}
		old = append(old, cp.OldTip)
		tip = cp.OldTip
	}
	return old
}

// onReplacedHistory reports whether commit reaches a commit of a history a
// rewrite replaced: one an old tip (replacedTips) reaches and head, on the
// new history, does not. A layer that only shares commits the rewrite kept
// as they were is not on it.
func (b *Backend) onReplacedHistory(ctx context.Context, commit, head string, old []string) bool {
	for _, o := range old {
		bases, err := b.lines(ctx, "compare with the replaced history", "merge-base", "--all", commit, o)
		if err != nil {
			continue
		}
		for _, mb := range bases {
			if in, aerr := b.isAncestor(ctx, mb, head); aerr == nil && !in {
				return true
			}
		}
	}
	return false
}

// LocalCommit is one commit of a store clone's own work (LocalWork).
type LocalCommit struct {
	ID      string
	Subject string
}

// LocalWork is what a store clone holds that its remote does not.
type LocalWork struct {
	// Commits are the clone's own work, newest first: commits on a local
	// branch or layer ref that nothing fetched reaches and no commit the
	// remote holds stands for.
	Commits []LocalCommit
	// Replaced counts the commits on local refs that a history rewrite of
	// the store (a compaction or a re-signing, a newer epoch) replaced:
	// the archived old history holds them, or a re-made commit on the
	// remote has their tree and dates. A new clone loses nothing of them.
	Replaced int
	// NewEpoch is true when the fetched store branch is on a newer epoch
	// than the clone's own (a rewrite the clone has not adopted yet).
	NewEpoch bool
}

// LocalOnlyWork is what a new clone of the store would not have
// (`lore store reclone` refuses while Commits is not empty). Why
// (devco:D-1108, bug hunt H-372): after the store's history was rewritten
// to a new epoch, every commit of a clone still on the old epoch is
// unreachable from what it fetched, so a count of those named thousands
// of commits the remote "does not have" although the remote holds each
// one re-made (same tree, same dates) or archived (refs/lore-archive/,
// the checkpoint's old tip); only the commits left after taking those
// away are the person's own work.
func (b *Backend) LocalOnlyWork(ctx context.Context) (LocalWork, error) {
	local := []string{"--branches", "--glob=" + branchlayer.RefPrefix + "*", "--glob=" + branchlayer.TrashPrefix + "*"}
	fetched := []string{"--glob=" + trackingRefNS + "*", "--glob=" + LayerTrackingPrefix + "*", "--glob=" + LayerTrashTrackingPrefix + "*"}
	var w LocalWork
	all, err := b.lines(ctx, "count the clone's unpushed commits", append(append([]string{"rev-list", "--count"}, local...), append([]string{"--not"}, fetched...)...)...)
	if err != nil {
		return LocalWork{}, err
	}
	total := 0
	if len(all) == 1 {
		if total, err = strconv.Atoi(all[0]); err != nil {
			return LocalWork{}, errs.Wrap(errs.Internal, "git: count the clone's unpushed commits", err)
		}
	}
	if total == 0 {
		return w, nil
	}
	// the archived old tips of every rewrite on the fetched branch's line
	// the clone holds: what they reach is history the remote archived
	var old []string
	if remote, rerr := b.resolve(ctx, b.work, trackingRefNS+b.branch); rerr == nil && remote != "" {
		if h, herr := b.head(ctx); herr == nil && h != "" {
			w.NewEpoch = b.epochAt(ctx, remote) > b.epochAt(ctx, h)
		}
		old = b.replacedTips(ctx, remote)
	}
	mine, err := b.lines(ctx, "list the clone's unpushed commits", append(append([]string{"log", "--format=%H%x00%T%x00%at%x00%ct%x00%s"}, local...), append(append([]string{"--not"}, fetched...), old...)...)...)
	if err != nil {
		return LocalWork{}, err
	}
	// a re-made commit keeps its tree and dates: the remote's commits the
	// clone does not share, by that key
	remade := map[string]bool{}
	if len(mine) > 0 {
		theirs, terr := b.lines(ctx, "list the remote's re-made commits", append(append([]string{"log", "--format=%T%x00%at%x00%ct"}, fetched...), append([]string{"--not"}, local...)...)...)
		if terr != nil {
			return LocalWork{}, terr
		}
		for _, k := range theirs {
			remade[k] = true
		}
	}
	for _, l := range mine {
		f := strings.SplitN(l, "\x00", 5)
		if len(f) < 4 {
			continue
		}
		if remade[f[1]+"\x00"+f[2]+"\x00"+f[3]] {
			continue
		}
		c := LocalCommit{ID: f[0]}
		if len(f) == 5 {
			c.Subject = f[4]
		}
		w.Commits = append(w.Commits, c)
	}
	w.Replaced = total - len(w.Commits)
	return w, nil
}

// OwnClone reports whether b is a person's own clone (`lore store use`):
// lore never removes or remakes it.
func (b *Backend) OwnClone() bool { return b.cfg.own }

// RecloneCarried are the files a remade clone takes over from the clone it
// replaces (`lore store reclone`): under .git/lore the remote tip lore saw
// (so a store deleted and made again is still noticed), this machine's
// claims and when it first saw each teammate's; in .git the saved roster
// replay, so the new clone judges the same history without reading every
// old version again.
var RecloneCarried = []string{
	filepath.Join(gitDirName, StateDirName, remoteTipName),
	filepath.Join(gitDirName, StateDirName, "held.json"),
	filepath.Join(gitDirName, StateDirName, "signals-seen.json"),
	filepath.Join(gitDirName, authorityFile),
	filepath.Join(gitDirName, authorityFile+authorityRowsSuffix),
	filepath.Join(gitDirName, authorityFile+authorityViewSuffix),
}

// RemoteResetMarked reports whether lore marked the clone at dir as
// pointing at a store deleted and made again: such a clone is never
// remade, its state is what keeps the old rows from being pushed.
func RemoteResetMarked(dir string) bool {
	return exists(filepath.Join(dir, gitDirName, StateDirName, remoteResetName))
}

// ReplacedClonesName is ReplacedClonesDir under the lore home's cache folder.
const ReplacedClonesName = replacedClonesDir

// ReplacedClonesDir is where `lore store reclone` keeps a replaced clone
// (<home>/cache/replaced-clones), outside the stores folder so no command takes
// it for a clone; SweepOldClones removes each a week later.
func ReplacedClonesDir(home string) string {
	return filepath.Join(home, homeCacheDir, replacedClonesDir)
}

// replacedClonesDir is ReplacedClonesDir's folder name under the cache folder.
const replacedClonesDir = "replaced-clones"

// OldCloneKeep is how long a replaced clone is kept.
const OldCloneKeep = 7 * 24 * time.Hour

// SweepOldClones removes the replaced clones under ReplacedClonesDir(home)
// older than OldCloneKeep (by the folder's modification time, which the
// move set). It returns the folders removed.
func SweepOldClones(home string, now time.Time) ([]string, error) {
	root := ReplacedClonesDir(home)
	ents, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, errs.FileIO("list the replaced store clones", root, err)
	}
	var gone []string
	for _, e := range ents {
		info, ierr := e.Info()
		if ierr != nil || !e.IsDir() || now.Sub(info.ModTime()) < OldCloneKeep {
			continue
		}
		p := filepath.Join(root, e.Name())
		if rerr := os.RemoveAll(p); rerr != nil {
			return gone, errs.FileIO("remove a replaced store clone", p, rerr)
		}
		gone = append(gone, p)
	}
	return gone, nil
}

// homeConfigFile is the lore home's machine settings file.
const homeConfigFile = "config.yaml"

// cloneFilterDoc is the part of config.yaml cloneFilterOfHome reads.
type cloneFilterDoc struct {
	Store struct {
		CloneFilter string `yaml:"clone_filter"`
	} `yaml:"store"`
}

// cloneFilterOfHome is store.clone_filter of the lore home a clone at dir
// lives in (<home>/stores/...): what every path that makes a clone without
// an explicit filter uses, the org link code's PrepareClone included. A
// clone outside a stores folder, an unreadable file or a value lore does
// not take is a full clone (lore config check reports a bad value; wire
// refuses it before any open).
func cloneFilterOfHome(dir string) string {
	home, ok := storesHomeOf(dir)
	if !ok {
		return CloneFilterNone
	}
	raw, err := os.ReadFile(filepath.Join(home, homeConfigFile)) // #nosec G304 -- the lore home's own settings file
	if err != nil {
		return CloneFilterNone
	}
	var doc cloneFilterDoc
	if yamlerr.Decode(raw, &doc, yamlerr.Lenient) != nil {
		return CloneFilterNone
	}
	if v := strings.TrimSpace(doc.Store.CloneFilter); ValidCloneFilter(v) {
		return v
	}
	return CloneFilterNone
}

// storesHomeOf is the lore home whose stores folder holds the clone at
// dir (<home>/stores/…), ok false when dir is under no stores folder.
func storesHomeOf(dir string) (home string, ok bool) {
	for d := filepath.Dir(dir); ; {
		parent := filepath.Dir(d)
		if filepath.Base(d) == StoresDir {
			return parent, true
		}
		if parent == d {
			return "", false
		}
		d = parent
	}
}

// FetchArgsIn is args (a git fetch command line) as a fetch in the clone
// at dir must run: in a blobless clone with --no-filter, so new history
// comes with every blob. Every fetch into a store clone that does not go
// through a Backend (the org link code, wire's live-ref fetch) passes its
// arguments through it; a fetch without them would bring commits whose
// blobs a later --no-filter fetch never asks for again.
func FetchArgsIn(dir string, args []string) []string {
	if !partialCloneAt(dir) {
		return args
	}
	return withNoFilter(args)
}

// adoptedLayersName is the file, under the clone's StateDir, of the
// fetched layer copies an epoch adoption re-made (noteAdoptedLayers).
const adoptedLayersName = "epoch-adopted-layers"

// adoptedLayer is one fetched layer copy an epoch adoption re-made: the
// tip the remote held (on the replaced history) and the re-made tip the
// clone put in its place.
type adoptedLayer struct{ remote, now string }

// noteAdoptedLayers records, for every fetched layer copy an epoch
// adoption moved (moved, out of refs before the move), the remote's tip:
// the remote still holds that old-history tip until the rewriter moves it,
// so the layer push of any folder of this clone holds the layer instead
// of leasing on the re-made copy (devco:D-1108). The next successful
// fetch removes the file (fetchSucceeded): the fetched copies are the
// remote's own tips again and the push judges those. Best effort: without
// the file the push is refused as before and the next sync holds it.
func (b *Backend) noteAdoptedLayers(refs, moved map[string]string) {
	var lines []string
	for _, ref := range slices.Sorted(maps.Keys(moved)) {
		if strings.HasPrefix(ref, LayerTrackingPrefix) || strings.HasPrefix(ref, LayerTrashTrackingPrefix) {
			lines = append(lines, ref+" "+refs[ref]+" "+moved[ref])
		}
	}
	p := filepath.Join(PathsOf(b.work).StateDir, adoptedLayersName)
	if len(lines) == 0 {
		_ = os.Remove(p) // best effort (above)
		return
	}
	_ = os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600) // best effort (above)
}

// adoptedLayers reads noteAdoptedLayers' file: fetched copy ─▶ entry.
func (b *Backend) adoptedLayers() map[string]adoptedLayer {
	raw, err := os.ReadFile(filepath.Join(PathsOf(b.work).StateDir, adoptedLayersName)) // #nosec G304 -- lore's own clone state
	if err != nil {
		return nil
	}
	out := map[string]adoptedLayer{}
	for l := range strings.SplitSeq(string(raw), "\n") {
		if f := strings.Fields(l); len(f) == 3 {
			out[f[0]] = adoptedLayer{remote: f[1], now: f[2]}
		}
	}
	return out
}
