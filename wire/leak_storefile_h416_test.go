package wire

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// TestStoreFileUseOf is devco:D-1154 (bug hunt H-416): every path of a
// store clone that is not a row file is told by what reads it, so a kept
// answer is built again only for a file a full build reads.
func TestStoreFileUseOf(t *testing.T) {
	for _, c := range []struct {
		path   string
		use    storeFileUse
		folder string
	}{
		{"client01/memories/mem_019a0000000070008000aa0000000001.json", storeFileRow, "client01"},
		{"_store/actors/act_019a0000000070008000aa0000000001.json", storeFileRow, rowfs.FolderRoot},
		{"client01/" + rowfs.PurgedFileName, storeFileInert, "client01"},
		{"_store/" + rowfs.PurgedFileName, storeFileInert, rowfs.FolderRoot},
		{"README.md", storeFileInert, ""},
		{".gitattributes", storeFileInert, ""},
		{"LICENSE", storeFileInert, ""},
		{".github/workflows/lore-check.yml", storeFileInert, ""},
		{"org/" + rowfs.OrgFileKeptName, storeFileInert, ""},
		{"client01/.DS_Store", storeFileInert, ""},
		{"client01/" + rowfs.MetaFileName, storeFileFolder, "client01"},
		{"team/web/" + rowfs.MetaFileName, storeFileFolder, "team/web"},
		{"_store/" + rowfs.MetaFileName, storeFileFolder, rowfs.FolderRoot},
		{rowfs.MarkerFile, storeFileSetup, ""},
		{rowfs.SignpostFile, storeFileSetup, ""},
		{"org/" + rowfs.OrgFileName, storeFileSetup, ""},
		{rowfs.OrgFileName, storeFileSetup, ""},
		{"client01/notes.txt", storeFileSetup, ""},
		{"client01/README.md", storeFileSetup, ""}, // a starter file only at the top
		{".github/workflows/deploy.yml", storeFileSetup, ""},
	} {
		use, folder := storeFileUseOf(c.path)
		if use != c.use || (c.folder != "" && folder != c.folder) {
			t.Errorf("storeFileUseOf(%q) = %d, %q; want %d, %q", c.path, use, folder, c.use, c.folder)
		}
	}
}

// TestKeptLeakIndexFollowsStoreFilesD1154 is devco:D-1154 (bug hunt
// H-416): the v0.1.101 release canary's commit check right after a sync
// built the whole leak index again (0.32 s -> 1.18 s on a laptop) because
// the sync brought a store file that is not a row file, and every such
// file counted as a change of what attaches. Now a purge record and a git
// host's starter file keep the index without opening a store; the
// _meta.json of a folder the index reads and the store's marker still
// build it again. (A new folder is a new scope in a client repo, whose
// index reads every folder of the org's internal stores.)
func TestKeptLeakIndexFollowsStoreFilesD1154(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	mira, check := keptCheckWorld(t)
	if _, err := check("Fix the checkout page"); err != nil { // builds what is kept
		t.Fatalf("first check: %v", err)
	}
	note := keptFile(t, mira, "/org/memories/", "harbor warehouse")
	orgDir := filepath.Dir(filepath.Dir(note)) // <clone>/org
	clone := filepath.Dir(orgDir)
	write := func(p, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	opensFor := func(what string) int64 {
		t.Helper()
		opens, err := check("Fix the checkout page")
		if err != nil {
			t.Fatalf("%s: a clean message: %v", what, err)
		}
		return opens
	}
	keeps := func(what string) {
		t.Helper()
		if opens := opensFor(what); opens != 0 {
			t.Errorf("%s: the commit check opened the stores %d time(s), want none: the file changes nothing the index holds", what, opens)
		}
	}
	keeps("unchanged stores")

	write(filepath.Join(orgDir, rowfs.PurgedFileName), `{"_v":1,"ids":["mem_019a0000000070008000aa0000000009"]}`+"\n")
	keeps("after a purge record")
	write(filepath.Join(clone, "README.md"), "# notes\n")
	keeps("after a starter file")
	if _, err := check("Ask about the harbor warehouse vendor is paid one week late on purpose every quarter"); err == nil {
		t.Error("a message naming the note passed after the kept index was updated, want E_LEAK_BLOCKED")
	}

	// a file a full build reads still builds it (a file stays in every
	// later change while it is not committed, so the last step's is too)
	meta, err := os.ReadFile(filepath.Join(orgDir, rowfs.MetaFileName))
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(orgDir, rowfs.MetaFileName), string(meta)+"\n")
	if opens := opensFor("after an indexed folder's _meta.json"); opens == 0 {
		t.Error("after an edit of the _meta.json of a folder the index reads the kept index was used")
	}
	keeps("after the rebuild")
	marker, err := os.ReadFile(filepath.Join(clone, rowfs.MarkerFile))
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(clone, rowfs.MarkerFile), string(marker)+"# edited\n")
	if opens := opensFor("after a marker edit"); opens == 0 {
		t.Error("after an edit of the store's marker the kept index was used: its visibility decides whether the store is indexed")
	}
}

// TestKeptSecretRulesHoldOverInertStoreFilesD1154 is devco:D-1154 (bug
// hunt H-416): the kept secret rules of the commit hooks were read again
// after any store file that is not a row file arrived; a purge record or
// a starter file changes no rule.
func TestKeptSecretRulesHoldOverInertStoreFilesD1154(t *testing.T) {
	ctx := t.Context()
	holds := func(paths ...string) bool {
		k := hookSecretsKept{}
		return hookSecretsStillHold(ctx, &k, snapDelta{Paths: map[string][]string{"/clone": paths}, RefsMoved: map[string]bool{}})
	}
	if !holds("client01/"+rowfs.PurgedFileName, "README.md", "client01/memories/mem_019a0000000070008000aa0000000001.json") {
		t.Error("the kept secret rules were dropped over a purge record, a starter file and a note")
	}
	for _, p := range []string{rowfs.MarkerFile, "org/" + rowfs.OrgFileName, "client01/" + rowfs.MetaFileName, "client01/secret_rules/srl_019a0000000070008000aa0000000001.json"} {
		if holds(p) {
			t.Errorf("the kept secret rules held over %s, which can change which rules attach", p)
		}
	}
}
