package wire

// handedit_collapse_test.go — bug hunt H-321 (devco:D-1058): the pick-up of
// hand edits printed one line per row file for the two cases that need no
// line each: a file that differs from the last commit in no field (put
// back) and a file in a folder this command did not open (it waits). A
// clone reset by hand turned that into a wall of the same sentence.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	gitbackend "github.com/thesatellite-ai/lore/adapters/backend/git"
	opsstores "github.com/thesatellite-ai/lore/ops/stores"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/wire/internal/isolate"
)

// TestPickUpSaysUnchangedFilesOnce: three row files rewritten by hand with
// no field changed are put back with ONE line that counts them, and a
// clean clone says nothing.
func TestPickUpSaysUnchangedFilesOnce(t *testing.T) {
	if isolate.Run(t) {
		return
	}
	hosts := histGitWorld(t)
	bareStore(t, hosts, "acme/kb")
	repo := gitRepo(t)
	a := openWith(t, repo, Options{})
	withProject(t, a)
	if _, err := run(t, a, opsstores.OpInit, `{"name":"kb","url":"https://`+histHost+`/acme/kb"}`, true); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	a = openWith(t, repo, Options{Home: a.opts.Home})
	for _, body := range []string{"first row", "second row", "third row"} {
		histAddMemory(t, a, "kb", body)
	}
	st, err := a.state(background())
	if err != nil {
		t.Fatal(err)
	}
	gb := gitOf(st.byName["kb"])
	if gb == nil || !gb.CloneMode() {
		t.Fatal("store kb is not a git clone")
	}
	clone := gb.Dir()
	pickUp := func() []string {
		// every command runs the pick-up when it opens its stores
		var said []string
		r := openWith(t, repo, Options{Home: a.opts.Home, Notice: func(m string) { said = append(said, m) }})
		if _, err := r.state(background()); err != nil {
			t.Fatal(err)
		}
		return said
	}
	if said := pickUp(); len(said) != 0 {
		t.Fatalf("a clean clone: the pick-up said %q, want nothing", said)
	}
	files, err := filepath.Glob(filepath.Join(filepath.Dir(firstRowFile(t, clone, schema.TableMemories)), "*.json"))
	if err != nil || len(files) != 3 {
		t.Fatalf("row files = %q, %v, want 3", files, err)
	}
	for _, f := range files {
		// the same row, written another way: no field differs
		if err := os.WriteFile(f, append([]byte("\n"), mustRead(t, f)...), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	said := pickUp()
	if len(said) != 1 || !strings.Contains(said[0], "no field changed in 3 row files") || !strings.Contains(said[0], "for example memories mem_") {
		t.Fatalf("three files with no field changed: the pick-up said %d line(s), want one that counts them:\n%s", len(said), strings.Join(said, "\n"))
	}
	if status := gitIn(t, clone, nil, "status", "--porcelain"); strings.TrimSpace(status) != "" {
		t.Fatalf("the files were not put back:\n%s", status)
	}
	if said := pickUp(); len(said) != 0 {
		t.Fatalf("after the files were put back the pick-up said %q, want nothing", said)
	}
}

// TestHandWaitLineCountsFiles: the files that wait for a folder no command
// opened are one line: a single file keeps its own sentence, several are
// counted with the folders, one example and where every file is listed.
func TestHandWaitLineCountsFiles(t *testing.T) {
	dir := filepath.Join("home", "stores", "acme", "team")
	change := func(folder, name string) gitbackend.HandChange {
		return gitbackend.HandChange{Folder: folder, Abs: filepath.Join(dir, folder, "memories", name+".json")}
	}
	if got := handWaitLine(dir, nil); got != "" {
		t.Fatalf("no file waits: line %q, want none", got)
	}
	one := handWaitLine(dir, []gitbackend.HandChange{change("ops", "a")})
	if !strings.Contains(one, "hand edit of "+change("ops", "a").Abs+" waits: folder ops of this store is not open") {
		t.Fatalf("one file: %q", one)
	}
	many := handWaitLine(dir, []gitbackend.HandChange{change("ops", "a"), change("ops", "b"), change("web", "c")})
	for _, want := range []string{"3 row files changed by hand in " + dir + " wait", "for example " + change("ops", "a").Abs, "folders ops, web of this store are not open", "cd " + filepath.Join(dir, "ops") + " && lore task list", "`lore doctor` lists every file"} {
		if !strings.Contains(many, want) {
			t.Fatalf("three files in two folders: line lacks %q:\n%s", want, many)
		}
	}
	if strings.Contains(many, "\n") || strings.Count(many, "waits") != 0 {
		t.Fatalf("three files must be one line with one sentence:\n%s", many)
	}
	same := handWaitLine(dir, []gitbackend.HandChange{change("ops", "a"), change("ops", "b")})
	if !strings.Contains(same, "2 row files changed by hand") || !strings.Contains(same, "folder ops of this store is not open") {
		t.Fatalf("two files in one folder: %q", same)
	}
}
