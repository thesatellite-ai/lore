package orgcfg

// storecheck.go — the F12 check of an org store branch read for links
// (LORE_TEAM_SPEC E10, F12), ported from v0.1.17's stores.CheckTree: a
// repo listed under stores: that holds anything but lore files (a code
// repo) is refused with E_NOT_A_STORE, never read as a store.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/thesatellite-ai/lore/adapters/lorehome"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/repourl"
	"github.com/thesatellite-ai/lore/model/errs"
)

const (
	// storeLoreDir is the old layout's lore folder (<folder>/.lore/).
	storeLoreDir = rowfs.LoreDir
	// maxListedOffenders caps the files the refusal names; the rest are
	// counted ("and 3 more").
	maxListedOffenders = 5
	// hintStoreInit is the refusal's hint (v0.1.17 storeHintInit).
	hintStoreInit = "point stores: at a repo made with `lore store init --name <name> --url <url>`, or remove the entry from <config>"
)

// storeAllowed reports whether one path may exist in a store: the one
// definition, rowfs.StoreFileAllowed.
func storeAllowed(p string) bool { return rowfs.StoreFileAllowed(p) }

// CheckStoreTree is checkStoreTree for callers outside orgcfg (the store
// writers' property test): nil when every file at rev of the clone at dir
// may be in a store, else E_NOT_A_STORE naming the files.
func CheckStoreTree(ctx context.Context, dir, rev, norm, branch string) error {
	return checkStoreTree(ctx, dir, rev, norm, branch)
}

// checkStoreTree refuses a branch tip that holds files a store may not
// (E_NOT_A_STORE naming up to maxListedOffenders of them, and a missing
// marker). A tip of lore files only passes with or without the marker.
func checkStoreTree(ctx context.Context, dir, rev, norm, branch string) error {
	marker, bad, err := scanStoreTree(ctx, dir, rev)
	if err != nil {
		return err
	}
	if len(bad) == 0 || marker {
		// devco R-2: a repo with the store marker is a lore store, and
		// files lore does not own in it (a member's plain-git push) never
		// make it "not a store": that locked every teammate out of the
		// org and told them to remove the org's store. The readers skip
		// such files (rowfs reads row paths only) and `lore sync` names
		// them with the commit that added them (StrayFiles).
		//
		// Lore files only. Without the marker it is a store whose first
		// write went out before lore wrote markers on a first write (a
		// folder's _meta.json in a brand-new repo): it is adopted, not
		// refused, and the next store write adds the marker.
		return nil
	}
	var parts []string
	if !marker {
		parts = append(parts, "no "+storeMarkerFile)
	}
	if len(bad) > 0 {
		parts = append(parts, "it holds non-lore files: "+listOffenders(bad))
	}
	return errs.New(errs.NotAStore, fmt.Sprintf("%s (branch %s) is listed under stores: but is not a lore store (%s)", norm, branch, strings.Join(parts, "; "))).
		WithHint(strings.Replace(hintStoreInit, "<config>", lorehome.Shown()+"/config.yaml", 1))
}

// listOffenders names the first maxListedOffenders paths in full (never
// only their folder: "org/" hid which file lore refused, item 32b) and
// counts the rest.
// storeScan is what scanStoreTree found at one commit of one clone.
type storeScan struct {
	marker bool
	bad    []string
}

// storeScans memoises scanStoreTree by clone and full commit id: the
// files at a commit never change.
var storeScans = struct {
	sync.Mutex
	byKey map[string]storeScan
}{byKey: map[string]storeScan{}}

// maxStoreScans bounds storeScans (a long-lived process sees many tips).
const maxStoreScans = 64

// scanStoreTree lists the files at rev of the clone at dir: whether the
// store marker is there, and the files a store may not hold (sorted). It
// reads the listing as it goes and keeps only those, and memoises the
// answer for a full commit id. Why (bug hunt H-277, devco:D-1015): every
// org links read split the whole recursive listing (a string per row
// file) and the git memo kept the listing for the rest of the run: ~25 MB
// of lore doctor's memory at 100k commits, ten times that at 1M.
//
// Bug hunt H-385 (devco:D-1123): every lore command still listed every
// path of a 1.25M-row store once (~90 MB of listing, held whole: lore
// doctor peaked at ~465 MB of heap in its first two seconds). The answer
// is kept per clone in the lore home (keptStoreScan, by commit); a later
// commit is brought up to date from the tree diff, and a listing that
// must be read is streamed from git.
func scanStoreTree(ctx context.Context, dir, rev string) (bool, []string, error) {
	key := dir + "\x00" + rev
	full := fullOID(rev)
	if full {
		storeScans.Lock()
		sc, ok := storeScans.byKey[key]
		storeScans.Unlock()
		if ok {
			return sc.marker, sc.bad, nil
		}
	}
	keep := ""
	if full {
		keep = storeScanFile(dir)
	}
	sc, err := scanStoreTreeKept(ctx, dir, rev, keep)
	if err != nil {
		return false, nil, err
	}
	if full {
		storeScans.Lock()
		if len(storeScans.byKey) >= maxStoreScans {
			clear(storeScans.byKey)
		}
		storeScans.byKey[key] = sc
		storeScans.Unlock()
	}
	return sc.marker, sc.bad, nil
}

