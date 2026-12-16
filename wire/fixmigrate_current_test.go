package wire

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	opsdoctor "github.com/thesatellite-ai/lore/ops/doctor"
	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
)

// TestFixMigrateCurrentOpensNoStore (devco:D-1102, H-367): lore fix's
// migrate step in a repo that needs no migration answers "current" from
// the files on disk and opens no store (each open of a git store takes
// that store's lock): with the attached store's lock held by another
// process past store.lock_timeout it still says "current", and the App's
// stores stay unopened. Under lore fix --all, repos sharing a store used
// to fail that step with E_STORE_LOCKED and the false "rows still in the
// lore 0.1.17 format". Any doubt (a 0.1.17 database in the repo, a store
// whose marker cannot be read) leaves the full check to run.
// Break-verified: without the on-disk check the step opens the stores.
// The journey TestJourneyFixAllSharedStoreWaitsItsTurn covers a git
// store's lock.
func TestFixMigrateCurrentOpensNoStore(t *testing.T) {
	t.Parallel()
	repo, storeDir, _, _ := folderStoreRepo(t)
	a := newTestApp(t, repo)
	withProject(t, a)
	if _, err := run(t, a, opsmemory.OpAdd, `{"body":"repo note","to":"repo"}`, false); err != nil {
		t.Fatal(err)
	}
	// the format lore init and lore migrate run record
	meta := filepath.Join(repo, rowfs.LoreDir, rowfs.DataDir, rowfs.MetaFileName)
	if err := os.WriteFile(meta, []byte(`{"_v": 2, "format": 2}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	holder, err := rowfs.Open(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	held, err := holder.Lock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Release() }()

	b := newTestAppWith(t, repo, func(o *Options) { o.LockTimeout = 50 * time.Millisecond })
	ctx := opsdoctor.WithMigrate(context.Background())
	if !b.migrateCurrentOnDisk(ctx, repo) {
		t.Fatal("a current repo with a current store is not current on disk")
	}
	st, noLore := b.fixMigrateStep(ctx, repo, false, true)
	if noLore || st.Failed || st.Changed || st.Result != opsdoctor.ResultCurrent {
		t.Fatalf("migrate step with the store lock held: %+v (noLore %v), want %q", st, noLore, opsdoctor.ResultCurrent)
	}
	b.mu.Lock()
	opened := b.opened
	b.mu.Unlock()
	if opened {
		t.Fatal("the migrate step of a current repo opened the stores (each open of a git store takes its lock)")
	}

	// a 0.1.17 database beside the rows (a project whose rows are only
	// there has no row file to tell it by): the full check reads it
	db := filepath.Join(repo, filepath.FromSlash(v017LoreDB))
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if b.migrateCurrentOnDisk(ctx, repo) {
		t.Fatal("a repo holding a 0.1.17 database counts as current: the full check must decide")
	}
	if err := os.Remove(db); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(storeDir, rowfs.MarkerFile)
	if err := os.Rename(marker, marker+".aside"); err != nil {
		t.Fatal(err)
	}
	if b.migrateCurrentOnDisk(ctx, repo) {
		t.Fatal("a store whose marker cannot be read counts as current: the full check must decide")
	}
}
