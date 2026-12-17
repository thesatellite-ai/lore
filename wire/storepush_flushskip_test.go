package wire

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/logic/storepush"
	"github.com/thesatellite-ai/lore/model/ids"
)

// TestFlushSkipsDecidesOncePerCloneFromFiles (devco:D-1113, bug hunt
// H-377): the post-commit and pre-push hooks flush batch-mode stores
// (FlushBatches). Every attached folder of one store clone is a store
// name of its own, and each was opened in full to learn the clone is not
// in batch mode or has nothing to push: ~125 git processes on every
// commit in a repo linked to a store of 22 folders. flushSkips answers
// from the clone's marker and ref files: the clone once, a store that is
// not in batch mode skipped, a batch store at its remote-tracking tip
// skipped, and only a batch store holding commits its remote lacks opened.
func TestFlushSkipsDecidesOncePerCloneFromFiles(t *testing.T) {
	root := t.TempDir()
	bare := filepath.Join(root, "notes.git")
	clone := filepath.Join(root, "notes")
	gitT(t, root, "init", "-q", "--bare", "-b", "main", bare)
	gitT(t, root, "init", "-q", "-b", "main", clone)
	gitT(t, clone, "remote", "add", "origin", bare)
	id, err := ids.New[ids.Store]()
	if err != nil {
		t.Fatal(err)
	}
	mark := func(push storepush.Mode) {
		t.Helper()
		if err := rowfs.WriteMarker(clone, rowfs.Marker{ID: id, Push: storepush.Raw{Push: string(push)}}); err != nil {
			t.Fatal(err)
		}
		gitT(t, clone, "add", rowfs.MarkerFile)
		gitT(t, clone, "-c", "user.name=a", "-c", "user.email=a@example.test", "commit", "-q", "-m", "marker "+string(push))
	}
	a := &App{opts: Options{Home: filepath.Join(root, "home")}}
	skips := func(flushed bool) bool { return a.flushSkips(clone, "", placeOrg, flushed) }

	mark(storepush.ModeManual) // one local commit, never pushed
	if !skips(false) {
		t.Fatal("a store clone not in batch mode was opened to flush it")
	}
	mark(storepush.ModeBatch)
	if skips(false) {
		t.Fatal("a batch-mode store holding a commit its remote lacks was skipped: its batch would never be pushed by the hooks")
	}
	if !skips(true) {
		t.Fatal("a second folder of the same store clone was opened again in one flush")
	}
	gitT(t, clone, "push", "-q", "origin", "main")
	if !skips(false) {
		t.Fatal("a batch-mode store at its remote-tracking tip was opened to flush it")
	}
	if err := os.WriteFile(filepath.Join(clone, "x.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitT(t, clone, "add", "x.txt")
	gitT(t, clone, "-c", "user.name=a", "-c", "user.email=a@example.test", "commit", "-q", "-m", "a batched write")
	if skips(false) {
		t.Fatal("a batch-mode store one commit ahead of its remote was skipped")
	}
}
