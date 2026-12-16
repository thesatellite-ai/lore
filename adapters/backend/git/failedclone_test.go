package git

// failedclone_test.go — devco:D-1104 (bug hunt H-368): a store clone that
// could not be made leaves no folder under the stores folder, a run that
// fetches no store never makes an empty clone of a store it never
// reached, and a reader of a clone that is gone never makes it again.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/gitenv"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/store"
)

// storesDirOf is a lore home's stores folder and the clone folder of
// <owner>/<repo> in it, as CloneDirFor lays them out.
func storesDirOf(t *testing.T, owner, repo string) (stores, dir string) {
	t.Helper()
	stores = filepath.Join(t.TempDir(), "home", StoresDir)
	return stores, filepath.Join(stores, owner, repo)
}

// TestFailedFirstCloneLeavesNoFolder: a store whose remote does not answer
// (here a repository that does not exist) is refused with
// E_STORE_UNREACHABLE and leaves neither its clone folder nor its owner
// folder; a second try is refused the same way and leaves nothing either.
func TestFailedFirstCloneLeavesNoFolder(t *testing.T) {
	t.Parallel()
	stores, dir := storesDirOf(t, "acme", "kb")
	remote := filepath.Join(t.TempDir(), "missing.git")
	for try := 1; try <= 2; try++ {
		b, err := OpenClone(context.Background(), remote, dir, rowfs.FolderRoot, store.OpenOptions{})
		if err == nil {
			_ = b.Close()
			t.Fatalf("try %d: the clone of a missing remote opened", try)
		}
		if !errs.Has(err, errs.StoreUnreachable) {
			t.Fatalf("try %d: err = %v, want E_STORE_UNREACHABLE", try, err)
		}
		if _, serr := os.Stat(dir); !os.IsNotExist(serr) {
			t.Fatalf("try %d: the failed clone left %s (stat: %v)", try, dir, serr)
		}
		if _, serr := os.Stat(filepath.Dir(dir)); !os.IsNotExist(serr) {
			t.Fatalf("try %d: the failed clone left its owner folder %s", try, filepath.Dir(dir))
		}
	}
	if _, err := os.Stat(stores); err != nil {
		t.Fatalf("the stores folder itself must stay: %v", err)
	}
}

// TestFailedFirstCloneKeepsTheOwnerFolderOfAnother: the owner folder stays
// when it holds another store's clone.
func TestFailedFirstCloneKeepsTheOwnerFolderOfAnother(t *testing.T) {
	t.Parallel()
	_, dir := storesDirOf(t, "acme", "kb")
	other := filepath.Join(filepath.Dir(dir), "team")
	if err := os.MkdirAll(filepath.Join(other, gitDirName), 0o700); err != nil {
		t.Fatal(err)
	}
	if b, err := OpenClone(context.Background(), filepath.Join(t.TempDir(), "missing.git"), dir, rowfs.FolderRoot, store.OpenOptions{}); err == nil {
		_ = b.Close()
		t.Fatal("the clone of a missing remote opened")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("the failed clone left %s", dir)
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatalf("the other store's clone went with it: %v", err)
	}
}

