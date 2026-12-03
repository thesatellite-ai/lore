package renderhost

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/model/errs"
	opsrender "github.com/thesatellite-ai/lore/ops/render"
)

// TestStoreOutPath pins devco D-1073: a store render creates no folder,
// so --out in a folder that does not exist (or under a file) is refused
// naming the folder; a relative --out is the current folder's.
func TestStoreOutPath(t *testing.T) {
	dir := t.TempDir()
	if _, err := storeOutPath(filepath.Join(dir, "missing", "notes.md")); errs.CodeOf(err) != errs.BadPath || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("missing parent: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "missing")); !os.IsNotExist(err) {
		t.Fatal("a refused store render created the folder")
	}
	file := write(t, filepath.Join(dir, "plain.txt"))
	if _, err := storeOutPath(filepath.Join(file, "notes.md")); errs.CodeOf(err) != errs.BadPath {
		t.Fatalf("parent is a file: %v", err)
	}
	t.Chdir(dir)
	got, err := storeOutPath("notes.md")
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := filepath.EvalSymlinks(dir); filepath.Dir(got) != want && filepath.Dir(got) != dir {
		t.Fatalf("relative out = %s, want in %s", got, dir)
	}
}

// TestRefuseForeignStoreOut pins devco D-1073's overwrite rule: an --out
// file is replaced only when a store render wrote it (its marker line) or
// with --force; a folder is never replaced.
func TestRefuseForeignStoreOut(t *testing.T) {
	dir := t.TempDir()
	if err := refuseForeignStoreOut(filepath.Join(dir, "new.md"), false); err != nil {
		t.Fatalf("a new file: %v", err)
	}
	own := filepath.Join(dir, "own.md")
	if err := os.WriteFile(own, []byte(storeOutHeader+"\nold\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(storeOutHeader, opsrender.StoreOutMarker) {
		t.Fatal("the header must start with the marker")
	}
	if err := refuseForeignStoreOut(own, false); err != nil {
		t.Fatalf("a file of a store render: %v", err)
	}
	mine := filepath.Join(dir, "mine.md")
	if err := os.WriteFile(mine, []byte("my own notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := refuseForeignStoreOut(mine, false)
	if errs.CodeOf(err) != errs.Refused || !strings.Contains(err.Error(), "was not written by lore render --store") {
		t.Fatalf("a person's own file: %v", err)
	}
	if e, ok := err.(*errs.Error); !ok || !strings.Contains(e.Hint, "--force") { //nolint:errorlint // the refusal itself
		t.Fatalf("the refusal names no --force: %v", err)
	}
	if err := refuseForeignStoreOut(mine, true); err != nil {
		t.Fatalf("--force: %v", err)
	}
	// the private render's own files (another header) are not the store
	// render's either
	priv := filepath.Join(dir, "priv.md")
	if err := os.WriteFile(priv, []byte(privateHeader+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := refuseForeignStoreOut(priv, false); errs.CodeOf(err) != errs.Refused {
		t.Fatalf("a private render file: %v", err)
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := refuseForeignStoreOut(sub, true); errs.CodeOf(err) != errs.BadPath {
		t.Fatalf("a folder at out, even with --force: %v", err)
	}
}