// storeScanFormat is the layout and the rules of a keptStoreScan
// (storeAllowed): bump it when either changes.
const storeScanFormat = 1

// storeScanMaxChanges is the most changed paths a kept scan is brought up
// to date with; past it the whole listing is read again.
const storeScanMaxChanges = 50_000

// storeScanMaxBad is the most stray files a kept scan holds (a code repo
// listed as a store has thousands; it is refused anyway, and read again).
const storeScanMaxBad = 1000

// StoreScanCacheDir is the folder under the lore home's cache that keeps
// one scanStoreTree answer per store clone.
const StoreScanCacheDir = "storescan"

// keptStoreScan is a scanStoreTree answer kept for one clone.
type keptStoreScan struct {
	Format int      `json:"format"`
	Commit string   `json:"commit"`
	Marker bool     `json:"marker"`
	Bad    []string `json:"bad"`
}

// storeScansRead counts the whole listings scanStoreTreeKept read, for
// the tests.
var storeScansRead atomic.Int64

// storeScanFile is where the answer for the clone dir is kept:
// <lore home>/cache/storescan/<folder>-<hash of its path>.json. Only a
// clone inside the lore home (the store clones lore makes) is kept; ""
// for any other folder (a clone a person keeps elsewhere is listed, as a
// stream, each time) and when the lore home cannot be read. Never in the
// clone (devco:D-812).
func storeScanFile(dir string) string {
	home, err := lorehome.Resolve()
	if err != nil || home.Source == lorehome.FromFallback {
		return ""
	}
	abs, err := filepath.Abs(dir)
	if err != nil || !strings.HasPrefix(filepath.Clean(abs), filepath.Clean(home.Dir)+string(filepath.Separator)) {
		return ""
	}
	sum := sha256.Sum256([]byte(filepath.Clean(abs)))
	return filepath.Join(home.Dir, "cache", StoreScanCacheDir, filepath.Base(abs)+"-"+hex.EncodeToString(sum[:8])+".json")
}

// scanStoreTreeKept is the scan at rev, from the kept answer in keep ("":
// none): as kept at the same commit, brought up to date from the tree diff
// of the kept commit, or read whole (streamed) and kept.
func scanStoreTreeKept(ctx context.Context, dir, rev, keep string) (storeScan, error) {
	k := readStoreScan(keep)
	if k != nil && k.Commit == rev {
		return storeScan{marker: k.Marker, bad: k.Bad}, nil
	}
	if k != nil {
		if sc, ok := storeScanMoved(ctx, dir, k, rev); ok {
			writeStoreScan(keep, rev, sc)
			return sc, nil
		}
	}
	sc, err := storeScanWhole(ctx, dir, rev)
	if err != nil {
		return storeScan{}, err
	}
	writeStoreScan(keep, rev, sc)
	return sc, nil
}

// storeScanMoved brings the kept scan k to rev through the tree diff of
// its commit; false when the diff cannot be read (the kept commit is
// gone) or is past storeScanMaxChanges.
func storeScanMoved(ctx context.Context, dir string, k *keptStoreScan, rev string) (storeScan, bool) {
	out, err := gitRun(ctx, "-C", dir, "diff-tree", "-r", "-z", "--no-renames", "--name-status", k.Commit, rev)
	if err != nil {
		return storeScan{}, false
	}
	parts := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if len(parts)/2 > storeScanMaxChanges {
		return storeScan{}, false
	}
	bad := map[string]bool{}
	for _, p := range k.Bad {
		bad[p] = true
	}
	sc := storeScan{marker: k.Marker}
	for i := 0; i+1 < len(parts); i += 2 {
		status, p := parts[i], parts[i+1]
		gone := strings.HasPrefix(status, "D")
		if p == storeMarkerFile {
			sc.marker = !gone
		}
		switch {
		case gone:
			delete(bad, p)
		case !storeAllowed(p):
			bad[p] = true
		}
	}
	for p := range bad {
		sc.bad = append(sc.bad, p)
	}
	sort.Strings(sc.bad)
	return sc, true
}

