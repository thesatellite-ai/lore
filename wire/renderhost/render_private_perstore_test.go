package renderhost

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thesatellite-ai/lore/adapters/backend/folder"
	"github.com/thesatellite-ai/lore/adapters/backend/rowfs"
	"github.com/thesatellite-ai/lore/engine/attach"
	"github.com/thesatellite-ai/lore/internal/testenv"
	"github.com/thesatellite-ai/lore/model/ids"
	"github.com/thesatellite-ai/lore/model/value"
	"github.com/thesatellite-ai/lore/schema"
	"github.com/thesatellite-ai/lore/store"
	"github.com/thesatellite-ai/lore/wire"
)

// privTestOuterID is the second internal store of keptTwoStoreApp.
const privTestOuterID = "sto_01a1a5aca7f57659be7320c5f4b700c2"

// keptTwoStoreApp is an App over a fresh git repo with two internal
// stores, "inner" and "outer", each a git remote lore clones, each with a
// project, a must rule and one memory. With oneID they are two folders
// ("web", "ops") of one store clone instead, which the private render
// reads as two sources of one store file (shape A's layout).
func keptTwoStoreApp(t *testing.T, oneID bool) (*wire.App, string, string) {
	t.Helper()
	ctx := context.Background()
	base := t.TempDir()
	hosts := filepath.Join(base, "hosts")
	gc := filepath.Join(base, "gitconfig")
	cfg := testenv.GitConfigQuiet + "[user]\n\tname = Alice\n\temail = alice@example.com\n[init]\n\tdefaultBranch = main\n[url \"" +
		filepath.ToSlash(hosts) + "/\"]\n\tinsteadOf = git@github.com:\n"
	if err := os.WriteFile(gc, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", gc)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	remotes := []struct{ name, id string }{{"inner", privTestInnerID}, {"outer", privTestOuterID}}
	urls := "  - name: inner\n    url: git@github.com:acme/inner.git\n  - name: outer\n    url: git@github.com:acme/outer.git\n"
	if oneID {
		remotes = remotes[:1]
		urls = "  - name: inner\n    url: git@github.com:acme/inner.git?folder=web\n  - name: outer\n    url: git@github.com:acme/inner.git?folder=ops\n"
	}
	for _, s := range remotes {
		remote := filepath.Join(hosts, "acme", s.name+".git")
		if err := os.MkdirAll(remote, 0o700); err != nil {
			t.Fatal(err)
		}
		keptGit(t, remote, "init", "-q", "--bare", "-b", "main")
		seed := filepath.Join(base, "seed-"+s.name)
		keptGit(t, base, "clone", "-q", remote, seed)
		sid, err := ids.Parse[ids.Store](s.id)
		if err != nil {
			t.Fatal(err)
		}
		if err = folder.Init(seed, rowfs.Marker{Version: rowfs.MarkerVersion, ID: sid, Visibility: rowfs.VisibilityInternal}); err != nil {
			t.Fatal(err)
		}
		if oneID {
			root, oerr := rowfs.Open(seed)
			if oerr != nil {
				t.Fatal(oerr)
			}
			for _, name := range []string{"web", "ops"} {
				f, ferr := root.Folder(name)
				if ferr != nil {
					t.Fatal(ferr)
				}
				if _, ferr = f.Create(ctx); ferr != nil {
					t.Fatal(ferr)
				}
			}
		}
		keptGit(t, seed, "add", "-A")
		keptGit(t, seed, "commit", "-q", "-m", "store")
		keptGit(t, seed, "push", "-q", "origin", "HEAD:main")
	}
	repo := filepath.Join(base, "repo")
	keptGit(t, base, "init", "-q", repo)
	if err := os.MkdirAll(filepath.Join(repo, ".lore"), 0o750); err != nil {
		t.Fatal(err)
	}
	yaml := "stores:\n" + urls
	if err := os.WriteFile(filepath.Join(repo, filepath.FromSlash(attach.FileName)), []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	a := keptOpen(t, repo, home)
	if _, err := a.Create(ctx, store.SourceRepo, schema.TableProjects, map[string]value.Value{"name": text(t, "p-repo")}); err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct{ name, body string }{{"inner", "the harbor dock opens at six"}, {"outer", "the north gate closes at ten"}} {
		p, err := a.Create(ctx, store.Source(s.name), schema.TableProjects, map[string]value.Value{"name": text(t, "p-"+s.name)})
		if err != nil {
			t.Fatal(err)
		}
		keptMemory(t, a, s.name, p.Row.ID.String(), s.body)
		if _, err = a.Create(ctx, store.Source(s.name), schema.TableRules, map[string]value.Value{
			"body": text(t, "always sign the "+s.name+" log"), "severity": text(t, "must"),
			"activation": text(t, "always"), "source_kind": text(t, "manual")}); err != nil {
			t.Fatal(err)
		}
	}
	return a, repo, home
}

// keptMemory adds a memory with body to project pid of store src.
func keptMemory(t *testing.T, a *wire.App, src, pid, body string) {
	t.Helper()
	if _, err := a.Create(context.Background(), store.Source(src), schema.TableMemories, map[string]value.Value{
		"project_id": text(t, pid), "kind": text(t, schema.MemoryKindCore),
		"body": text(t, body), "source_kind": text(t, "manual")}); err != nil {
		t.Fatal(err)
	}
}

// keptProjectOf is the id of store src's project named "p-<src>".
func keptProjectOf(t *testing.T, a *wire.App, src string) string {
	t.Helper()
	rows, err := a.List(context.Background(), store.Source(src), schema.TableProjects)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if renderField(r, "name") == "p-"+src {
			return r.ID.String()
		}
	}
	t.Fatalf("no project p-%s in store %s", src, src)
	return ""
}

// keptMatchesRows fails when the private files on disk differ from a
// render from the rows now.
func keptMatchesRows(t *testing.T, h *Host, repo, step string) {
	t.Helper()
	fresh, err := h.planPrivate(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	disk := keptFilesOf(t, fresh.dir)
	for _, f := range fresh.files {
		if disk[filepath.Base(f.path)] != f.body {
			t.Fatalf("%s: %s on disk differs from a render from the rows:\non disk:\n%s\nfrom the rows:\n%s", step, filepath.Base(f.path), disk[filepath.Base(f.path)], f.body)
		}
	}
}

// TestSyncRerenderReadsOnlyTheChangedSourceD1152 is devco:D-1152 (bug hunt
// H-413): after a sync that brought one row into one store, the private
// render built every store's file from the rows again (devco:D-1148 kept
// the files only when nothing changed): ~1.0 s of shape A's 1.8 s sync.
// Now only the changed store's rows are read; the others' files before
// the budget are kept, and every file is byte for byte what a render from
// the rows writes. A change every store reads (a project row, a shared
// table) and a store file that expands a reference build from the rows.
func TestSyncRerenderReadsOnlyTheChangedSourceD1152(t *testing.T) {
	for _, oneID := range []bool{false, true} {
		name := "two-store-files"
		if oneID {
			name = "one-store-file-of-two-sources"
		}
		t.Run(name, func(t *testing.T) { keptPerSourceSteps(t, oneID) })
	}
}

// keptPerSourceSteps is TestSyncRerenderReadsOnlyTheChangedSourceD1152
// over keptTwoStoreApp(oneID).
func keptPerSourceSteps(t *testing.T, oneID bool) {
	a, repo, home := keptTwoStoreApp(t, oneID)
	h := New(Options{App: a, Home: home})
	if first := keptRender(t, h, repo); first.kept || first.read != 2 || first.sources != 2 {
		t.Fatalf("first render: %+v, want both sources read", first)
	}
	if again := keptRender(t, h, repo); !again.kept {
		t.Fatalf("re-render with nothing changed: %+v, want kept", again)
	}

	// one new row in one store: only that store's rows are read
	keptMemory(t, a, "inner", keptProjectOf(t, a, "inner"), "the loading bay opens at seven")
	one := keptRender(t, h, repo)
	if one.kept || one.read != 1 || one.sources != 2 {
		t.Fatalf("re-render after a new row in one store: %+v, want 1 of 2 sources read", one)
	}
	keptMatchesRows(t, h, repo, "a new row in inner")
	p, err := h.planPrivate(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(p.dir, p.fileFor(t, privTestInnerID))); !strings.Contains(string(b), "loading bay opens at seven") {
		t.Fatalf("the new memory is not in inner's file:\n%s", b)
	}
	if r := keptRender(t, h, repo); !r.kept {
		t.Fatalf("re-render after that: %+v, want kept", r)
	}

	// a write's refresh of the private files (devco:D-921) reads only the
	// changed source too, and leaves the files as a render from the rows
	keptMemory(t, a, "inner", keptProjectOf(t, a, "inner"), "the loading bay opens at eight on sundays")
	ctx := withPrivateReuse(context.Background())
	res, err := h.refreshPrivateStale(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	if rec := privateReuseOf(ctx); len(res.Wrote) == 0 || rec.read != 1 {
		t.Fatalf("write refresh after a new row in inner: wrote %v, %+v, want inner's file rewritten from 1 of 2 sources", res.Wrote, *rec)
	}
	keptMatchesRows(t, h, repo, "a write's refresh")
	if r := keptRender(t, h, repo); !r.kept {
		t.Fatalf("sync re-render after the write's refresh: %+v, want kept", r)
	}

	// the other store changes: only it is read
	keptMemory(t, a, "outer", keptProjectOf(t, a, "outer"), "the north gate closes at eleven on fridays")
	if r := keptRender(t, h, repo); r.kept || r.read != 1 {
		t.Fatalf("re-render after a new row in outer: %+v, want 1 of 2 sources read", r)
	}
	keptMatchesRows(t, h, repo, "a new row in outer")

	// a row of a table every store file may read (projects): all of them
	if _, err = a.Create(context.Background(), "outer", schema.TableProjects, map[string]value.Value{"name": text(t, "p-extra")}); err != nil {
		t.Fatal(err)
	}
	if r := keptRender(t, h, repo); r.kept || r.read != 2 {
		t.Fatalf("re-render after a project row: %+v, want both sources read", r)
	}
	keptMatchesRows(t, h, repo, "a project row")

	// a memory of outer that names inner's memory: outer's file reads
	// another store's row, so it is never kept before the budget
	rows, err := a.List(context.Background(), "inner", schema.TableMemories)
	if err != nil || len(rows) == 0 {
		t.Fatalf("inner's memories: %v %v", rows, err)
	}
	keptMemory(t, a, "outer", keptProjectOf(t, a, "outer"), "see ${row:"+rows[0].ID.String()+"} for the dock")
	if r := keptRender(t, h, repo); r.read != 1 {
		t.Fatalf("re-render after a memory with a reference in outer: %+v, want outer read", r)
	}
	keptMemory(t, a, "inner", keptProjectOf(t, a, "inner"), "the crane is serviced on mondays")
	if r := keptRender(t, h, repo); r.read != 2 {
		t.Fatalf("re-render after a new row in inner, outer naming a row: %+v, want both read (outer's file expands a reference)", r)
	}
	keptMatchesRows(t, h, repo, "a reference")
}

// TestPrivateKeyTablesMatchTheBuild guards devco:D-1152's keys: every table
// buildPrivateStore lists is one of the store's own keyed tables, and the
// tables a store file reads of other stores stay keyed as shared.
func TestPrivateKeyTablesMatchTheBuild(t *testing.T) {
	for _, pt := range privateTables {
		if !slices.Contains(privateOwnTables, pt.table) {
			t.Errorf("buildPrivateStore lists %s but the store's key does not hold it (privateOwnTables)", pt.table)
		}
	}
	if !slices.Contains(privateSharedTables, schema.TableMetaKeys) {
		t.Errorf("renderMetaKeys reads %s of any store but the shared key does not hold it (privateSharedTables)", schema.TableMetaKeys)
	}
}
