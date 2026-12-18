package git

// devco:D-1130 (bug hunt H-392): lore doctor with lore's caches empty or
// right after an upgrade started a git process per ref (the agent scan),
// one per store folder (the oldest unpushed commit) and read and decoded
// every row of each attached store folder from git on every run.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/model/hlc"
	"github.com/thesatellite-ai/lore/model/row"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/tests/fakeexec"
)

// countPathGit puts a git on PATH that logs each call and runs the real
// one, for code that finds git on PATH itself; it returns how many calls
// contain sub.
func countPathGit(t *testing.T) func(sub string) int {
	t.Helper()
	real := mustGit(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nexec '" + real + "' \"$@\"\n"
	fakeexec.Write(t, filepath.Join(dir, "git"), script, 0o700)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func(sub string) int {
		raw, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Count(raw, []byte(sub))
	}
}

// TestAgentRefsKeptColdIsOneLog: with nothing kept, a store whose ~40 refs
// reach no agent commit is read in ONE git log (a log per ref tip before),
// and one with an agent commit in two; the counts stay the full scan's.
func TestAgentRefsKeptColdIsOneLog(t *testing.T) {
	dir := t.TempDir()
	agentScanGit(t, dir, "", "init", "-q", "--bare")
	tree := agentScanGit(t, dir, "", "mktree")
	var ids []string
	parent := ""
	for i := range 120 {
		args := []string{"commit-tree", tree, "-m", "lore: memory add " + strconv.Itoa(i)}
		if parent != "" {
			args = append(args, "-p", parent)
		}
		parent = agentScanGit(t, dir, "", args...)
		ids = append(ids, parent)
	}
	agentScanGit(t, dir, "", "update-ref", "refs/heads/main", parent)
	for i := range 40 {
		agentScanGit(t, dir, "", "update-ref", "refs/lore/live/acme/r"+strconv.Itoa(i), ids[i*3])
	}
	calls := countPathGit(t)
	cold := func(step string, maxLogs int) {
		t.Helper()
		before := calls("log ")
		kept, kt, err := AgentRefsKept(t.Context(), dir, filepath.Join(t.TempDir(), "scan.gob"), "refs/heads", "refs/lore")
		if err != nil {
			t.Fatal(err)
		}
		if logs := calls("log ") - before; logs > maxLogs {
			t.Fatalf("%s: %d git log processes with nothing kept, want at most %d", step, logs, maxLogs)
		}
		full, ft, err := AgentRefsAt(t.Context(), dir, "refs/heads", "refs/lore")
		if err != nil {
			t.Fatal(err)
		}
		sameAgentCounts(t, step, kept, full, kt, ft)
	}
	cold("no agent commit", 1)
	agent := agentScanGit(t, dir, "Alice Example via codex <agent.auto/codex/0a1b2c@lore.invalid>", "commit-tree", tree, "-p", ids[60], "-m", "lore: memory add")
	agentScanGit(t, dir, "", "update-ref", "refs/lore/live/acme/agent", agent)
	cold("one agent commit on one ref", 2)
}

// TestOldestUnpushedOncePerClone: every folder of a store clone asks for
// its oldest unpushed commit (the batch-push check); the clone answers it
// with one git log per HEAD and tracking tip, not one per folder.
func TestOldestUnpushedOncePerClone(t *testing.T) {
	ctx := context.Background()
	remote := newRemote(t, true)
	b := clone(t, remote)
	g := newGen(t)
	write(t, b, store.Change{Row: g.row(newID(t), "first", hlc.HLC{})})
	calls := countGit(t, b)
	var handles []*Backend
	for range 5 {
		h, err := OpenClone(ctx, remote, b.work, rowfs.FolderRoot, store.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		h.git.bin = b.git.bin // the counting wrapper
		handles = append(handles, h)
	}
	want, err := b.OldestUnpushed(ctx)
	if err != nil || want.IsZero() {
		t.Fatalf("oldest unpushed: %v %v", want, err)
	}
	for i, h := range handles {
		got, err := h.OldestUnpushed(ctx)
		if err != nil || !got.Equal(want) {
			t.Fatalf("handle %d: %v %v, want %v", i, got, err, want)
		}
	}
	if n := calls("log --format=%at"); n != 1 {
		t.Fatalf("6 handles on one clone ran %d git log, want 1", n)
	}
	write(t, b, store.Change{Row: g.row(newID(t), "second", hlc.HLC{})})
	if got, err := handles[0].OldestUnpushed(ctx); err != nil || !got.Equal(want) {
		t.Fatalf("after a commit: %v %v, want %v", got, err, want)
	}
	if n := calls("log --format=%at"); n != 2 {
		t.Fatalf("a new HEAD ran %d git log in all, want 2", n)
	}
}

// recMirror is a store.RowMirror in memory that counts what it keeps.
type recMirror struct {
	mu   sync.Mutex
	rows map[string]store.MirrorEntry // path -> entry
	kept int
}

func (m *recMirror) Lookup(_ context.Context, table row.Table, want map[string]string) (map[string]store.Row, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[string]store.Row{}
	for p, blob := range want {
		if e, ok := m.rows[p]; ok && e.Blob == blob && e.Row.Table == table {
			out[p] = e.Row
		}
	}
	return out, nil
}

func (m *recMirror) Keep(_ context.Context, entries []store.MirrorEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]store.MirrorEntry{}
	}
	for _, e := range entries {
		m.rows[e.Path] = e
	}
	m.kept += len(entries)
	return nil
}