// storeScanWhole reads the whole listing at rev from git as a stream,
// keeping only the marker and the stray files.
func storeScanWhole(ctx context.Context, dir, rev string) (storeScan, error) {
	storeScansRead.Add(1)
	var sc storeScan
	err := gitStreamZ(ctx, func(p string) {
		switch {
		case p == storeMarkerFile:
			sc.marker = true
		case !storeAllowed(p):
			sc.bad = append(sc.bad, p)
		}
	}, "-C", dir, "ls-tree", "-r", "-z", "--name-only", rev)
	if err != nil {
		return storeScan{}, err
	}
	sort.Strings(sc.bad)
	return sc, nil
}

// readStoreScan is the answer kept in p (nil: none, unreadable or of
// another format).
func readStoreScan(p string) *keptStoreScan {
	if p == "" {
		return nil
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil
	}
	var k keptStoreScan
	if json.Unmarshal(raw, &k) != nil || k.Format != storeScanFormat || !fullOID(k.Commit) {
		return nil
	}
	return &k
}

// writeStoreScan keeps sc at commit in p (written whole, then renamed; a
// failure only costs the next command a listing). A scan with more than
// storeScanMaxBad stray files is not kept.
func writeStoreScan(p, commit string, sc storeScan) {
	if p == "" || len(sc.bad) > storeScanMaxBad {
		return
	}
	raw, err := json.Marshal(keptStoreScan{Format: storeScanFormat, Commit: commit, Marker: sc.marker, Bad: sc.bad})
	if err != nil || os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), filepath.Base(p)+".tmp-*")
	if err != nil {
		return
	}
	_, werr := tmp.Write(raw)
	cerr := tmp.Close()
	if werr != nil || cerr != nil || os.Rename(tmp.Name(), p) != nil {
		_ = os.Remove(tmp.Name())
	}
}

// eachZ calls fn with each non-empty NUL-terminated name of out, without
// a slice of them all.
func eachZ(out string, fn func(string)) {
	for out != "" {
		p, rest, _ := strings.Cut(out, "\x00")
		if p != "" {
			fn(p)
		}
		out = rest
	}
}

func listOffenders(bad []string) string {
	if len(bad) <= maxListedOffenders {
		return strings.Join(bad, ", ")
	}
	return strings.Join(bad[:maxListedOffenders], ", ") + fmt.Sprintf(" and %d more", len(bad)-maxListedOffenders)
}

// StrayFile is a file in a store that lore does not own (a path no store
// writer makes), with the commit that added it.
type StrayFile struct {
	// Path is the file, slash separated from the store's top.
	Path string
	// Commit is the short id of the commit that added it, Author / Email
	// its git author ("" when git cannot say).
	Commit, Author, Email string
}

// String names the file and who added it.
func (s StrayFile) String() string {
	if s.Commit == "" {
		return s.Path
	}
	return fmt.Sprintf("%s (added in commit %s by %s <%s>)", s.Path, s.Commit, s.Author, s.Email)
}

// StrayFiles lists the files at rev of the clone at dir that a store may
// not hold (storeAllowed); the first maxListedOffenders carry the commit
// that added them (one git call each). A repo without the store marker is not asked
// (checkStoreTree refuses it).
func StrayFiles(ctx context.Context, dir, rev string) []StrayFile {
	_, bad, err := scanStoreTree(ctx, dir, rev)
	if err != nil {
		return nil
	}
	var strays []StrayFile
	for _, p := range bad {
		s := StrayFile{Path: p}
		if len(strays) < maxListedOffenders {
			if log, lerr := gitRun(ctx, "-C", dir, "log", "-1", "--diff-filter=A", "--format=%h%x1f%an%x1f%ae", rev, "--", p); lerr == nil {
				if f := strings.Split(strings.TrimSpace(log), "\x1f"); len(f) == 3 {
					s.Commit, s.Author, s.Email = f[0], f[1], f[2]
				}
			}
		}
		strays = append(strays, s)
	}
	return strays
}

// LocalStrays is StrayFiles of the store url's clone on this machine at
// branch ("" = its default branch), with the clone's folder; nothing when
// the store has no local copy.
func (g *GitLinks) LocalStrays(ctx context.Context, url, branch string) ([]StrayFile, string) {
	norm, err := repourl.NormalizeStore(url)
	if err != nil {
		return nil, ""
	}
	dir := g.cloneDirOf(norm)
	if lastFetch(dir).IsZero() {
		return nil, ""
	}
	if branch == "" {
		branch = g.DefaultBranch(ctx, norm)
	}
	tip, ok := branchTip(ctx, dir, branch)
	if !ok {
		return nil, ""
	}
	if _, merr := gitRun(ctx, "-C", dir, "cat-file", "-e", tip+":"+storeMarkerFile); merr != nil {
		return nil, ""
	}
	return StrayFiles(ctx, dir, tip), dir
}
