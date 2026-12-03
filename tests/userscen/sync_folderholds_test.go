//go:build userscen

package userscen

import (
	"os"
	"path/filepath"
	"testing"
)

// TestSyncFolderHoldsReadsCheckoutOnly: syncFolderHolds answers for the
// checked-out files of a clone, never for its .git folder (bug hunt H-336,
// devco:D-1072): a store clone's objects hold every branch's rows, and a
// loose object kept as a stored zlib block shows another branch's row id in
// plain bytes, so "the main folder holds no staging row" failed now and
// then on a runner.
func TestSyncFolderHoldsReadsCheckoutOnly(t *testing.T) {
	dir := t.TempDir()
	const id = "mem_staging_only_row"
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(".git/objects/65/f8c18943eba60c9cfbc108e668d02a279d7c52", "tree 40\x00100644 "+id+".json\x00")
	write(".git/HEAD", "ref: refs/heads/main\n")
	if syncFolderHolds(t, dir, "") {
		t.Fatal("a clone with only a .git folder holds no store files")
	}
	if syncFolderHolds(t, dir, id) {
		t.Fatal("a row named only in .git/objects is not in the checked-out folder")
	}
	write("memories/"+id+".json", `{"id":"`+id+`"}`)
	if !syncFolderHolds(t, dir, "") || !syncFolderHolds(t, dir, id) {
		t.Fatal("a checked-out row file is found")
	}
}