// TestCloneReadTakesUnchangedRowsFromTheMirror: a store clone's full read
// keeps its decoded rows in the row mirror, and the next process's read
// (another handle: nothing in memory) takes every unchanged row from it,
// reads no row blob from git and returns the same rows; after a commit
// only the changed row is read and kept again. A table read too.
func TestCloneReadTakesUnchangedRowsFromTheMirror(t *testing.T) {
	ctx := context.Background()
	remote := newRemote(t, true)
	b := clone(t, remote)
	g := newGen(t)
	for i := range 6 {
		write(t, b, store.Change{Row: g.row(newID(t), "note "+strconv.Itoa(i), hlc.HLC{})})
	}
	m := &recMirror{}
	read := func(step string, tables []row.Table, wantKept int, wantBlobReads bool) []store.Row {
		t.Helper()
		h, err := OpenClone(ctx, remote, b.work, rowfs.FolderRoot, store.OpenOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = h.Close() }()
		calls := countGit(t, h)
		hctx := store.WithRowMirror(ctx, h, m)
		if len(tables) > 0 {
			hctx = store.WithTables(hctx, tables...)
		}
		before := m.kept
		rows, _, err := h.Read(hctx, "")
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if kept := m.kept - before; kept != wantKept {
			t.Fatalf("%s: kept %d rows in the mirror, want %d", step, kept, wantKept)
		}
		if blobs := calls("cat-file"); (blobs > 0) != wantBlobReads {
			t.Fatalf("%s: %d cat-file runs, want blob reads %v", step, blobs, wantBlobReads)
		}
		return rows
	}
	first := read("first read", nil, 6, true)
	again := read("next process", nil, 0, false)
	if !sameRows(first, again) {
		t.Fatalf("the mirrored read differs:\n%v\n%v", first, again)
	}
	if got := read("a table read", []row.Table{memories}, 0, false); !sameRows(first, got) {
		t.Fatalf("the mirrored table read differs:\n%v\n%v", first, got)
	}
	write(t, b, store.Change{Row: g.row(newID(t), "a new note", hlc.HLC{})})
	if got := read("after a commit", nil, 1, true); len(got) != 7 {
		t.Fatalf("after a commit: %d rows, want 7", len(got))
	}
}

// sameRows reports whether a and b hold the same rows, by id and bytes.
func sameRows(a, b []store.Row) bool {
	if len(a) != len(b) {
		return false
	}
	by := map[string][]byte{}
	for _, r := range a {
		by[r.ID.String()] = r.Doc
	}
	for _, r := range b {
		if d, ok := by[r.ID.String()]; !ok || !bytes.Equal(d, r.Doc) {
			return false
		}
	}
	return true
}
