package wire

import (
	"context"
	"strings"
	"testing"

	opsmemory "github.com/thesatellite-ai/lore/ops/memory"
	opsstores "github.com/thesatellite-ai/lore/ops/stores"
	"github.com/thesatellite-ai/lore/store"
)

// TestDoctorCopiedIDsBuildsNoCacheD1141 is devco:D-1141 (bug hunt H-403):
// lore doctor's copied_id check opened every folder of a store attached
// whole (lensFolders) with the full open, which built the cache of each
// of those folders: ~108 s of a 1.26M-row store's ~145 s first lore
// doctor, for a check that names row files at HEAD and reads a few rows by
// id. It opens row-only now: the copy is still reported, and the folder
// only the check reads (acme: the store is attached whole, the folder is
// not) has no cache filled; lore sql and ask fill it when they run.
func TestDoctorCopiedIDsBuildsNoCacheD1141(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo, _, _, _ := folderStoreRepo(t)
	a := newTestApp(t, repo)
	withProject(t, a)
	if _, err := run(t, a, opsstores.OpFolderAdd, `{"store":"northwind","folder":"client_x"}`, true); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, a, opsmemory.OpAdd, `{"body":"the invoice queue drains hourly","to":"repo"}`, true); err != nil {
		t.Fatal(err)
	}
	// a plain adopt keeps the repo's copy: one row live in two stores
	if _, err := adoptRun(t, a, `{"target":"northwind/client_x"}`, true); err != nil {
		t.Fatal(err)
	}
	if len(a.lensFolders(ctx)) == 0 {
		t.Fatal("fixture: the store attached whole has no folder only a lens reads")
	}

	var warns []string
	a.doctorCopiedIDs(ctx, func(s string) { warns = append(warns, s) })
	if len(warns) != 1 || !strings.HasPrefix(warns[0], "copied_id: 1 row(s) live in two stores") {
		t.Fatalf("doctor's copied_id said %q, want the one row held twice", warns)
	}

	filled := map[store.Source]store.Cursor{}
	lensOnly := 0
	err := a.withExtra(a.lensFolders(ctx), func() error {
		st, err := a.rowState(ctx) // reads the caches as they are on disk: fills nothing
		if err != nil {
			return err
		}
		for _, name := range st.eng.Stores() {
			if !strings.HasSuffix(string(name), "/acme") {
				continue
			}
			lensOnly++
			if cur, cerr := st.caches.Cursor(ctx, name); cerr == nil && cur != "" {
				filled[name] = cur
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if lensOnly == 0 {
		t.Fatal("fixture: the open with the lens folders has no acme folder")
	}
	if len(filled) > 0 {
		t.Errorf("doctor's copied_id check filled the cache of the folders only it reads (%v); want them left for lore sql and ask", filled)
	}
}
