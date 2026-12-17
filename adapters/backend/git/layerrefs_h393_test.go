package git

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/branchlayer"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/store"
)

// TestLayerListReadsRefFilesD1131 is devco:D-1131 (bug hunt H-393): where
// git itself reads, every folder of a store clone listed its branch layer
// refs with a `git for-each-ref` of its own and read each layer commit's
// facts with a `git log -1`, again for every folder and every listing: a
// code branch's first note started 175 git processes on a store of the
// measured shape A. The layer refs are read from the clone's ref files
// now, with the same answer git's listing gives (loose, packed, local,
// fetched, trashed), and a layer commit's facts once per clone.
func TestLayerListReadsRefFilesD1131(t *testing.T) {
	remote := newRemote(t, true)
	b := clone(t, remote)
	g := newGen(t)
	ctx := context.Background()
	write(t, b, store.Change{Row: g.row(newID(t), "seed", hlc.HLC{})})
	syncOK(t, b)
	for _, br := range []string{"fix/login", "fix/cart", "feat/old"} {
		layerWrite(t, b, layerKey(br), store.Change{Row: g.row(newID(t), "note of "+br, hlc.HLC{})})
	}
	if _, err := b.LayerTrash(ctx, layerKey("feat/old"), branchlayer.StateDropped, "", false); err != nil {
		t.Fatal(err)
	}
	gitT(t, b.Dir(), "pack-refs", "--all") // some refs packed ...
	layerWrite(t, b, layerKey("fix/search"), store.Change{Row: g.row(newID(t), "note of fix/search", hlc.HLC{})})
	// ... a packed one written again (its loose file wins), and a ref git
	// is writing (its .lock file is no ref)
	layerWrite(t, b, layerKey("fix/cart"), store.Change{Row: g.row(newID(t), "second note of fix/cart", hlc.HLC{})})
	lockRef := filepath.Join(b.Dir(), ".git", filepath.FromSlash(layerKey("fix/login").Ref())+".lock")
	if err := os.WriteFile(lockRef, []byte("0000000000000000000000000000000000000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	prefixes := []string{branchlayer.RefPrefix, LayerTrackingPrefix, branchlayer.TrashPrefix, LayerTrashTrackingPrefix}
	want := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(gitT(t, b.Dir(), append([]string{"for-each-ref", "--format=%(refname) %(objectname)"}, prefixes...)...)), "\n") {
		if name, id, ok := strings.Cut(line, " "); ok {
			want[name] = id
		}
	}
	got, ok := RefsUnderFromFiles(b.Dir(), prefixes...)
	if !ok || !maps.Equal(got, want) {
		t.Fatalf("RefsUnderFromFiles = %v %v,\nwant git's listing %v", got, ok, want)
	}
	if len(want) < 4 {
		t.Fatalf("the clone holds %d layer refs, want the 3 open layers and the trashed one: %v", len(want), want)
	}
	if err := os.Remove(lockRef); err != nil {
		t.Fatal(err)
	}

	// what the files cannot answer for sure is left to git
	for _, p := range []string{"refs/lore/layer", "refs/lore/*/", "../refs/"} {
		if _, ok := RefsUnderFromFiles(b.Dir(), p); ok {
			t.Errorf("prefix %q must be left to git", p)
		}
	}
	sym := filepath.Join(b.Dir(), ".git", "refs", "lore", "layer", "odd")
	if err := os.WriteFile(sym, []byte("ref: refs/heads/"+testBranch+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := RefsUnderFromFiles(b.Dir(), branchlayer.RefPrefix); ok {
		t.Error("a symbolic ref under the prefix must be left to git")
	}
	if err := os.Remove(sym); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "wt")
	gitT(t, b.Dir(), "worktree", "add", "-q", "--detach", wt)
	if _, ok := RefsUnderFromFiles(wt, branchlayer.RefPrefix); ok {
		t.Error("a linked worktree must be left to git")
	}

	// the listing every folder backend makes: no for-each-ref, and each
	// layer commit's facts read once for the clone, whatever the folders
	listed, err := b.LayerList(ctx, "", true)
	if err != nil {
		t.Fatal(err)
	}
	bin, count, reset := countingGit(t)
	cloneReadsByDir.Delete(filepath.Clean(b.Dir())) // this process has read nothing of the clone
	// the root folder twice: a read and a parent guess each list it
	folders := []string{rowfs.FolderRoot, "alpha", rowfs.FolderRoot, "beta"}
	reset()
	for _, f := range folders {
		fb, err := OpenClone(ctx, remote, b.Dir(), f, store.OpenOptions{}, WithGit(bin))
		if err != nil {
			t.Fatalf("open %s: %v", f, err)
		}
		if f == rowfs.FolderRoot {
			again, err := fb.LayerList(ctx, "", true)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.EqualFunc(again, listed, func(x, y LayerEntry) bool {
				return x.Layer.Key == y.Layer.Key && x.Layer.Tip == y.Layer.Tip && x.Trash == y.Trash && maps.Equal(x.Counts, y.Counts)
			}) {
				t.Errorf("the listing from the ref files = %+v,\nwant %+v", again, listed)
			}
		} else if _, err := fb.LayerList(ctx, "", true); err != nil {
			t.Fatal(err)
		}
		if err := fb.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if n := count("for-each-ref --format=%(refname)"); n != 0 {
		t.Errorf("listing the layers of %d folders ran %d git for-each-ref, want none (the ref files answer)", len(folders), n)
	}
	if n, most := count("log -1 --format=%B"), len(listed); n > most {
		t.Errorf("listing the layers of %d folders read layer commits %d times, want at most %d (once per commit)", len(folders), n, most)
	}
}
