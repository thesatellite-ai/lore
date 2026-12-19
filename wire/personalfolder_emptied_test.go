package wire

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/adapters/orgcfg"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/model/errs"
	opsstores "github.com/thesatellite-ai/lore/ops/stores"
)

// TestPersonalFolderEmptiedHoldsNoNote: devco:D-1160 (hunt H-421). A
// personal store folder that `lore move --from me/<folder>` emptied keeps
// the tombstones and the bookkeeping rows a bulk move leaves (projects,
// machines, actors, secret allows); doctor asks whether a live note is
// left, in either layout, and names the emptied folder with the command
// that retires it, exactly as `--store me` takes it.
func TestPersonalFolderEmptiedHoldsNoNote(t *testing.T) {
	t.Parallel()
	put := func(t *testing.T, p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	emptied := func(t *testing.T, data string) {
		t.Helper()
		put(t, filepath.Join(data, rowfs.MetaFileName), `{"_v":2}`)
		put(t, filepath.Join(data, "projects", "prj_019a00000000700080000000000000a1.json"), `{"_id":"prj_019a00000000700080000000000000a1"}`)
		put(t, filepath.Join(data, "machines", "mch_019a00000000700080000000000000a2.json"), `{"_id":"mch_019a00000000700080000000000000a2"}`)
		put(t, filepath.Join(data, "actors", "act_019a00000000700080000000000000a3.json"), `{"_id":"act_019a00000000700080000000000000a3"}`)
		put(t, filepath.Join(data, "secret_allows", "sal_019a00000000700080000000000000a4.json"), `{"_id":"sal_019a00000000700080000000000000a4"}`)
		put(t, filepath.Join(data, "memories", "mem_019a00000000700080000000000000a5.json"), `{"_id":"mem_019a00000000700080000000000000a5","_deleted":true}`)
	}
	t.Run("store layout", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "feeds")
		emptied(t, p)
		if !folderHasRows(p) {
			t.Fatal("the emptied folder still holds row files")
		}
		if got := personalFolderData(p); got != p {
			t.Fatalf("row folder = %s, want the folder itself", got)
		}
		if orgcfg.HoldsNotesIn(personalFolderData(p), isMovedNote) {
			t.Fatal("tombstones and bookkeeping rows are no notes")
		}
		put(t, filepath.Join(p, "rules", "rul_019a00000000700080000000000000a6.json"), `{"_id":"rul_019a00000000700080000000000000a6","fields":{"body":"x"}}`)
		if !orgcfg.HoldsNotesIn(personalFolderData(p), isMovedNote) {
			t.Fatal("a live rule is a note")
		}
	})
	t.Run("lore 0.1.17 layout", func(t *testing.T) {
		p := filepath.Join(t.TempDir(), "journal")
		data := filepath.Join(p, rowfs.LoreDir, rowfs.DataDir)
		emptied(t, data)
		if got := personalFolderData(p); got != data {
			t.Fatalf("row folder = %s, want %s", got, data)
		}
		if orgcfg.HoldsNotesIn(personalFolderData(p), isMovedNote) {
			t.Fatal("tombstones and bookkeeping rows are no notes")
		}
	})
	t.Run("the finding names the retire command", func(t *testing.T) {
		f := emptiedPersonalFolderFinding("/x/feeds", "feeds", true)
		if f.Level != DoctorNote || !strings.Contains(f.Message, "holds no note any more") {
			t.Fatalf("finding = %+v, want a note", f)
		}
		if !strings.HasPrefix(f.Fix, "lore store folder remove --store "+attach.ReservedMe+" --folder feeds ") {
			t.Fatalf("fix = %q", f.Fix)
		}
		if other := emptiedPersonalFolderFinding("/x/feeds", "feeds", false); !strings.HasPrefix(other.Fix, "in a repo of the setup") {
			t.Fatalf("another setup's personal store: fix = %q", other.Fix)
		}
	})
}

// TestFolderRemoveBookkeepingOnly: devco:D-1160 (hunt H-421). A folder
// whose only live row is its own project row (bookkeeping, no note) is
// removed like an empty one: asked first naming the row, no --purge,
// the whole folder goes.
func TestFolderRemoveBookkeepingOnly(t *testing.T) {
	t.Parallel()
	url := folderStoreAt(t, folderStore, rowfs.VisibilityInternal)
	a := openWith(t, t.TempDir(), Options{OrgStores: orgAt(url)})
	if _, err := run(t, a, opsstores.OpFolderAdd, `{"store":"team","folder":"feeds"}`, false); err != nil {
		t.Fatal(err)
	}
	x, err := a.openFolderApp(background(), "", attach.Store{Name: "feeds", URL: url, Folder: "feeds"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := x.state(background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = x.rosterProject(background(), st, "feeds", "feeds"); err != nil {
		t.Fatal(err)
	}
	if err = x.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = removeFolder(t, a, `{"store":"team","folder":"feeds"}`, false)
	var e *errs.Error
	if !errors.As(err, &e) || e.Code != errs.NeedsConfirm || !strings.Contains(e.Message, "holds no note, only 1 bookkeeping row (projects 1)") {
		t.Fatalf("remove without --yes: %v, want E_NEEDS_CONFIRM naming the project row", err)
	}
	out, err := removeFolder(t, a, `{"store":"team","folder":"feeds"}`, true)
	if err != nil {
		t.Fatalf("remove --yes: %v (a folder with no note needs no --purge)", err)
	}
	if out.Purged || out.Rows != 0 || out.Leftover != 1 || out.Batch != "" {
		t.Fatalf("remove = %+v", out)
	}
	if _, serr := os.Stat(filepath.Join(storeDir(url), "feeds")); !errors.Is(serr, os.ErrNotExist) {
		t.Fatalf("the folder is still on disk: %v", serr)
	}
}
