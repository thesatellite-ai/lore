package git

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/tests/fakeexec"
)

// catFileInput points b at a git wrapper that keeps every line a `git
// cat-file --batch` was asked, and returns a func that reports them and
// how many cat-file processes ran.
//
// The wrapper logs each line with shell builtins before git reads it, not
// through tee (devco:D-1127): the clone's cat-file process is kept running
// after a read (catbatch.go), so a tee in front of it (1) may not have
// written the last lines to the log when the read returns, and (2) on a
// system whose tee is the Rust rewrite of coreutils it sometimes stopped
// passing its input on under load: git then saw no input and exited with
// no answer, so the kept read failed and the fallback's output ended early
// (the land gate's "a read of 300 names returned 0 files" and hangs; a
// GNU tee in its place ran clean).
func catFileInput(t *testing.T, b *Backend) func() (lines []string, runs int) {
	t.Helper()
	dir := t.TempDir()
	in, runs := filepath.Join(dir, "stdin.log"), filepath.Join(dir, "runs.log")
	script := "#!/bin/sh\ncase \"$*\" in\n*\"cat-file --batch\"*) echo run >> '" + runs + "'; while IFS= read -r l; do printf '%s\\n' \"$l\" >> '" + in + "'; printf '%s\\n' \"$l\"; done | exec '" + b.git.bin + "' \"$@\";;\n*) exec '" + b.git.bin + "' \"$@\";;\nesac\n"
	b.git.bin = fakeexec.Write(t, filepath.Join(dir, "git"), script, 0o700)
	return func() ([]string, int) {
		raw, _ := os.ReadFile(in)   // none yet: no line
		ran, _ := os.ReadFile(runs) // as above
		return strings.Fields(string(raw)), strings.Count(string(ran), "run")
	}
}

// TestBulkReadAsksForBlobIDs (devco:D-1117, bug hunt H-381): a read of a
// whole store at one commit named each file "<commit>:<path>", and git
// cat-file walked the commit's trees again for every name (~570 ms of a
// ~1 s first leak check on a store of ~10,000 notes, seconds on a
// laptop). A bulk read now asks for the blob ids the clone's one listing
// gives, in one cat-file for a store of that size, and returns exactly
// what the names read before: every file by the name asked, a path the
// commit does not hold left out.
func TestBulkReadAsksForBlobIDs(t *testing.T) {
	t.Setenv("LORE_GIT_FAST", "0") // every read a git process, so the wrapper sees it
	ctx := context.Background()
	b := clone(t, newRemote(t, true))
	g := newGen(t)
	n := bulkBlobs + 44
	changes := make([]store.Change, 0, n)
	for i := range n {
		changes = append(changes, store.Change{Row: g.row(newID(t), fmt.Sprintf("note %d of the bulk read", i), hlc.HLC{})})
	}
	write(t, b, changes...)
	h, err := b.head(ctx)
	if err != nil || h == "" {
		t.Fatalf("head: %q %v", h, err)
	}
	all, err := b.TreeFiles(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, p := range all {
		if _, ok := b.FolderRel(p); ok {
			rows = append(rows, p)
		}
	}
	if len(rows) != n {
		t.Fatalf("the clone lists %d row files, want %d", len(rows), n)
	}
	// what each file reads as on its own (a read of one name is never bulk)
	want := map[string][]byte{}
	for _, p := range rows {
		one, rerr := b.readBlobs(ctx, []string{h + ":" + p})
		if rerr != nil || len(one) != 1 {
			t.Fatalf("read %s alone: %v %v", p, one, rerr)
		}
		want[p] = one[h+":"+p]
	}

	asked := catFileInput(t, b)
	docs, err := b.FilesAt(ctx, h, append(rows, "nowhere/memories/none.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != n {
		t.Fatalf("FilesAt read %d files, want the %d the commit holds", len(docs), n)
	}
	for p, doc := range docs {
		if string(doc) != string(want[p]) {
			t.Fatalf("FilesAt read %s as %q, want %q", p, doc, want[p])
		}
		rel, _ := b.FolderRel(p)
		if _, derr := rowfs.DecodeRowFile(rel, doc); derr != nil {
			t.Fatalf("%s: %v", p, derr)
		}
	}
	lines, runs := asked()
	byPath := 0
	for _, l := range lines {
		if strings.HasPrefix(l, h+":") && l != h+":nowhere/memories/none.json" {
			byPath++
		}
	}
	if byPath > 0 {
		t.Errorf("a bulk read of %d files asked git cat-file for %d of them by path, want each by its blob id", n, byPath)
	}
	if runs != 1 {
		t.Errorf("a bulk read of %d files ran %d git cat-file processes, want 1", n, runs)
	}

	// any read of that many names of one commit (the engine's full read
	// of a folder) goes the same way
	reads := catFileInput(t, b)
	got, err := b.readBlobsBy(ctx, namesAt(h, rows), false)
	if err != nil || len(got) != n {
		t.Fatalf("a read of %d names returned %d files: %v", n, len(got), err)
	}
	for _, p := range rows {
		if string(got[h+":"+p]) != string(want[p]) {
			t.Fatalf("a read of %d names gave %s as %q, want %q", n, p, got[h+":"+p], want[p])
		}
	}
	if lines, _ := reads(); len(lines) != n || strings.Contains(strings.Join(lines, "\n"), h+":") {
		t.Errorf("a read of %d names asked cat-file %d lines, some by path", n, len(lines))
	}
}

// namesAt is the "<commit>:<path>" name of each path.
func namesAt(commit string, paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = commit + ":" + p
	}
	return out
}
