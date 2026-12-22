package git

// devco:D-1128 (bug hunt H-390): lore sync and lore render on a store of
// many folders and branch layers, where every git read is a process (no
// gitfast Session reads the clone, LORE_GIT_FAST=0): the work of the one
// clone is done once per command, not once per folder or per layer ref.
// Before: ~3,450 git processes for one lore sync of a store of 21 folders
// and 65 layers (each folder's sync pushed the whole store's layers with
// two `git rev-parse` per layer ref, set the clone up again and asked git
// what the first folder's sync had settled), ~20 `git cat-file --batch`
// for each read of every folder.

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/store"
)

// perCloneStore makes a remote and a clone of it with a note in each of
// folders and n branch layers in the root folder, every layer pushed.
func perCloneStore(t *testing.T, folders []string, layers int) (remote, dir string) {
	t.Helper()
	remote = newRemote(t, true)
	dir = filepath.Join(t.TempDir(), "c")
	g := newGen(t)
	ctx := context.Background()
	for _, f := range folders {
		b, err := OpenClone(ctx, remote, dir, f, store.OpenOptions{})
		if err != nil {
			t.Fatalf("open %s: %v", f, err)
		}
		write(t, b, store.Change{Row: g.row(newID(t), "a note of "+f, hlc.HLC{})})
		if f == rowfs.FolderRoot {
			for i := range layers {
				layerWrite(t, b, layerKey(fmt.Sprintf("feat/x%02d", i)), store.Change{Row: g.row(newID(t), fmt.Sprintf("branch note %d", i), hlc.HLC{})})
			}
		}
		syncOK(t, b)
		if err := b.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return remote, dir
}

// openFolders opens every folder of the clone at dir with opts.
func openFolders(t *testing.T, ctx context.Context, remote, dir string, folders []string, opts ...Option) []*Backend {
	t.Helper()
	var out []*Backend
	for _, f := range folders {
		b, err := OpenClone(ctx, remote, dir, f, store.OpenOptions{}, opts...)
		if err != nil {
			t.Fatalf("open %s: %v", f, err)
		}
		t.Cleanup(func() { _ = b.Close() })
		out = append(out, b)
	}
	return out
}

// gitLines is the number of git command lines the counting wrapper logged.
func gitLines(count func(string) int) int { return count("\n") }

func TestFolderSyncsOfOneCloneShareItsGitD1128(t *testing.T) {
	t.Parallel()
	folders := []string{rowfs.FolderRoot, "alpha", "beta", "gamma", "delta"}
	const layers = 6
	remote, dir := perCloneStore(t, folders, layers)
	bin, count, reset := countingGit(t)
	// a lore sync: the clone is set up for plain git (one merge driver),
	// each folder synced in turn, the first fetching for all (wire's
	// storePush reuses that fetch: WithFetchedClone)
	ctx := WithGitSetUp(context.Background())
	reset()
	bs := openFolders(t, ctx, remote, dir, folders, WithGit(bin), WithHandGit(HandGit{Driver: "lore merge-driver %O %A %B"}))
	if n := count("--get merge." + MergeDriverName + ".name"); n > 1 {
		t.Errorf("opening %d folders of one clone in one sync run read the merge driver %d times, want once per clone", len(folders), n)
	}
	g := newGen(t)
	write(t, bs[1], store.Change{Row: g.row(newID(t), "a new note to send", hlc.HLC{})})

	reset()
	first, err := bs[0].SyncWith(ctx, SyncOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Pushed || first.Others["alpha"].Sent != 1 {
		t.Fatalf("the first folder's sync sent %+v, want alpha's note", first)
	}
	if n := count("rev-parse --verify --quiet refs/lore/layer/") + count("rev-parse --verify --quiet refs/lore-remote/origin/layer/"); n > 0 {
		t.Errorf("the sync asked git for %d layer refs one by one, want them in one listing (%d layers)", n, layers)
	}
	reset()
	fctx := WithFetchedClone(ctx, bs[0].Dir())
	for _, b := range bs[1:] {
		rep, err := b.SyncWith(fctx, SyncOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Folder != b.folder.Name() || rep.Pushed || rep.Received != 0 || rep.Sent != 0 || len(rep.Refused) > 0 {
			t.Errorf("folder %s after the clone was synced: %+v, want nothing sent, received or refused", b.folder.Name(), rep)
		}
	}
	if n := gitLines(count); n > 0 {
		raw, _ := os.ReadFile(filepath.Join(filepath.Dir(bin), "calls.log"))
		t.Errorf("syncing %d more folders of a clone the first folder's sync settled ran %d git processes, want none:\n%s", len(bs)-1, n, raw)
	}

	// a write after the clone settled: the next folder's sync sends it
	write(t, bs[2], store.Change{Row: g.row(newID(t), "a note written after the sync", hlc.HLC{})})
	rep, err := bs[2].SyncWith(fctx, SyncOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Pushed || rep.Sent != 1 {
		t.Errorf("a folder's sync after a write in this run: %+v, want the note sent", rep)
	}
	if remoteTip, local := gitT(t, dir, "rev-parse", "refs/remotes/origin/"+testBranch), gitT(t, dir, "rev-parse", "HEAD"); remoteTip != local {
		t.Errorf("after the run the clone's HEAD %s is not on the remote (%s)", local, remoteTip)
	}
}

// TestLayerPushListsTipsOnceD1128: the layer push of a sync reads every
// layer ref and its fetched copy from one listing, and still sends a
// layer that moved and leaves the others.
func TestLayerPushListsTipsOnceD1128(t *testing.T) {
	t.Parallel()
	remote, dir := perCloneStore(t, []string{rowfs.FolderRoot}, 5)
	bin, count, reset := countingGit(t)
	bs := openFolders(t, context.Background(), remote, dir, []string{rowfs.FolderRoot}, WithGit(bin))
	b := bs[0]
	g := newGen(t)
	key := layerKey("feat/x03")
	layerWrite(t, b, key, store.Change{Row: g.row(newID(t), "one more branch note", hlc.HLC{})})
	reset()
	rep, err := b.LayerPush(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{key.Ref()}; !slices.Equal(rep.Pushed, want) {
		t.Errorf("pushed %v, want only the layer that moved %v", rep.Pushed, want)
	}
	if n := count("rev-parse"); n > 0 {
		t.Errorf("the layer push ran %d git rev-parse, want the tips from its one listing", n)
	}
	if n := count("for-each-ref"); n != 1 {
		t.Errorf("the layer push listed the layer refs %d times, want once", n)
	}
	if local, fetched := gitT(t, dir, "rev-parse", key.Ref()), gitT(t, dir, "rev-parse", trackingOf(key.Ref())); local != fetched {
		t.Errorf("after the push the layer is %s here and %s on the remote", local, fetched)
	}
}

// keptBatchHeld is an idle limit no pause of a slow or stopped test runner
// reaches: a test that counts the clone's kept cat-file processes holds
// them open with it (devco:D-1181).
const keptBatchHeld = time.Hour

// setKeptBatchIdle sets how long a kept cat-file process waits for its next
// read, for the rest of the test. The test must not be parallel: the limit
// is the package's. A process already running takes it at its next read.
func setKeptBatchIdle(t *testing.T, d time.Duration) {
	t.Helper()
	was := keptBatchIdle
	keptBatchIdle = d
	t.Cleanup(func() { keptBatchIdle = was })
}

// keptBatchesOf is the clone's kept cat-file processes.
func keptBatchesOf(b *Backend) []*keptBatch {
	cr := b.shared()
	cr.mu.Lock()
	defer cr.mu.Unlock()
	return slices.Collect(maps.Values(cr.batches))
}

// endKeptBatches ends the clone's kept processes at the end of a test that
// held them open.
func endKeptBatches(t *testing.T, b *Backend) {
	t.Helper()
	t.Cleanup(func() {
		for _, kb := range keptBatchesOf(b) {
			kb.close()
		}
	})
}

// TestFolderReadsShareOneCatFileD1128: every folder's row read of one
// clone goes to the clone's one kept `git cat-file --batch`, with the same
// rows as each folder's own process, and the process ends when reads stop.
func TestFolderReadsShareOneCatFileD1128(t *testing.T) {
	folders := []string{rowfs.FolderRoot, "alpha", "beta", "gamma"}
	remote, dir := perCloneStore(t, folders, 0)
	bin, count, reset := countingGit(t)
	setKeptBatchIdle(t, keptBatchHeld) // however long the runner pauses between two folders

	reset()
	got := cloneFolderRows(t, remote, dir, folders, map[string]store.Cursor{}, WithGit(bin))
	if n := count("cat-file --batch"); n != 1 {
		t.Errorf("reading %d folders of one clone started %d git cat-file --batch, want the clone's one", len(folders), n)
	}
	b := b0(t, remote, dir)
	endKeptBatches(t, b)
	kept := keptBatchesOf(b)
	if len(kept) == 0 {
		t.Fatal("no kept cat-file process")
	}
	// one more read of each process, now with a short idle limit: with no
	// read after it the process ends by itself (the wait below only bounds
	// a process that never ends)
	setKeptBatchIdle(t, time.Millisecond)
	head := gitT(t, dir, "rev-parse", "HEAD")
	for _, kb := range kept {
		if _, err := kb.read(context.Background(), []string{head}, map[string][]byte{}); err != nil {
			t.Fatalf("the kept cat-file process ended while it was held open: %v", err)
		}
	}
	const endWait = 30 * time.Second
	deadline := time.Now().Add(endWait)
	for _, kb := range kept {
		for !kb.gone() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if !kb.gone() {
			t.Errorf("the kept cat-file process still runs %s after the last read", endWait)
		}
	}

	// the same rows as each read running its own process
	keptBatchOff = true
	defer func() { keptBatchOff = false }()
	reset()
	want := cloneFolderRows(t, remote, dir, folders, map[string]store.Cursor{}, WithGit(bin))
	if n := count("cat-file --batch"); n < len(folders) {
		t.Fatalf("with no kept process the folders started %d cat-file, want one each at least", n)
	}
	for _, f := range folders {
		if !slices.Equal(got[f], want[f]) {
			t.Errorf("folder %q read through the kept process:\n%s\nwith its own:\n%s", f, strings.Join(got[f], "\n"), strings.Join(want[f], "\n"))
		}
	}
}

// TestKeptCatFileAnswersMissingNamesD1128: reads through the kept process
// share it; a name that names nothing is absent from the result, as from
// git's own process.
func TestKeptCatFileAnswersMissingNamesD1128(t *testing.T) {
	t.Setenv("LORE_GIT_FAST", "0")     // a small read: gitfast would answer it in process
	setKeptBatchIdle(t, keptBatchHeld) // the reads below count its processes
	remote, dir := perCloneStore(t, []string{rowfs.FolderRoot}, 0)
	bin, count, reset := countingGit(t)
	head := gitT(t, dir, "rev-parse", "HEAD")
	found := []string{head + ":" + rowfs.MarkerFile, head}
	reset()
	b := openFolders(t, context.Background(), remote, dir, []string{rowfs.FolderRoot}, WithGit(bin))[0]
	endKeptBatches(t, b)
	for range 3 {
		got, err := b.readBlobs(context.Background(), found)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || len(got[found[0]]) == 0 || len(got[found[1]]) == 0 {
			t.Fatalf("read %d names, got %d", len(found), len(got))
		}
	}
	if n := count("cat-file --batch"); n != 1 {
		t.Errorf("an open and three reads started %d cat-file processes, want the kept one", n)
	}
	withMiss := append([]string{head + ":no/such/file.json"}, found...)
	got, err := b.readBlobs(context.Background(), withMiss)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got[withMiss[0]]; ok || len(got) != 2 {
		t.Errorf("a name that names nothing: %d results, want the 2 found ones only", len(got))
	}
	if n := count("cat-file --batch"); n != 1 {
		t.Errorf("a read with a name that names nothing started a cat-file of its own (%d in all), want the kept one", n)
	}
}

// TestKeptCatFileFollowsAReplacedCloneD1128: a clone replaced at the same
// path (a store moved to a new url, a fresh clone) is read as it is now,
// never through the process started on the old one.
func TestKeptCatFileFollowsAReplacedCloneD1128(t *testing.T) {
	t.Setenv("LORE_GIT_FAST", "0")
	remote, dir := perCloneStore(t, []string{rowfs.FolderRoot}, 0)
	b := openFolders(t, context.Background(), remote, dir, []string{rowfs.FolderRoot})[0]
	head := gitT(t, dir, "rev-parse", "HEAD")
	if _, err := b.readBlobs(context.Background(), []string{head + ":" + rowfs.MarkerFile}); err != nil {
		t.Fatal(err)
	}
	// another copy of the store with one more commit replaces the clone
	other := filepath.Join(t.TempDir(), "other")
	gitT(t, filepath.Dir(other), "clone", "-q", remote, other)
	if err := os.WriteFile(filepath.Join(other, "extra.txt"), []byte("new in the replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitT(t, other, "add", "extra.txt")
	gitT(t, other, "commit", "-q", "-m", "one more")
	newHead := gitT(t, other, "rev-parse", "HEAD")
	if err := os.Rename(dir, dir+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, dir); err != nil {
		t.Fatal(err)
	}
	got, err := b.readBlobs(context.Background(), []string{newHead + ":extra.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if string(got[newHead+":extra.txt"]) != "new in the replacement" {
		t.Errorf("the replaced clone's new file read as %q", got[newHead+":extra.txt"])
	}
}

// TestResolveReadsRefFilesD1128: a ref of the clone is read from its ref
// files once git said its tip is a commit; a ref that is not there costs
// no git process; the answers are git's.
func TestResolveReadsRefFilesD1128(t *testing.T) {
	t.Parallel()
	remote, dir := perCloneStore(t, []string{rowfs.FolderRoot}, 1)
	bin, count, reset := countingGit(t)
	b := openFolders(t, context.Background(), remote, dir, []string{rowfs.FolderRoot}, WithGit(bin))[0]
	ctx := context.Background()
	refs := []string{trackingRefNS + testBranch, "refs/heads/" + testBranch, layerKey("feat/x00").Ref(), trackingRefNS + "no-such-branch"}
	want := map[string]string{}
	for _, r := range refs {
		out, err := tryGit(t, dir, "rev-parse", "--verify", "--quiet", r+"^{commit}")
		if err != nil {
			out = ""
		}
		want[r] = out
	}
	for round := range 3 {
		reset()
		for _, r := range refs {
			got, err := b.resolve(ctx, dir, r)
			if err != nil {
				t.Fatal(err)
			}
			if got != want[r] {
				t.Errorf("round %d: resolve(%s) = %q, git says %q", round, r, got, want[r])
			}
		}
		if round > 0 && count("rev-parse") > 0 {
			t.Errorf("round %d asked git again for tips it already knew (%d rev-parse)", round, count("rev-parse"))
		}
	}
	reset()
	if got, _ := b.resolve(ctx, dir, trackingRefNS+"another-missing"); got != "" || count("rev-parse") > 0 {
		t.Errorf("a missing ref: %q with %d rev-parse, want \"\" and none", got, count("rev-parse"))
	}
}

// b0 opens the clone's root folder plainly (its shared reads).
func b0(t *testing.T, remote, dir string) *Backend {
	t.Helper()
	return openFolders(t, context.Background(), remote, dir, []string{rowfs.FolderRoot})[0]
}

// TestSameCommitNeedsNoGitD1128: a commit the clone knows compared with
// itself (ancestry, shared history, commits between) and a clone with no
// merge in progress answer with no git process, as git answers them; a
// merge in progress is still found.
func TestSameCommitNeedsNoGitD1128(t *testing.T) {
	t.Parallel()
	remote, dir := perCloneStore(t, []string{rowfs.FolderRoot}, 0)
	bin, count, reset := countingGit(t)
	b := openFolders(t, context.Background(), remote, dir, []string{rowfs.FolderRoot}, WithGit(bin))[0]
	ctx := context.Background()
	h, err := b.resolve(ctx, dir, "refs/heads/"+testBranch)
	if err != nil || h == "" {
		t.Fatalf("head: %q %v", h, err)
	}
	reset()
	if ok, err := b.isAncestor(ctx, h, h); err != nil || !ok {
		t.Errorf("isAncestor(h, h) = %v %v", ok, err)
	}
	if ok, err := b.sharesHistory(ctx, h, h); err != nil || !ok {
		t.Errorf("sharesHistory(h, h) = %v %v", ok, err)
	}
	if n, err := b.countCommits(ctx, h, h); err != nil || n != 0 {
		t.Errorf("countCommits(h, h) = %d %v", n, err)
	}
	if err := b.recoverMerge(ctx); err != nil {
		t.Fatal(err)
	}
	if n := gitLines(count); n > 0 {
		raw, _ := os.ReadFile(filepath.Join(filepath.Dir(bin), "calls.log"))
		t.Errorf("same-commit answers and a clone with no merge ran %d git processes:\n%s", n, raw)
	}
	if !noMergeHead(dir) {
		t.Fatal("a clone with no MERGE_HEAD file")
	}
	if err := os.WriteFile(filepath.Join(dir, gitDirName, "MERGE_HEAD"), []byte(h+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if noMergeHead(dir) {
		t.Error("a MERGE_HEAD file was not seen")
	}
}

// TestKeptCatFileNeverAnswersTheIndexD1128: a read of an index stage
// (":0:<path>", what settling a conflicted row reads) between index
// changes sees the index as it is now, never as a running cat-file read
// it first (the kept process answers only names of fixed content).
func TestKeptCatFileNeverAnswersTheIndexD1128(t *testing.T) {
	t.Setenv("LORE_GIT_FAST", "0")
	remote, dir := perCloneStore(t, []string{rowfs.FolderRoot}, 0)
	b := openFolders(t, context.Background(), remote, dir, []string{rowfs.FolderRoot})[0]
	head := gitT(t, dir, "rev-parse", "HEAD")
	p := filepath.Join(dir, "staged.txt")
	for _, body := range []string{"first", "second", "third"} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		gitT(t, dir, "add", "staged.txt")
		// a fixed-content read first, so a kept process is running
		if _, err := b.readBlobs(context.Background(), []string{head + ":" + rowfs.MarkerFile}); err != nil {
			t.Fatal(err)
		}
		got, err := b.readBlobs(context.Background(), []string{":0:staged.txt"})
		if err != nil {
			t.Fatal(err)
		}
		if string(got[":0:staged.txt"]) != body {
			t.Fatalf("the index holds %q, the read gave %q", body, got[":0:staged.txt"])
		}
	}
}
