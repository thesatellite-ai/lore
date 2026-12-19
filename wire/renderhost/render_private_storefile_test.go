package renderhost

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
)

// TestSyncRerenderKeepsFilesOverOtherFoldersD1154 is devco:D-1154 (bug
// hunt H-416): the private render's keys (wire.App.StoreKeysNow) put
// every path of a store clone outside the attached folders into the key
// every source shares, so a sync that brought a teammate's note into any
// other folder of the store (shape A: 19 folders, a repo attaches up to
// 7), a purge record or a README built every store file from the rows
// again. Now only what a store file reads changes a key: a shared table's
// row anywhere still does.
func TestSyncRerenderKeepsFilesOverOtherFoldersD1154(t *testing.T) {
	a, repo, home := keptTwoStoreApp(t, true) // folders web and ops of one clone
	h := New(Options{App: a, Home: home})
	if first := keptRender(t, h, repo); first.kept || first.read != 2 {
		t.Fatalf("first render: %+v, want both sources read", first)
	}
	clone := keptCloneDir(t, home)
	write := func(rel, text string) {
		t.Helper()
		p := filepath.Join(clone, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	kept := func(what string) {
		t.Helper()
		if r := keptRender(t, h, repo); !r.kept {
			t.Errorf("re-render %s: %+v, want the files kept (no row read)", what, r)
		}
	}
	kept("with nothing changed")
	write("dock/"+rowfs.MetaFileName, `{"_v":1,"project_id":"prj_019a0000000070008000aa0000000003"}`+"\n")
	kept("after another folder's _meta.json")
	write("dock/memories/mem_019a0000000070008000aa0000000004.json", `{"_v":1,"id":"mem_019a0000000070008000aa0000000004"}`+"\n")
	kept("after a note in a folder the repo does not attach")
	write("web/"+rowfs.PurgedFileName, `{"_v":1,"ids":[]}`+"\n")
	kept("after a purge record")
	write("README.md", "# notes\n")
	kept("after a starter file")
	keptMatchesRows(t, h, repo, "store files no store file reads")

	// a policy row of any folder may reach every store file
	write("dock/policies/pol_019a0000000070008000aa0000000005.json", `{"_v":1,"id":"pol_019a0000000070008000aa0000000005"}`+"\n")
	if r := keptRender(t, h, repo); r.kept || r.read != 2 {
		t.Errorf("re-render after a policy row of another folder: %+v, want both sources read", r)
	}
}

// keptCloneDir is the one store clone under the lore home: the folder
// holding the store's marker.
func keptCloneDir(t *testing.T, home string) string {
	t.Helper()
	var dirs []string
	_ = filepath.WalkDir(home, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == rowfs.MarkerFile {
			dirs = append(dirs, filepath.Dir(p))
		}
		return nil
	})
	if len(dirs) != 1 {
		t.Fatalf("store clones under the lore home: %v, want one", dirs)
	}
	return dirs[0]
}
