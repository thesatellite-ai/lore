package wire

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/logic/fileuri"
	"github.com/thesatellite-ai/lore/model/errs"
	"github.com/thesatellite-ai/lore/op"
)

// TestOrgRootWriteOutsideARepoRefused pins devco:D-1068 (issue #255):
// outside a git work tree, `--to <org store>` with no folder resolved to
// the store root and wrote the row into _store/, where no search, list or
// read by id there finds it. It is refused naming folders the reads cover
// and writes nothing; `--to <store>/<folder>` and `--to <store>/.` (the
// root on purpose) still write.
func TestOrgRootWriteOutsideARepoRefused(t *testing.T) {
	t.Parallel()
	ctx := background()
	orgURL := folderStoreAt(t, orgStoreID, rowfs.VisibilityInternal)
	dir := fileuri.LocalPath(orgURL)
	hook := func(context.Context) ([]attach.Store, error) {
		return []attach.Store{{Name: "agency", URL: orgURL}, {Name: rosterStore, URL: orgURL, Folder: "org"}}, nil
	}
	run := func(to string) error {
		a, err := New(Options{RepoDir: t.TempDir(), Home: t.TempDir(), FlagActor: testEmail, OrgStores: hook, Wall: time.Now})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = a.Close() }()
		e, ok := a.Registry().Lookup("memory.add")
		if !ok {
			t.Fatal("no memory.add")
		}
		body := `{"kind":"core","body":"widget server demo-app runs on host alpha","to":"` + to + `"}`
		_, err = a.Run(ctx, e, op.JSONDecoder{Body: []byte(body)}, op.Caller{Yes: true})
		return err
	}
	rootRows := func() int {
		hits, _ := filepath.Glob(filepath.Join(dir, rowfs.StoreDataDir, "memories", "*.json"))
		return len(hits)
	}

	err := run("agency")
	var le *errs.Error
	if !errors.As(err, &le) || le.Code != errs.InvalidInput {
		t.Fatalf("memory add --to agency outside a repo: %v, want E_INVALID_INPUT", err)
	}
	if hint := le.Hint; !strings.Contains(hint, "--to agency/org") || !strings.Contains(hint, "lore store folder list --store agency") {
		t.Fatalf("hint %q names no folder the reads cover", hint)
	}
	if n := rootRows(); n != 0 {
		t.Fatalf("refused write left %d row(s) in %s/", n, rowfs.StoreDataDir)
	}

	if err := run(string(rosterStore)); err != nil {
		t.Fatalf("memory add --to %s: %v", rosterStore, err)
	}
	if hits, _ := filepath.Glob(filepath.Join(dir, "org", "memories", "*.json")); len(hits) != 1 {
		t.Fatalf("rows in org/memories: %d, want 1", len(hits))
	}

	if err := run("agency/."); err != nil {
		t.Fatalf("memory add --to agency/. (the root on purpose): %v", err)
	}
	if n := rootRows(); n != 1 {
		t.Fatalf("rows in %s/memories after --to agency/.: %d, want 1", rowfs.StoreDataDir, n)
	}
}