// TestNoStoreFetchRunMakesNoEmptyClone: a `lore fix --all` child
// (LORE_NO_STORE_FETCH: the parent fetched the clones that existed) opening
// a store this machine never fetched fetches it for real: before, the
// skipped fetch read as an empty store and the clone was made with a new
// branch and no commit, though the remote holds the store's rows. When
// the store cannot be reached the open is refused and leaves no folder. A
// clone that fetched once opens under the switch without fetching again.
func TestNoStoreFetchRunMakesNoEmptyClone(t *testing.T) {
	remote := buildRemote(t, remoteShape{head: "main"})
	t.Setenv(gitenv.EnvNoStoreFetch, gitenv.On)
	_, gone := storesDirOf(t, "acme", "gone")
	if b, err := OpenClone(context.Background(), filepath.Join(t.TempDir(), "missing.git"), gone, rowfs.FolderRoot, store.OpenOptions{}); err == nil {
		_ = b.Close()
		t.Fatal("a store that cannot be reached opened")
	} else if !errs.Has(err, errs.StoreUnreachable) {
		t.Fatalf("err = %v, want E_STORE_UNREACHABLE", err)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Fatalf("the refused open left %s", gone)
	}
	_, dir := storesDirOf(t, "acme", "kb")
	b, err := OpenClone(context.Background(), remote, dir, rowfs.FolderRoot, store.OpenOptions{})
	if err != nil {
		t.Fatalf("first open under %s: %v", gitenv.EnvNoStoreFetch, err)
	}
	if b.Branch() != "main" || !CloneFetched(dir) {
		t.Fatalf("branch %q, fetched %v: want the remote's main, fetched", b.Branch(), CloneFetched(dir))
	}
	_ = b.Close()
	again, err := OpenClone(context.Background(), remote, dir, rowfs.FolderRoot, store.OpenOptions{})
	if err != nil {
		t.Fatalf("a fetched clone under %s: %v", gitenv.EnvNoStoreFetch, err)
	}
	_ = again.Close()
}

// TestNoFetchReadMakesNoEmptyClone: a read that fetches nothing (a CI
// read, WithNoFetch) refuses the first open of a store this machine never
// fetched instead of making an empty clone with a new branch, and leaves
// no folder.
func TestNoFetchReadMakesNoEmptyClone(t *testing.T) {
	t.Parallel()
	remote := buildRemote(t, remoteShape{head: "main"})
	_, dir := storesDirOf(t, "acme", "kb")
	b, err := OpenClone(WithNoFetch(context.Background()), remote, dir, rowfs.FolderRoot, store.OpenOptions{})
	if err == nil {
		_ = b.Close()
		t.Fatal("a read that fetches nothing opened a store it never fetched")
	}
	if !errs.Has(err, errs.StoreUnreachable) {
		t.Fatalf("err = %v, want E_STORE_UNREACHABLE", err)
	}
	if _, serr := os.Stat(dir); !os.IsNotExist(serr) {
		t.Fatalf("the refused open left %s", dir)
	}
}

// TestReadersNeverMakeAGoneClone: the store lock of a reader
// (TryLockClone) and the maintenance stamp (MarkMaintained) of a clone
// that is gone make no folder: a reader that listed a clone a failed
// first clone then removed must not bring back its empty .git.
func TestReadersNeverMakeAGoneClone(t *testing.T) {
	t.Parallel()
	_, dir := storesDirOf(t, "acme", "kb")
	if _, unlock, err := TryLockClone(context.Background(), dir, time.Second); err == nil {
		unlock()
		t.Fatal("TryLockClone locked a clone that does not exist")
	} else if !errs.Has(err, errs.NotFound) {
		t.Fatalf("err = %v, want E_NOT_FOUND", err)
	}
	MarkMaintained(dir, time.Now())
	if _, err := os.Stat(filepath.Dir(dir)); !os.IsNotExist(err) {
		t.Fatalf("a reader made %s again", filepath.Dir(dir))
	}
}

// TestCloneFetched: only a clone holding a branch or a fetched branch
// (loose or packed) has history; the .git a failed clone left has none.
func TestCloneFetched(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	gitT(t, dir, "init", "--quiet", dir)
	if CloneFetched(dir) {
		t.Fatal("a fresh git init has no history")
	}
	ref := filepath.Join(dir, gitDirName, "refs", "remotes", "origin", "main")
	if err := os.MkdirAll(filepath.Dir(ref), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ref, []byte("0123456789012345678901234567890123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !CloneFetched(dir) {
		t.Fatal("a fetched branch is history")
	}
	packed := t.TempDir()
	gitT(t, packed, "init", "--quiet", packed)
	if err := os.WriteFile(filepath.Join(packed, gitDirName, packedRefsFile), []byte("# pack-refs with: peeled\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !CloneFetched(packed) {
		t.Fatal("packed refs are history")
	}
}
